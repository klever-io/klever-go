package block

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"sync/atomic"
	"time"

	logger "github.com/klever-io/klever-go-logger"
	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/consensus"
	"github.com/klever-io/klever-go/core/kapp"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/core/process/block/bootstrapStorage"
	"github.com/klever-io/klever-go/core/process/kda/kdautils"
	"github.com/klever-io/klever-go/core/statistics"
	"github.com/klever-io/klever-go/crypto/hashing"
	"github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/data/retriever"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/kapps"
	"github.com/klever-io/klever-go/sharding"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/tools"
	"github.com/klever-io/klever-go/tools/check"
	"github.com/klever-io/klever-go/tools/display"
	"github.com/klever-io/klever-go/tools/marshal"
	"github.com/klever-io/klever-go/tools/typeConverters"
)

var log = logger.GetOrCreate("process/block")

const (
	// Log parameter names
	LogHeaderTxRootHash   = "header tx root hash"
	LogComputedTxRootHash = "computed tx root hash"
	LogReceivedBlockSlot  = "received block slot"
)

type baseProcessor struct {
	nodesCoordinator             sharding.NodesCoordinator
	accountsDB                   map[state.AccountsDbIdentifier]state.AccountsAdapter
	forkDetector                 process.ForkDetector
	hasher                       hashing.Hasher
	marshalizer                  marshal.Marshalizer
	store                        retriever.StorageService
	uint64Converter              typeConverters.Uint64ByteSliceConverter
	blockSizeThrottler           process.BlockSizeThrottler
	epochStartTrigger            process.EpochStartTriggerHandler
	slotManager                  consensus.SlotManager
	bootStorer                   process.BootStorer
	bootStorerErr                atomic.Pointer[error]
	requestHandler               process.RequestHandler
	dataPool                     retriever.PoolsHolder
	blockChain                   data.ChainHandler
	validatorStatisticsProcessor process.ValidatorStatisticsProcessor
	genesisNonce                 uint64
	txCoordinator                process.TransactionCoordinator
	feeHandler                   process.TransactionFeeHandler
	eventsProcessor              process.EventsProcessor
	blockChainHook               process.BlockChainHookHandler
	headerIntegrityVerifier      process.HeaderIntegrityVerifier
	appStatusHandler             core.AppStatusHandler
	stateCheckpointModulus       uint
	processingMode               core.NodeProcessingMode
	txCounter                    *transactionCounter

	tpsBenchmark statistics.TPSBenchmark

	kAppController kapp.KAppController

	epochNotifier      process.EpochNotifier
	forkController     core.ForkController
	proposalController kapps.ProposalControllerHolder
}

type bootStorerDataArgs struct {
	headerInfo                 *bootstrapStorage.BootstrapHeaderInfo
	slot                       uint64
	highestFinalBlockNonce     uint64
	nodesCoordinatorConfigKey  []byte
	epochStartTriggerConfigKey []byte
}

// SetAppStatusHandler method is used to set appStatusHandler
func (bp *baseProcessor) SetAppStatusHandler(ash core.AppStatusHandler) error {
	if check.IfNil(ash) {
		return common.ErrNilAppStatusHandler
	}

	bp.appStatusHandler = ash
	return nil
}

// LoadProposalController will load the proposal controller into blockProcess instance
func (bp *baseProcessor) SetProposalController(controller kapps.ActiveProposalController) error {
	if check.IfNil(controller) {
		return common.ErrNilProposalController
	}

	bp.proposalController.Set(controller)

	return nil
}

// checkBlockValidity method checks if the given block is valid
func (bp *baseProcessor) checkBlockValidity(
	headerHandler data.HeaderHandler,
) error {
	if check.IfNil(headerHandler) {
		return process.ErrNilBlockHeader
	}

	if err := bp.checkSlotIsNotInTheFuture(headerHandler); err != nil {
		return err
	}

	currentBlockHeader := bp.blockChain.GetCurrentBlockHeader()

	if check.IfNil(currentBlockHeader) {
		if err := bp.validateGenesisBlock(headerHandler, currentBlockHeader); err != nil {
			return err
		}

		return bp.validateFirstBlockAgainstGenesis(headerHandler)
	}

	if err := bp.validateBlockAgainstCurrentHeader(headerHandler, currentBlockHeader); err != nil {
		return err
	}

	return bp.validateBlockAndSlot(headerHandler)
}

// checkSlotIsNotInTheFuture rejects a header whose slot is ahead of the local
// chronology. Every other slot check on this path is a lower bound, so without
// this a header dated in the future is processed and committed, and from then on
// validateBlockAgainstCurrentHeader rejects each honest block until the wall
// clock catches up - a single block stalls the chain for as many slots as the
// header was dated ahead (KLR-39).
//
// The tolerance of one slot matches the fork detector's own bound in
// checkBlockBasicValidity: a header for the next slot may legitimately arrive
// while the local chronology has not ticked over yet. An equality check against
// the active slot is not used here because this runs on the sync path too, where
// historical blocks are processed by design.
func (bp *baseProcessor) checkSlotIsNotInTheFuture(headerHandler data.HeaderHandler) error {
	if !bp.forkController.FixAuditChangesV4() {
		return nil
	}

	maxAcceptedSlot := tools.SafeI64ToU64(bp.slotManager.Index()) + 1
	if headerHandler.GetSlot() > maxAcceptedSlot {
		log.Debug("slot is in the future",
			LogReceivedBlockSlot, headerHandler.GetSlot(),
			"max accepted slot", maxAcceptedSlot)
		return process.ErrSlotAheadOfChronology
	}

	return nil
}

// Helper function to validate the genesis block
func (bp *baseProcessor) validateGenesisBlock(headerHandler data.HeaderHandler, currentBlockHeader data.HeaderHandler) error {
	if check.IfNil(currentBlockHeader) {
		if headerHandler.GetNonce() == bp.genesisNonce+1 {
			if bytes.Equal(headerHandler.GetParentHash(), bp.blockChain.GetGenesisHeaderHash()) {
				return nil
			}
			log.Debug("hash does not match",
				"local genesis block hash", bp.blockChain.GetGenesisHeaderHash(),
				"received previous hash", headerHandler.GetParentHash())
			return process.ErrBlockHashDoesNotMatch
		}

		log.Debug("nonce does not match",
			"local block nonce", 0,
			"received nonce", headerHandler.GetNonce())
		return process.ErrWrongNonceInBlock
	}

	return nil
}

// validateFirstBlockAgainstGenesis applies the current-header and slot checks to the
// first block, using the genesis header as its predecessor (KLC-2963). Not fork gated:
// block 1 of every live network already satisfies these rules.
func (bp *baseProcessor) validateFirstBlockAgainstGenesis(headerHandler data.HeaderHandler) error {
	genesisHeader := bp.blockChain.GetGenesisHeader()
	if check.IfNil(genesisHeader) {
		return process.ErrNilBlockHeader
	}

	if headerHandler.GetSlot() <= genesisHeader.GetSlot() {
		log.Debug("slot does not match",
			"genesis block slot", genesisHeader.GetSlot(),
			LogReceivedBlockSlot, headerHandler.GetSlot())
		return process.ErrLowerSlotInBlock
	}

	// backstop independent of the slot manager's own timestamp check
	if headerHandler.GetTimestamp() < genesisHeader.GetTimestamp() {
		log.Debug("timestamp is before genesis",
			"genesis timestamp", genesisHeader.GetTimestamp(),
			"received timestamp", headerHandler.GetTimestamp())
		return process.ErrInvalidBlockTimestamp
	}

	if !bytes.Equal(headerHandler.GetPrevRandSeed(), genesisHeader.GetRandSeed()) {
		log.Debug("random seed does not match",
			"genesis random seed", genesisHeader.GetRandSeed(),
			"received previous random seed", headerHandler.GetPrevRandSeed())
		return process.ErrRandSeedDoesNotMatch
	}

	// the epoch-start trigger needs more than minSlotsToTrigger blocks, so block 1
	// always stays in the genesis epoch
	if headerHandler.GetEpoch() != genesisHeader.GetEpoch() {
		log.Debug("epoch does not match",
			"genesis epoch", genesisHeader.GetEpoch(),
			"received epoch", headerHandler.GetEpoch())
		return process.ErrEpochDoesNotMatch
	}

	return bp.validateBlockAndSlot(headerHandler)
}

// Helper function to validate the block against the current block header
func (bp *baseProcessor) validateBlockAgainstCurrentHeader(headerHandler data.HeaderHandler, currentBlockHeader data.HeaderHandler) error {
	if headerHandler.GetSlot() <= currentBlockHeader.GetSlot() {
		log.Debug("slot does not match",
			"local block slot", currentBlockHeader.GetSlot(),
			LogReceivedBlockSlot, headerHandler.GetSlot())
		return process.ErrLowerSlotInBlock
	}

	if headerHandler.GetNonce() != currentBlockHeader.GetNonce()+1 {
		log.Debug("nonce does not match",
			"local block nonce", currentBlockHeader.GetNonce(),
			"received nonce", headerHandler.GetNonce())
		return process.ErrWrongNonceInBlock
	}

	if !bytes.Equal(headerHandler.GetParentHash(), bp.blockChain.GetCurrentBlockHeaderHash()) {
		log.Debug("hash does not match",
			"local block hash", bp.blockChain.GetCurrentBlockHeaderHash(),
			"received previous hash", headerHandler.GetParentHash())
		return process.ErrBlockHashDoesNotMatch
	}

	if !bytes.Equal(headerHandler.GetPrevRandSeed(), currentBlockHeader.GetRandSeed()) {
		log.Debug("random seed does not match",
			"local random seed", currentBlockHeader.GetRandSeed(),
			"received previous random seed", headerHandler.GetPrevRandSeed())
		return process.ErrRandSeedDoesNotMatch
	}

	// verification of epoch
	if headerHandler.GetEpoch() < currentBlockHeader.GetEpoch() {
		return process.ErrEpochDoesNotMatch
	}

	// A valid next block can only stay in the current epoch or advance by exactly
	// one epoch at an epoch-start boundary. Reject any higher epoch here, before
	// ProcessBlock mutates epoch-sensitive in-memory state (epoch notifier, fork
	// flags, request-handler epoch, blockchain hook header, epoch-start trigger).
	if headerHandler.GetEpoch() > currentBlockHeader.GetEpoch()+1 {
		log.Debug("epoch is higher than the next valid epoch",
			"local block epoch", currentBlockHeader.GetEpoch(),
			"received epoch", headerHandler.GetEpoch())
		return process.ErrEpochDoesNotMatch
	}

	return nil
}

func (bp *baseProcessor) validateBlockAndSlot(headerHandler data.HeaderHandler) error {
	if !bp.slotManager.ValidateSlotTimestamp(tools.SafeU64ToI64(headerHandler.GetSlot()), headerHandler.GetTimestamp()) {
		return process.ErrInvalidBlockTimestamp
	}

	burnnedTxFees := headerHandler.GetTxFees() - bp.validatorStatisticsProcessor.LeaderRewards(headerHandler.GetTxFees())
	if headerHandler.GetTxBurnedFees() != burnnedTxFees {
		return process.ErrInvalidTXFees
	}

	return bp.validateTxRootHash(headerHandler)
}

// Helper function to validate zero transaction root hash prior/after fork
func (bp *baseProcessor) validateZeroTXRootHash(headerHandler data.HeaderHandler) error {
	if headerHandler.GetTxRootHash() == nil {
		return nil
	}

	// must allow if zero tx root hash for empty block prior fork
	if !bp.forkController.EnableSmartContracts() {
		if !bytes.Equal(headerHandler.GetTxRootHash(), bp.hasher.EmptyHash()) {
			log.Debug("tx root hash does not match for empty block",
				LogHeaderTxRootHash, headerHandler.GetTxRootHash(),
				LogComputedTxRootHash, bp.hasher.EmptyHash())
			return process.ErrTxRootHashDoesNotMatch
		}

		return nil
	}

	log.Debug("invalid block hash with no transactions",
		LogHeaderTxRootHash, headerHandler.GetTxRootHash())
	return process.ErrTxRootHashInvalidForEmptyBlock

}

// Helper function to validate transaction root hash
func (bp *baseProcessor) validateTxRootHash(headerHandler data.HeaderHandler) error {
	if headerHandler.GetTxCount() == 0 {
		err := bp.validateZeroTXRootHash(headerHandler)
		if err != nil {
			return err
		}
	}

	err := process.CheckBlockBodyMatchesHeader(headerHandler, bp.hasher, bp.forkController)
	if err != nil {
		log.Error("checkBlockValidity block body does not match its header",
			"count", headerHandler.GetTxCount(),
			"txHashes", len(headerHandler.GetTxHashes()),
			"txResults", len(headerHandler.GetTxResults()),
			LogHeaderTxRootHash, headerHandler.GetTxRootHash(),
			"error", err.Error())
		return err
	}

	return nil
}

// verifyStateRootAccount verifies the state root hash given as parameter against the
// Merkle trie root hash stored for accounts and returns if equal or not
func (bp *baseProcessor) verifyStateRootAccount(rootHash []byte) bool {
	return bp.verifyStateRoot(state.UserAccountsState, "accounts", rootHash)
}

// getRootHashAccount returns the accounts merkle tree root hash
func (bp *baseProcessor) getRootHashAccount() ([]byte, error) {
	return bp.accountsDB[state.UserAccountsState].RootHash()
}

// verifyStateRootKApp verifies the state root hash given as parameter against the
// Merkle trie root hash stored for kapps and returns if equal or not
func (bp *baseProcessor) verifyStateRootKApp(rootHash []byte) bool {
	return bp.verifyStateRoot(state.KAppAccountsState, "kapps", rootHash)
}

// getRootHashKApp returns the kapps merkle tree root hash
func (bp *baseProcessor) getRootHashKApp() ([]byte, error) {
	return bp.accountsDB[state.KAppAccountsState].RootHash()
}

// verifyStateRoot fails closed: a trie whose root cannot be computed matches no
// header root, so a nil or empty root in the header is not accepted unchecked
func (bp *baseProcessor) verifyStateRoot(id state.AccountsDbIdentifier, trieName string, rootHash []byte) bool {
	trieRootHash, err := bp.accountsDB[id].RootHash()
	if err != nil {
		log.Warn("verifyStateRoot: cannot compute the trie root hash", "trie", trieName, "error", err.Error())
		return false
	}

	return bytes.Equal(trieRootHash, rootHash)
}

func displayHeader(headerHandler data.HeaderHandler, headerHash []byte) []*display.LineData {
	return []*display.LineData{
		display.NewLineData(false, []string{
			"",
			"ChainID",
			string(headerHandler.GetChainID())}),
		display.NewLineData(false, []string{
			"",
			"Epoch",
			fmt.Sprintf("%d", headerHandler.GetEpoch())}),
		display.NewLineData(false, []string{
			"",
			"IsEpochStart",
			fmt.Sprintf("%t", headerHandler.GetIsEpochStart())}),
		display.NewLineData(false, []string{
			"",
			"Slot",
			fmt.Sprintf("%d", headerHandler.GetSlot())}),
		display.NewLineData(false, []string{
			"",
			"Timestamp",
			fmt.Sprintf("%d", headerHandler.GetTimestamp())}),
		display.NewLineData(false, []string{
			"",
			"Nonce",
			fmt.Sprintf("%d", headerHandler.GetNonce())}),
		display.NewLineData(false, []string{
			"",
			"Prev hash",
			logger.DisplayByteSlice(headerHandler.GetParentHash())}),
		display.NewLineData(false, []string{
			"",
			"Block hash",
			logger.DisplayByteSlice(headerHash)}),
		display.NewLineData(false, []string{
			"",
			"Prev rand seed",
			logger.DisplayByteSlice(headerHandler.GetPrevRandSeed())}),
		display.NewLineData(false, []string{
			"",
			"Rand seed",
			logger.DisplayByteSlice(headerHandler.GetRandSeed())}),
		display.NewLineData(false, []string{
			"",
			"Signature",
			logger.DisplayByteSlice(headerHandler.GetSignature())}),
		display.NewLineData(false, []string{
			"",
			"TxRootHash",
			logger.DisplayByteSlice(headerHandler.GetTxRootHash())}),
		display.NewLineData(false, []string{
			"",
			"Root hash",
			logger.DisplayByteSlice(headerHandler.GetTrieRoot())}),
		display.NewLineData(false, []string{
			"",
			"Validator stats root hash",
			logger.DisplayByteSlice(headerHandler.GetValidatorsTrieRoot())}),
		display.NewLineData(false, []string{
			"",
			"KApp root hash",
			logger.DisplayByteSlice(headerHandler.GetKAppsTrieRoot())}),
	}
}

// checkProcessorNilParameters will check the input parameters for nil values
func checkProcessorNilParameters(arguments ArgBaseProcessor) error {

	for key := range arguments.AccountsDB {
		if check.IfNil(arguments.AccountsDB[key]) {
			return common.ErrNilAccountsAdapter
		}
	}
	if check.IfNil(arguments.ForkDetector) {
		return common.ErrNilForkDetector
	}
	if check.IfNil(arguments.Hasher) {
		return common.ErrNilHasher
	}
	if check.IfNil(arguments.Marshalizer) {
		return process.ErrNilMarshalizer
	}
	if check.IfNil(arguments.Store) {
		return common.ErrNilStorage
	}
	if check.IfNil(arguments.NodesCoordinator) {
		return common.ErrNilNodesCoordinator
	}
	if check.IfNil(arguments.Uint64Converter) {
		return process.ErrNilUint64Converter
	}
	if check.IfNil(arguments.RequestHandler) {
		return common.ErrNilRequestHandler
	}
	if check.IfNil(arguments.EpochStartTrigger) {
		return common.ErrNilEpochStartTrigger
	}
	if check.IfNil(arguments.SlotManager) {
		return process.ErrNilSlotManager
	}
	if check.IfNil(arguments.BootStorer) {
		return common.ErrNilStorage
	}
	if check.IfNil(arguments.TxCoordinator) {
		return process.ErrNilTransactionCoordinator
	}
	if check.IfNil(arguments.FeeHandler) {
		return process.ErrNilEconomicsFeeHandler
	}
	if check.IfNil(arguments.BlockChain) {
		return process.ErrNilBlockChain
	}
	if check.IfNil(arguments.HeaderIntegrityVerifier) {
		return common.ErrNilHeaderIntegrityVerifier
	}
	if check.IfNil(arguments.BlockSizeThrottler) {
		return process.ErrNilBlockSizeThrottler
	}
	if check.IfNil(arguments.TpsBenchmark) {
		return process.ErrNilTpsBenchmark
	}
	if check.IfNil(arguments.EpochNotifier) {
		return common.ErrNilEpochNotifier
	}
	if check.IfNil(arguments.BlockChainHook) {
		return common.ErrNilBlockchainHooks
	}

	return nil
}

func (bp *baseProcessor) createBlockStarted() {
	bp.txCoordinator.CreateBlockStarted()
	bp.feeHandler.CreateBlockStarted()
}

func (bp *baseProcessor) verifyFees(header data.HeaderHandler) error {
	if !bp.forkController.FixStakingBuckets() {
		return nil
	}

	// check if block/staking rewards are valid
	if header.GetBlockRewards() !=
		bp.proposalController.Get().GetParameterInt(kapps.EnumParameter_BlockRewards) ||
		header.GetStakingRewards() !=
			bp.proposalController.Get().GetParameterInt(kapps.EnumParameter_StakingRewards) {

		log.Error("checkBlockValidity verifyFees rewards does not match",
			"block rewards", header.GetBlockRewards(),
			"staking rewards", header.GetStakingRewards())

		return process.ErrInvalidMiningRewards
	}

	return nil
}

func (bp *baseProcessor) cleanupPools(headerHandler data.HeaderHandler) {
	bp.removeHeadersBehindNonceFromPools(true, bp.forkDetector.GetHighestFinalBlockNonce())
}

func (bp *baseProcessor) removeHeadersBehindNonceFromPools(
	shouldRemoveBlockHeader bool,
	nonce uint64,
) {
	if nonce <= 1 {
		return
	}

	headersPool := bp.dataPool.Headers()
	nonces := headersPool.Nonces()
	for _, nonceFromCache := range nonces {
		if nonceFromCache >= nonce {
			continue
		}

		if shouldRemoveBlockHeader {
			bp.removeBlocksHeader(nonceFromCache)
		}

		headersPool.RemoveHeaderByNonce(nonceFromCache)
	}
}

func (bp *baseProcessor) removeBlocksHeader(nonce uint64) {
	headersPool := bp.dataPool.Headers()
	headers, _, err := headersPool.GetHeadersByNonce(nonce)
	if err != nil {
		return
	}

	for _, header := range headers {
		errNotCritical := bp.removeBlockDataFromPools(header)
		if errNotCritical != nil {
			log.Debug("RemoveBlockDataFromPool", "error", errNotCritical.Error())
		}
	}
}

func (bp *baseProcessor) removeBlockDataFromPools(headerHandler data.HeaderHandler) error {
	// remote TX from pool
	body, ok := headerHandler.(*block.Block)
	if !ok {
		return process.ErrWrongTypeAssertion
	}

	err := bp.txCoordinator.RemoveBlockDataFromPool(body)
	if err != nil {
		return err
	}

	return nil
}

func (bp *baseProcessor) removeTxsFromPools(blck *block.Block) error {
	return bp.txCoordinator.RemoveTxsFromPool(blck)
}

func (bp *baseProcessor) prepareDataForBootStorer(args *bootStorerDataArgs) {

	bootData := &bootstrapStorage.BootstrapData{
		LastHeader:                 args.headerInfo,
		HighestFinalBlockNonce:     args.highestFinalBlockNonce,
		NodesCoordinatorConfigKey:  args.nodesCoordinatorConfigKey,
		EpochStartTriggerConfigKey: args.epochStartTriggerConfigKey,
	}

	startTime := time.Now()

	err := bp.bootStorer.Put(tools.SafeU64ToI64(args.slot), bootData)
	if err != nil {
		log.Error("cannot save boot data in storage, refusing further commits",
			"error", err.Error())
		err = fmt.Errorf("boot data was not saved: %w: %w", storage.ErrWriteRefused, err)
		bp.bootStorerErr.Store(&err)
	}

	elapsedTime := time.Since(startTime)
	if elapsedTime >= core.PutInStorerMaxTime {
		log.Warn("saveDataForBootStorer", "elapsed time", elapsedTime)
	}
}

// DecodeBlockHeader method decodes block header from a given byte array
func (bp *baseProcessor) DecodeBlockHeader(dta []byte) data.HeaderHandler {
	if dta == nil {
		return nil
	}

	header := bp.blockChain.CreateNewHeader()

	err := bp.marshalizer.Unmarshal(header, dta)
	if err != nil {
		log.Debug("DecodeBlockHeader.Unmarshal", "error", err.Error())
		return nil
	}

	header.DropBlockLevelUnknownFields()

	return header
}

func (bp *baseProcessor) saveBody(blck *block.Block) {
	startTime := time.Now()

	errNotCritical := bp.txCoordinator.SaveTxsToStorage(blck)
	if errNotCritical != nil {
		log.Warn("saveBody.SaveTxsToStorage", "error", errNotCritical.Error())
	}

	elapsedTime := time.Since(startTime)

	if elapsedTime >= core.PutInStorerMaxTime {
		log.Warn("saveBody", "elapsed time", elapsedTime)
	} else {
		log.Trace("saveBody.SaveTxsToStorage", "time", elapsedTime)
	}
}

func (bp *baseProcessor) saveHeader(header data.HeaderHandler, headerHash []byte, marshalizedHeader []byte) error {
	startTime := time.Now()

	nonceToByteSlice := bp.uint64Converter.ToByteSlice(header.GetNonce())

	err := bp.store.Put(retriever.BlockUnit, headerHash, marshalizedHeader)
	if err != nil {
		log.Error("saveHeader.Put -> BlockUnit", "error", err.Error())
		return err
	}

	err = bp.store.Put(retriever.HdrNonceHashDataUnit, nonceToByteSlice, headerHash)
	if err != nil {
		log.Error("saveHeader.Put -> HdrNonceHashDataUnit", "error", err.Error())
		return err
	}

	elapsedTime := time.Since(startTime)
	if elapsedTime >= core.PutInStorerMaxTime {
		log.Warn("saveHeader", "elapsed time", elapsedTime)
	}

	return nil
}

func (bp *baseProcessor) updateStateStorage(
	finalHeader data.HeaderHandler,
	rootHash []byte,
	prevRootHash []byte,
	accounts state.AccountsAdapter,
) {
	if !accounts.IsPruningEnabled() {
		return
	}

	// Skip checkpoints during import-db mode to prevent pruning buffer overflow (see KLC-2057)
	if bp.processingMode == core.ImportDb {
		log.Trace("skipping checkpoint in import-db mode", "rootHash", rootHash)
	} else if bp.stateCheckpointModulus != 0 {
		if finalHeader.GetNonce()%uint64(bp.stateCheckpointModulus) == 0 {
			log.Debug("trie checkpoint", "rootHash", rootHash)
			ctx := context.Background()
			accounts.SetStateCheckpoint(rootHash, ctx)
		}
	}

	if bytes.Equal(prevRootHash, rootHash) {
		return
	}

	accounts.CancelPrune(prevRootHash, data.NewRoot)
	accounts.PruneTrie(prevRootHash, data.OldRoot)
}

// RevertStateToSnapshot reverts the account state for cleanup failed process
func (bp *baseProcessor) RevertStateToSnapshot(_ data.HeaderHandler) {
	for key := range bp.accountsDB {
		err := bp.accountsDB[key].RevertToSnapshot(0)
		if err != nil {
			log.Debug("RevertToSnapshotAccount", "error", err.Error())
		}
	}
}

func (bp *baseProcessor) commitAll() error {
	for key := range bp.accountsDB {
		_, err := bp.accountsDB[key].Commit()
		if err != nil {
			return err
		}
	}

	return nil
}

// PruneStateOnRollback recreates the state tries to the root hashes indicated by the provided header
func (bp *baseProcessor) PruneStateOnRollback(currHeader data.HeaderHandler, prevHeader data.HeaderHandler) {
	for key := range bp.accountsDB {
		if !bp.accountsDB[key].IsPruningEnabled() {
			continue
		}

		rootHash, prevRootHash := bp.getAccountRootHashes(currHeader, prevHeader, key)

		if bytes.Equal(rootHash, prevRootHash) {
			continue
		}

		bp.accountsDB[key].CancelPrune(prevRootHash, data.OldRoot)
		bp.accountsDB[key].PruneTrie(rootHash, data.NewRoot)
	}
}

// CheckStateAvailable returns ErrStateNotAvailable if the user accounts, kapps or validators trie root of the given
// header is not in storage. Only the tries are checked: RevertStateToBlock can still fail afterwards in the epoch
// start trigger or when the proposal parameters are reloaded
func (bp *baseProcessor) CheckStateAvailable(header data.HeaderHandler) error {
	stateTries := []struct {
		identifier state.AccountsDbIdentifier
		name       string
		rootHash   []byte
	}{
		{identifier: state.UserAccountsState, name: "user accounts", rootHash: header.GetTrieRoot()},
		{identifier: state.KAppAccountsState, name: "kapps", rootHash: header.GetKAppsTrieRoot()},
		{identifier: state.PeerAccountsState, name: "validators", rootHash: header.GetValidatorsTrieRoot()},
	}

	for _, stateTrie := range stateTries {
		if bp.accountsDB[stateTrie.identifier].IsRootHashAvailable(stateTrie.rootHash) {
			continue
		}

		return fmt.Errorf("%w: %s trie, nonce %d, root hash %s",
			process.ErrStateNotAvailable,
			stateTrie.name,
			header.GetNonce(),
			hex.EncodeToString(stateTrie.rootHash),
		)
	}

	return nil
}

func (bp *baseProcessor) getAccountRootHashes(
	currHeader data.HeaderHandler,
	prevHeader data.HeaderHandler,
	identifier state.AccountsDbIdentifier,
) ([]byte, []byte) {
	switch identifier {
	case state.UserAccountsState:
		return currHeader.GetTrieRoot(), prevHeader.GetTrieRoot()
	case state.PeerAccountsState:
		return currHeader.GetValidatorsTrieRoot(), prevHeader.GetValidatorsTrieRoot()
	case state.KAppAccountsState:
		return currHeader.GetKAppsTrieRoot(), prevHeader.GetKAppsTrieRoot()
	default:
		return []byte{}, []byte{}
	}
}

func (mp *metaProcessor) getNativeStakingKApps() (state.KAppAccountHandler, *kapps.StakingData, *kapps.StakingData, error) {
	acnt, err := mp.accountsDB[state.KAppAccountsState].LoadAccount(kapps.StakingKAppAddress)
	if err != nil {
		return nil, nil, nil, err
	}

	stakingKapp, ok := acnt.(state.KAppAccountHandler)
	if !ok {
		return nil, nil, nil, common.ErrWrongTypeAssertion
	}

	klvStakedBytes, err := stakingKapp.DataTrieTracker().RetrieveValue(kdautils.KLVKey)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(klvStakedBytes) == 0 {
		return nil, nil, nil, common.ErrEmptyString
	}

	kfiStakedBytes, err := stakingKapp.DataTrieTracker().RetrieveValue(kdautils.KFIKey)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(kfiStakedBytes) == 0 {
		return nil, nil, nil, common.ErrEmptyString
	}

	klvStaking := &kapps.StakingData{}
	err = mp.marshalizer.Unmarshal(klvStaking, klvStakedBytes)
	if err != nil {
		return nil, nil, nil, err
	}

	kfiStaking := &kapps.StakingData{}
	err = mp.marshalizer.Unmarshal(kfiStaking, kfiStakedBytes)
	if err != nil {
		return nil, nil, nil, err
	}

	return stakingKapp, klvStaking, kfiStaking, nil
}

func (mp *metaProcessor) setNativeStakingKApps(stakingKapp state.KAppAccountHandler, klvStaking, kfiStaking *kapps.StakingData) error {
	klvData, err := mp.marshalizer.Marshal(klvStaking)
	if err != nil {
		return err
	}

	kfiData, err := mp.marshalizer.Marshal(kfiStaking)
	if err != nil {
		return err
	}

	err = stakingKapp.DataTrieTracker().SaveKeyValue(kdautils.KLVKey, klvData)
	if err != nil {
		return err
	}

	err = stakingKapp.DataTrieTracker().SaveKeyValue(kdautils.KFIKey, kfiData)
	if err != nil {
		return err
	}

	return mp.accountsDB[state.KAppAccountsState].SaveAccount(stakingKapp)
}

func (mp *metaProcessor) UpdateKLVCirculationSupply(amountMint int64, amountBurn int64) error {
	acnt, err := mp.accountsDB[state.KAppAccountsState].LoadAccount(kapps.KDAKAppAddress)
	if err != nil {
		return err
	}

	kdaKapp, ok := acnt.(state.KAppAccountHandler)
	if !ok {
		return common.ErrWrongTypeAssertion
	}

	KDABytes, err := kdaKapp.DataTrieTracker().RetrieveValue(kdautils.KLVKey)
	if err != nil {
		return err
	}
	if len(KDABytes) == 0 {
		return common.ErrAssetNotFound
	}

	kda := &kapps.KDAData{}
	err = mp.marshalizer.Unmarshal(kda, KDABytes)
	if err != nil {
		return err
	}

	kda.CirculatingSupply += (amountMint - amountBurn)
	kda.MintedValue += amountMint
	kda.BurnedValue += amountBurn

	kdaData, err := mp.marshalizer.Marshal(kda)
	if err != nil {
		return err
	}

	err = kdaKapp.DataTrieTracker().SaveKeyValue(kdautils.KLVKey, kdaData)
	if err != nil {
		return err
	}

	return mp.accountsDB[state.KAppAccountsState].SaveAccount(kdaKapp)
}

func (mp *metaProcessor) getProposalController() (state.KAppAccountHandler, *kapps.ProposalController, bool, error) {
	proposalKApp, currentProposal, err := mp.loadProposalController()
	if err != nil {
		return nil, nil, false, err
	}

	merged := mergeInitialParameters(currentProposal, mp.forkController)
	if merged {
		proposalData, err := mp.marshalizer.Marshal(currentProposal)
		if err != nil {
			return nil, nil, false, err
		}

		err = proposalKApp.DataTrieTracker().SaveKeyValue(kdautils.ProposalControllerKey, proposalData)
		if err != nil {
			return nil, nil, false, err
		}

		mp.proposalController.Get().UpdateParameters(currentProposal.ActiveParameters)
	}

	return proposalKApp, currentProposal, merged, nil
}

// loadProposalController reads the proposal controller from the KApp trie, without writing.
func (mp *metaProcessor) loadProposalController() (state.KAppAccountHandler, *kapps.ProposalController, error) {
	acnt, err := mp.accountsDB[state.KAppAccountsState].LoadAccount(kapps.ProposalKAppAddress)
	if err != nil {
		return nil, nil, err
	}

	proposalKApp, ok := acnt.(state.KAppAccountHandler)
	if !ok {
		return nil, nil, common.ErrWrongTypeAssertion
	}

	controllerBytes, err := proposalKApp.DataTrieTracker().RetrieveValue(kdautils.ProposalControllerKey)
	if err != nil {
		return nil, nil, err
	}

	currentProposal := &kapps.ProposalController{}
	err = mp.marshalizer.Unmarshal(currentProposal, controllerBytes)
	if err != nil {
		return nil, nil, err
	}

	return proposalKApp, currentProposal, nil
}

// mergeInitialParameters backfills the parameters a fork added that pc does not hold yet,
// keeping every stored value, and reports whether it changed anything.
func mergeInitialParameters(pc *kapps.ProposalController, forks core.ForkController) bool {
	initialParameters := kapps.InitialProposalParameters(forks)
	if len(initialParameters) <= len(pc.ActiveParameters) {
		return false
	}

	for key, v := range pc.ActiveParameters {
		initialParameters[key] = v
	}
	pc.ActiveParameters = initialParameters

	return true
}

func (mp *metaProcessor) getProposalKApp(proposalKApp state.KAppAccountHandler, proposalID uint64) (*kapps.ProposalData, error) {
	proposal := &kapps.ProposalData{}
	if proposalID != 0 {
		key := kdautils.ToProposalKey(proposalID)

		proposalBytes, err := proposalKApp.DataTrieTracker().RetrieveValue(key)
		if err != nil {
			return nil, err
		}
		if len(proposalBytes) == 0 {
			return nil, common.ErrEmptyString
		}

		err = mp.marshalizer.Unmarshal(proposal, proposalBytes)
		if err != nil {
			return nil, err
		}
	}

	return proposal, nil
}

func (mp *metaProcessor) setProposalController(kdaKapp state.KAppAccountHandler, controller *kapps.ProposalController) error {
	data, err := mp.marshalizer.Marshal(controller)
	if err != nil {
		return err
	}

	err = kdaKapp.DataTrieTracker().SaveKeyValue(kdautils.ProposalControllerKey, data)
	if err != nil {
		return err
	}

	return nil
}

func (mp *metaProcessor) setProposalKApp(kdaKapp state.KAppAccountHandler, proposalID uint64, proposal *kapps.ProposalData) error {
	data, err := mp.marshalizer.Marshal(proposal)
	if err != nil {
		return err
	}

	key := kdautils.ToProposalKey(proposalID)
	err = kdaKapp.DataTrieTracker().SaveKeyValue(key, data)
	if err != nil {
		return err
	}

	return nil
}
