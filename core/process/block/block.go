package block

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bugsnag/bugsnag-go/v2"
	logger "github.com/klever-io/klever-go-logger"
	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/kapp"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/core/process/block/bootstrapStorage"
	"github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/data/indexer"
	"github.com/klever-io/klever-go/data/retriever"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/kapps"
	"github.com/klever-io/klever-go/statusHandler"
	"github.com/klever-io/klever-go/tools"
	"github.com/klever-io/klever-go/tools/check"
)

var _ process.BlockProcessor = (*metaProcessor)(nil)

// metaProcessor implements metaProcessor interface and actually it tries to execute block
type metaProcessor struct {
	*baseProcessor
	economicsData process.EconomicsDataHandler
	chRcvAllHdrs  chan bool
	indexRating   bool

	mutSettledProposals sync.Mutex
	settledProposals    []string

	// pendingRevert hands back the epoch state the uncommitted block advanced: the epoch
	// notifier and its fork flags, the request handler epoch, the blockchain hook header and
	// the epoch start trigger. Worker.Extend reverts from the consensus goroutine.
	pendingRevert atomic.Pointer[func()]
}

// NewMetaProcessor creates a new metaProcessor object
func NewMetaProcessor(arguments ArgMetaProcessor) (*metaProcessor, error) {
	err := checkProcessorNilParameters(arguments.ArgBaseProcessor)
	if err != nil {
		return nil, err
	}
	if check.IfNil(arguments.DataPool) {
		return nil, common.ErrNilDataPoolHolder
	}
	if check.IfNil(arguments.DataPool.Headers()) {
		return nil, common.ErrNilHeadersDataPool
	}
	if check.IfNil(arguments.EconomicsData) {
		return nil, common.ErrNilEconomicsData
	}
	if check.IfNil(arguments.ValidatorStatisticsProcessor) {
		return nil, common.ErrNilValidatorStatistics
	}
	if check.IfNil(arguments.KAppController) {
		return nil, common.ErrKAppController
	}

	genesisHdr := arguments.BlockChain.GetGenesisHeader()
	base := &baseProcessor{
		accountsDB:                   arguments.AccountsDB,
		blockSizeThrottler:           arguments.BlockSizeThrottler,
		forkDetector:                 arguments.ForkDetector,
		hasher:                       arguments.Hasher,
		marshalizer:                  arguments.Marshalizer,
		store:                        arguments.Store,
		nodesCoordinator:             arguments.NodesCoordinator,
		uint64Converter:              arguments.Uint64Converter,
		requestHandler:               arguments.RequestHandler,
		appStatusHandler:             statusHandler.NewNilStatusHandler(),
		epochStartTrigger:            arguments.EpochStartTrigger,
		slotManager:                  arguments.SlotManager,
		bootStorer:                   arguments.BootStorer,
		dataPool:                     arguments.DataPool,
		blockChain:                   arguments.BlockChain,
		stateCheckpointModulus:       arguments.StateCheckpointModulus,
		processingMode:               arguments.ProcessingMode,
		tpsBenchmark:                 arguments.TpsBenchmark,
		genesisNonce:                 genesisHdr.GetNonce(),
		epochNotifier:                arguments.EpochNotifier,
		validatorStatisticsProcessor: arguments.ValidatorStatisticsProcessor,
		txCoordinator:                arguments.TxCoordinator,
		feeHandler:                   arguments.FeeHandler,
		eventsProcessor:              arguments.EventsProcessor,
		headerIntegrityVerifier:      arguments.HeaderIntegrityVerifier,
		kAppController:               arguments.KAppController,
		blockChainHook:               arguments.BlockChainHook,
		forkController:               arguments.ForkController,
	}

	mp := metaProcessor{
		baseProcessor: base,
		economicsData: arguments.EconomicsData,
		indexRating:   arguments.IndexRating,
	}

	mp.txCounter = NewTransactionCounter()

	headersPool := mp.dataPool.Headers()
	headersPool.RegisterHandler(mp.receivedHeader)

	mp.chRcvAllHdrs = make(chan bool)

	return &mp, nil
}

// ProcessBlock processes a block. It returns nil if all ok or the specific error
func (mp *metaProcessor) ProcessBlock(
	headerHandler data.HeaderHandler,
	haveTime func() time.Duration,
) (err error) {
	startProcess := time.Now()

	defer func() {
		mp.appStatusHandler.SetUInt64Value(
			core.MetricBlockProcessDuration,
			uint64(time.Since(startProcess).Milliseconds()), // #nosec G115
		)
	}()

	if haveTime == nil {
		return process.ErrNilHaveTimeHandler
	}

	err = mp.validateBlockAndRequestMissing(headerHandler)
	if err != nil {
		return err
	}

	header, ok := headerHandler.(*block.Block)
	if !ok {
		return common.ErrWrongTypeAssertion
	}

	mp.holdSettledProposals(nil)

	// Snapshot the epoch-sensitive in-memory state before mutating it. The epoch
	// notifier / fork flags, the request-handler epoch, the blockchain hook header
	// and the epoch-start trigger are all advanced below before the full
	// epoch-transition validation (checkEpochCorrectness) runs. RevertStateToSnapshot
	// restores them, whether this block is rejected here or processed and then never
	// committed (Worker.Extend), so it cannot leave the node in a mutated,
	// future-epoch state.
	mp.capturePendingRevert()

	defer func() {
		if err != nil {
			log.Error("ProcessBlock revert: ", "error", err.Error())
			mp.RevertStateToSnapshot(header)
		}
	}()

	pqWasEnabled := mp.forkController.PQSignaturesV1()
	mp.epochNotifier.CheckEpoch(headerHandler.GetEpoch())
	mp.requestHandler.SetEpoch(headerHandler.GetEpoch())

	mp.kAppController.GetValidatorsKApp().GetAccountsCacher().ResetAll(
		mp.forkController.ProcessorFlowITOPrice(),
	)

	log.Debug("started processing block",
		"epoch", headerHandler.GetEpoch(),
		"slot", headerHandler.GetSlot(),
		"nonce", headerHandler.GetNonce())

	mp.dispatchAsyncHeaderMetrics(header)

	mp.createBlockStarted()
	mp.blockChainHook.SetCurrentHeader(header)
	mp.epochStartTrigger.Update(header.GetSlot(), header.GetNonce())

	err = mp.checkEpochCorrectness(header)
	if err != nil {
		return err
	}

	mp.forgetRefusedRequests(pqWasEnabled)

	// request missing TXs
	mp.txCoordinator.RequestBlockTransactions(header)

	if haveTime() < 0 {
		return process.ErrTimeIsOut
	}

	err = mp.txCoordinator.IsDataPreparedForProcessing(haveTime)
	if err != nil {
		log.Debug("ProcessBlock missing tx", "slot", header.GetSlot(), "nonce", header.GetNonce(), "error", err.Error())
		return err
	}

	if mp.accountsDB[state.UserAccountsState].JournalLen() != 0 {
		return process.ErrAccountStateDirty
	}

	err = mp.processIfFirstBlockAfterEpochStart()
	if err != nil {
		_ = bugsnag.Notify(fmt.Errorf("process first block after epoch start: %w", err))
		return err
	}

	if header.GetIsEpochStart() {
		return mp.handleEpochStartBlock(header)
	}

	err = mp.verifyFees(header)
	if err != nil {
		_ = bugsnag.Notify(fmt.Errorf("process verify fees: %w", err), bugsnag.MetaData{"data": {"header": header}})
		return err
	}

	// Process Transactions
	startTx := time.Now()
	processResults, err := mp.txCoordinator.ProcessBlockTransactions(header, haveTime, mp.processingMode == core.ImportDb)
	mp.appStatusHandler.SetUInt64Value(
		core.MetricTxProcessingDuration,
		uint64(time.Since(startTx).Milliseconds()), // #nosec G115
	)
	if err != nil {
		_ = bugsnag.Notify(fmt.Errorf("process block transactions: %w", err), bugsnag.MetaData{"data": {"header": header}})
		return err
	}

	go getMetricsFromTXProcessed(
		processResults,
		mp.appStatusHandler,
	)

	err = mp.verifyBlockTrieRoots(header)
	if err != nil {
		return err
	}

	return nil
}

// forgetRefusedRequests forgets the requests made until now when the block being processed turned
// PQSignaturesV1 on. A syncing node asks for the transactions of the blocks ahead, and until the fork
// its interceptor refuses a message that holds a signature envelope, with every other transaction in
// it. Each one would still count as requested, and could not be requested again until that expires. A
// block that fails turns the fork off again, so each attempt at it does this. A node that built the
// block itself has the fork on already and keeps its requests.
func (mp *metaProcessor) forgetRefusedRequests(wasEnabled bool) {
	if !wasEnabled && mp.forkController.PQSignaturesV1() {
		mp.requestHandler.ResetRequests()
	}
}

// validateBlockAndRequestMissing wraps checkBlockValidity and, on an
// ErrBlockHashDoesNotMatch result, fires an async request for the missing
// parent header before returning the error to the caller.
func (mp *metaProcessor) validateBlockAndRequestMissing(headerHandler data.HeaderHandler) error {
	err := mp.checkBlockValidity(headerHandler)
	if err == nil {
		return nil
	}

	if errors.Is(err, process.ErrBlockHashDoesNotMatch) {
		log.Debug("requested missing header",
			"hash", headerHandler.GetParentHash(),
		)
		go mp.requestHandler.RequestHeader(headerHandler.GetParentHash())
	}

	return err
}

// dispatchAsyncHeaderMetrics clones the header and emits per-block metrics in
// a goroutine. ProcessBlock keeps mutating the original header pointer (e.g.,
// epochStartNativeStakingKapps -> SetBurnedUnclaimed), so handing the same
// reference to a background reader races on every field access.
func (mp *metaProcessor) dispatchAsyncHeaderMetrics(header *block.Block) {
	txCounts := mp.txCounter.getPoolCounts(mp.dataPool)
	log.Debug("total txs in pool", "counts", txCounts.String())

	metricsHeader, ok := header.Clone().(*block.Block)
	if !ok {
		log.Error("ProcessBlock: cloned header has unexpected type, skipping async metrics")
		return
	}

	go getMetricsFromHeader(
		metricsHeader,
		tools.SafeI64ToU64(txCounts.GetTotal()),
		mp.marshalizer,
		mp.appStatusHandler,
	)
}

// handleEpochStartBlock runs the epoch-start branch of ProcessBlock: process
// the epoch-start block, verify fees, and only then commit the side effects
// that no rollback can undo. verifyFees is the last check of the epoch start
// path, so it has to run before the side effects are applied, not after: it
// used to reject a block whose validators info and indexer notification had
// already been published. Each failure keeps its own bugsnag notification.
func (mp *metaProcessor) handleEpochStartBlock(header *block.Block) error {
	sideEffects, err := mp.processEpochStartBlock(header)
	if err != nil {
		return err
	}

	// Reads the proposal parameters this block just settled, matching the
	// proposer, which stamps the rewards into the header from the same set once
	// CreateEpochStartHeader has run (see applyHeader).
	err = mp.verifyFees(header)
	if err != nil {
		_ = bugsnag.Notify(fmt.Errorf("process verify fees: %w", err), bugsnag.MetaData{"data": {"header": header}})
		return err
	}

	return mp.applyEpochStartSideEffects(header, sideEffects)
}

// verifyBlockTrieRoots runs the three post-transaction trie-root checks
// (account, validator-statistics, kapp). Each failure is reported via bugsnag
// before being returned to the caller.
func (mp *metaProcessor) verifyBlockTrieRoots(header *block.Block) error {
	if !mp.verifyStateRootAccount(header.GetTrieRoot()) {
		log.Debug("processBlock.verifyStateRootAccount", "blockTrieRoot", logger.DisplayByteSlice(header.GetTrieRoot()))
		err := process.WrapBlockExecutionNotMatchingHeader(process.ErrRootStateDoesNotMatch)
		_ = bugsnag.Notify(fmt.Errorf("process account state: %w", err), bugsnag.MetaData{"data": {"header": header}})
		return err
	}

	err := mp.verifyValidatorStatisticsRootHash(header)
	if err != nil {
		_ = bugsnag.Notify(fmt.Errorf("process epoch validator state: %w", err), bugsnag.MetaData{"data": {"header": header}})
		return err
	}

	err = mp.verifyKAppRootHash(header)
	if err != nil {
		_ = bugsnag.Notify(fmt.Errorf("process kapp state: %w", err), bugsnag.MetaData{"data": {"header": header}})
		return err
	}

	return nil
}

// epochStartSideEffects holds the epoch start mutations that live outside the
// accounts snapshot and therefore cannot be undone by RevertStateToSnapshot:
// the nodes coordinator in-memory validators map and the indexer notification.
// They are collected during processing and applied only once the block is fully
// verified, so a rejected epoch start block leaves no trace behind.
type epochStartSideEffects struct {
	validatorsInfo   []*state.ValidatorInfo
	proposalsToIndex []string
}

// processEpochStartBlock processes the epoch start block and verifies its three
// trie roots. It returns the side effects for the caller to commit once every
// remaining check has passed, rather than applying them here.
func (mp *metaProcessor) processEpochStartBlock(
	header *block.Block,
) (*epochStartSideEffects, error) {
	sideEffects, err := mp.baseProcessEpochStartBlock(header)
	if err != nil {
		_ = bugsnag.Notify(fmt.Errorf("process epoch start block: %w", err), bugsnag.MetaData{"data": {"header": header}})
		return nil, err
	}

	// Same three trie roots as the non epoch start path, validated here after
	// the rewards, validator list and proposals updates. verifyBlockTrieRoots
	// reports each failure to bugsnag on its own.
	err = mp.verifyBlockTrieRoots(header)
	if err != nil {
		return nil, err
	}

	return sideEffects, nil
}

// applyEpochStartSideEffects commits the non-revertible epoch start mutations.
// It must only be called once every check of the epoch start block has passed:
// the three trie roots and the fee verification.
func (mp *metaProcessor) applyEpochStartSideEffects(
	header *block.Block,
	sideEffects *epochStartSideEffects,
) error {
	// Update nodes coodinator with new list of validators/peers
	err := mp.nodesCoordinator.SetEpochValidatorsInfo(header.GetEpoch(), sideEffects.validatorsInfo)
	if err != nil {
		return err
	}

	mp.holdSettledProposals(sideEffects.proposalsToIndex)

	return nil
}

func (mp *metaProcessor) holdSettledProposals(proposalIDs []string) {
	mp.mutSettledProposals.Lock()
	mp.settledProposals = proposalIDs
	mp.mutSettledProposals.Unlock()
}

func (mp *metaProcessor) takeSettledProposals() []string {
	mp.mutSettledProposals.Lock()
	defer mp.mutSettledProposals.Unlock()

	proposalIDs := mp.settledProposals
	mp.settledProposals = nil

	return proposalIDs
}

func (mp *metaProcessor) indexSettledProposals() {
	proposalIDs := mp.takeSettledProposals()
	if len(proposalIDs) == 0 || check.IfNil(mp.eventsProcessor) {
		return
	}

	mp.eventsProcessor.UpdateProposalsAndParameters(proposalIDs)
}

func (mp *metaProcessor) baseProcessEpochStartBlock(
	header *block.Block,
) (*epochStartSideEffects, error) {
	// Epoch Start does not handle any transaction, so Tx/Kapps Fees must be zero
	if header.GetTxCount() != 0 {
		return nil, process.ErrInvalidTXCount
	}

	if header.GetTxFees() != 0 ||
		header.GetKAppFees() != 0 ||
		header.GetTxBurnedFees() != 0 {
		return nil, process.ErrInvalidTXFees

	}

	currentRootHash, err := mp.validatorStatisticsProcessor.RootHash()
	if err != nil {
		return nil, err
	}

	// Get All Validators Info from PeerAccount List
	allValidatorsInfo, err := mp.validatorStatisticsProcessor.GetValidatorInfoForRootHash(currentRootHash)
	if err != nil {
		return nil, err
	}

	// process new rating and jail if bellow threshold
	err = mp.validatorStatisticsProcessor.ProcessRatingsEndOfEpoch(allValidatorsInfo, header.GetEpoch())
	if err != nil {
		return nil, err
	}

	// process proposals prior economics, as it could change economics model
	proposalsToIndex, err := mp.processProposalsEndOfEpoch(header)
	if err != nil {
		return nil, err
	}

	// distribute rewards, Set node as inactive/waiting/eligible based on stake
	// (will not change list if have been sent to jail)
	err = mp.processEconomicsEndOfEpoch(allValidatorsInfo, header)
	if err != nil {
		return nil, err
	}

	// reset rating and jail if needed... also returns update list to be set in nodes coordinator
	updatedList, err := mp.validatorStatisticsProcessor.ResetValidatorStatisticsAtNewEpoch(allValidatorsInfo)
	if err != nil {
		return nil, err
	}

	return &epochStartSideEffects{
		validatorsInfo:   updatedList,
		proposalsToIndex: proposalsToIndex,
	}, nil
}

func (mp *metaProcessor) verifyKAppRootHash(header *block.Block) error {
	err := mp.UpdateNativeStakingKapps(header)
	if err != nil {
		return err
	}

	// Inflation = Block + Staking Rewards - TXFee Burned
	// Stking Rewards not claimed are burned in EpochStart
	err = mp.UpdateKLVCirculationSupply(header.GetBlockRewards()+header.GetStakingRewards(), header.GetTxBurnedFees())
	if err != nil {
		return err
	}

	if !mp.verifyStateRootKApp(header.GetKAppsTrieRoot()) {
		log.Debug("kApp root hash mismatch", "received", header.GetKAppsTrieRoot())
		return process.WrapBlockExecutionNotMatchingHeader(fmt.Errorf("%w, received: %s, meta header nonce: %d",
			process.ErrRootStateDoesNotMatch,
			logger.DisplayByteSlice(header.GetKAppsTrieRoot()),
			header.Header.Nonce,
		))
	}

	return nil
}

func (mp *metaProcessor) verifyValidatorStatisticsRootHash(header *block.Block) error {
	currentBlockHeader := mp.currentOrGenesisHeader()

	validatorStatsRH, err := mp.validatorStatisticsProcessor.UpdatePeerState(header, currentBlockHeader)
	if err != nil {
		return err
	}

	if !bytes.Equal(validatorStatsRH, header.GetValidatorsTrieRoot()) {
		log.Debug("validator stats root hash mismatch",
			"computed", validatorStatsRH,
			"received", header.GetValidatorsTrieRoot(),
		)
		return fmt.Errorf("%w, metachain, computed: %s, received: %s, meta header nonce: %d",
			process.ErrValidatorStatsRootHashDoesNotMatch,
			logger.DisplayByteSlice(validatorStatsRH),
			logger.DisplayByteSlice(header.GetValidatorsTrieRoot()),
			header.Header.Nonce,
		)
	}

	return nil
}

func (mp *metaProcessor) checkEpochCorrectness(
	headerHandler data.HeaderHandler,
) error {
	currentBlockHeader := mp.blockChain.GetCurrentBlockHeader()
	if check.IfNil(currentBlockHeader) {
		return nil
	}

	isEpochIncorrect := headerHandler.GetEpoch() != currentBlockHeader.GetEpoch() &&
		mp.epochStartTrigger.Epoch() == currentBlockHeader.GetEpoch()
	if isEpochIncorrect {
		log.Warn("epoch does not match", "currentHeaderEpoch", currentBlockHeader.GetEpoch(), "receivedHeaderEpoch", headerHandler.GetEpoch(), "epochStartTrigger", mp.epochStartTrigger.Epoch())
		return process.ErrEpochDoesNotMatch
	}

	isEpochIncorrect = mp.epochStartTrigger.IsEpochStart() &&
		mp.epochStartTrigger.EpochStartSlot() <= headerHandler.GetSlot() &&
		headerHandler.GetEpoch() != currentBlockHeader.GetEpoch()+1
	if isEpochIncorrect {
		log.Warn("is epoch start and epoch does not match",
			"currentHeaderEpoch", currentBlockHeader.GetEpoch(),
			"receivedHeaderEpoch", headerHandler.GetEpoch(),
			"epochStartTrigger", mp.epochStartTrigger.Epoch(),
			"epochStartSlot", mp.epochStartTrigger.EpochStartSlot(),
			"headerSlot", headerHandler.GetSlot(),
		)
		return process.ErrEpochDoesNotMatch
	}

	return nil
}

// epochStateReverter is implemented by the concrete epoch-start trigger to allow
// snapshotting and restoring its in-memory epoch state without a full storage
// reload. It is declared here (structural typing) so restoring the trigger does
// not require widening the public EpochStartTriggerHandler interface.
type epochStateReverter interface {
	EpochStateSnapshot() (epoch uint32, isEpochStart bool, currentSlot, currEpochStartSlot, prevEpochStartSlot, nextEpochStartSlot uint64)
	RestoreEpochState(epoch uint32, isEpochStart bool, currentSlot, currEpochStartSlot, prevEpochStartSlot, nextEpochStartSlot uint64)
}

// snapshotEpochTrigger captures the current in-memory epoch state of the trigger
// and returns a closure that restores it. It returns nil when the trigger does
// not support snapshotting (e.g. disabled/stub implementations).
func snapshotEpochTrigger(trigger process.EpochStartTriggerHandler) func() {
	reverter, ok := trigger.(epochStateReverter)
	if !ok {
		return nil
	}

	epoch, isEpochStart, currentSlot, currEpochStartSlot, prevEpochStartSlot, nextEpochStartSlot := reverter.EpochStateSnapshot()
	return func() {
		reverter.RestoreEpochState(epoch, isEpochStart, currentSlot, currEpochStartSlot, prevEpochStartSlot, nextEpochStartSlot)
	}
}

// capturePendingRevert snapshots the epoch-sensitive in-memory state before a block
// advances it. An earlier snapshot is kept: it is the state of the last committed block,
// which is what an uncommitted block reverts to. The live proposal parameters are not
// snapshotted: every revert reloads them from the reverted KApp trie.
func (mp *metaProcessor) capturePendingRevert() {
	if mp.pendingRevert.Load() != nil {
		return
	}

	prevCurrentHeader := mp.currentOrGenesisHeader()
	prevEpoch := epochToRestore(mp.epochNotifier.CurrentEpoch(), prevCurrentHeader)
	restoreEpochTrigger := snapshotEpochTrigger(mp.epochStartTrigger)

	restore := func() {
		// the notifier also reverts the fork flags derived from it
		mp.epochNotifier.CheckEpoch(prevEpoch)
		mp.requestHandler.SetEpoch(prevEpoch)
		if !check.IfNil(prevCurrentHeader) {
			mp.blockChainHook.SetCurrentHeader(prevCurrentHeader)
		}
		if restoreEpochTrigger != nil {
			restoreEpochTrigger()
		}
	}
	mp.pendingRevert.CompareAndSwap(nil, &restore)
}

// restorePendingEpoch runs the pending revert, if any, once.
func (mp *metaProcessor) restorePendingEpoch() {
	if restore := mp.pendingRevert.Swap(nil); restore != nil {
		(*restore)()
	}
}

// epochToRestore is the epoch a rejected block returns the fork flags to. The notifier holds 0
// from a start until the first block advances it, while the committed head is already in a later
// epoch: restoring 0 there switches every fork off, and the revert then reloads the proposal
// parameters with the defaults of no fork, dropping the ones the trie never held (GasMultiplier,
// MaxGasPerTX), so every contract call gets 0 gas on each retry of the block. The head is the
// state the revert goes back to, so its epoch wins whenever the notifier lags behind it.
func epochToRestore(notifierEpoch uint32, head data.HeaderHandler) uint32 {
	if check.IfNil(head) || head.GetEpoch() <= notifierEpoch {
		return notifierEpoch
	}

	return head.GetEpoch()
}

// CreateBlock creates the final block and header for the current slot
func (mp *metaProcessor) CreateBlock(
	initialHdr data.HeaderHandler,
	haveTime func() bool,
) (data.HeaderHandler, error) {
	if check.IfNil(initialHdr) {
		return nil, process.ErrNilBlockHeader
	}

	blk, ok := initialHdr.(*block.Block)
	if !ok {
		return nil, common.ErrWrongTypeAssertion
	}

	mp.holdSettledProposals(nil)

	// the leader advances the same state as ProcessBlock; undone if the block never commits
	mp.capturePendingRevert()

	mp.epochStartTrigger.Update(initialHdr.GetSlot(), initialHdr.GetNonce())
	blk.Header.Epoch = mp.epochStartTrigger.Epoch()
	blk.Header.SoftwareVersion = []byte(mp.headerIntegrityVerifier.GetVersion(blk.Header.Epoch))
	mp.epochNotifier.CheckEpoch(blk.GetEpoch())
	mp.blockChainHook.SetCurrentHeader(initialHdr)

	mp.kAppController.GetValidatorsKApp().GetAccountsCacher().ResetAll(
		mp.forkController.ProcessorFlowITOPrice(),
	)

	if mp.accountsDB[state.UserAccountsState].JournalLen() != 0 {
		return nil, process.ErrAccountStateDirty
	}
	err := mp.processIfFirstBlockAfterEpochStart()
	if err != nil {
		return nil, err
	}

	if mp.epochStartTrigger.IsEpochStart() {
		err := mp.updateEpochStartHeader(blk)
		if err != nil {
			return nil, err
		}

		err = mp.CreateEpochStartHeader(blk)
		if err != nil {
			return nil, err
		}
	} else {
		err := mp.createBlockHeader(blk, haveTime)
		if err != nil {
			return nil, err
		}
	}

	// update block info
	err = mp.applyHeader(blk)
	if err != nil {
		return nil, err
	}
	mp.requestHandler.SetEpoch(blk.GetEpoch())

	return blk, nil
}

func (mp *metaProcessor) isPreviousBlockEpochStart() (uint32, bool) {
	blockHeader := mp.currentOrGenesisHeader()

	return blockHeader.GetEpoch(), blockHeader.GetIsEpochStart()
}

func (mp *metaProcessor) processIfFirstBlockAfterEpochStart() error {
	epoch, isPreviousEpochStart := mp.isPreviousBlockEpochStart()
	if !isPreviousEpochStart {
		return nil
	}

	nodesForcedToStay, err := mp.validatorStatisticsProcessor.SaveNodesCoordinatorUpdates(epoch)
	if err != nil {
		return err
	}

	_ = nodesForcedToStay

	return nil
}

func (mp *metaProcessor) updateEpochStartHeader(blk *block.Block) error {
	sw := tools.NewStopWatch()
	sw.Start("createEpochStartForMetablock")
	defer func() {
		sw.Stop("createEpochStartForMetablock")
		log.Debug("epochStartHeaderDataCreation", sw.GetMeasurements()...)
	}()

	blk.Header.IsEpochStart = true
	blk.Header.PrevEpochStartSlot = mp.epochStartTrigger.PrevEpochStartSlot()

	return nil
}

func (mp *metaProcessor) CreateEpochStartHeader(blk *block.Block) error {
	mp.createBlockStarted()

	log.Debug("started creating epoch start block header",
		"epoch", blk.GetEpoch(),
		"slot", blk.GetSlot(),
		"nonce", blk.GetNonce(),
	)

	sideEffects, err := mp.baseProcessEpochStartBlock(blk)
	if err != nil {
		return err
	}

	// on the proposer path there are no trie roots to verify - they are computed
	// from this very execution - so the side effects are applied right away,
	// preserving the previous behaviour for block creation
	return mp.applyEpochStartSideEffects(blk, sideEffects)
}

// revertFailedCommit undoes a failed CommitBlock: before commitEpochStart it reverts to the
// snapshot; once CommitBlock has started writing it recreates the tries and the trigger from the head.
func (mp *metaProcessor) revertFailedCommit(headerHandler data.HeaderHandler, committing bool) {
	if !committing {
		mp.RevertStateToSnapshot(headerHandler)
		return
	}

	// commitEpochStart and commitAll wrote past the snapshot: a trie saved before the failure
	// fails the retry's root check, which sync drops as a rejected body without a rollback, and
	// SetProcessed leaves the trigger on the failed epoch start. Recreate the tries from the
	// head before any reload, or the reload reads the trie commitAll already saved.
	head := mp.currentOrGenesisHeader()
	if check.IfNil(head) {
		mp.RevertStateToSnapshot(headerHandler)
		return
	}

	report := func(step string, err error) {
		log.Error("revertFailedCommit: "+step, "nonce", head.GetNonce(), "error", err.Error())
		_ = bugsnag.Notify(fmt.Errorf("revertFailedCommit: %s: %w", step, err),
			bugsnag.MetaData{"data": {"nonce": head.GetNonce()}})
	}

	err := mp.RevertStateToBlock(head)
	if err == nil {
		return
	}
	report("revert to the head", err)

	// RecreateTrie of the user trie may have failed before the KApp recreate, the Peer revert,
	// the trigger revert and the reload: still put those back on the head. SetProcessed already
	// pointed epochStartBlock at the failed block, so a trigger left unrestored rejects the retry.
	if err = mp.accountsDB[state.KAppAccountsState].RecreateTrie(head.GetKAppsTrieRoot()); err != nil {
		report("recreate kapp trie", err)
	}
	if err = mp.validatorStatisticsProcessor.RevertPeerState(head); err != nil {
		report("revert peer state", err)
	}
	if err = mp.epochStartTrigger.RevertStateToBlock(head); err != nil {
		report("revert epoch start trigger", err)
	}
	if err = mp.reloadProposalParameters(); err != nil {
		report("reload proposal parameters", err)
	}
}

// currentOrGenesisHeader is the chain head, or genesis before block 1 commits.
func (mp *metaProcessor) currentOrGenesisHeader() data.HeaderHandler {
	head := mp.blockChain.GetCurrentBlockHeader()
	if check.IfNil(head) {
		return mp.blockChain.GetGenesisHeader()
	}

	return head
}

// CommitBlock commits the block in the blockchain if everything was checked successfully
func (mp *metaProcessor) CommitBlock(
	headerHandler data.HeaderHandler,
) error {
	startCommitBlock := time.Now()

	defer func() {
		mp.appStatusHandler.SetUInt64Value(
			core.MetricBlockCommitDuration,
			uint64(time.Since(startCommitBlock).Milliseconds()), // #nosec G115
		)
	}()
	var err error
	committing := false
	defer func() {
		if err != nil {
			mp.revertFailedCommit(headerHandler, committing)
		}
	}()

	if check.IfNil(headerHandler) {
		return process.ErrNilBlockHeader
	}

	log.Debug("started committing block",
		"epoch", headerHandler.GetEpoch(),
		"slot", headerHandler.GetSlot(),
		"nonce", headerHandler.GetNonce(),
	)

	err = mp.checkBlockValidity(headerHandler)
	if err != nil {
		return err
	}

	mp.store.SetEpochForPutOperation(headerHandler.GetEpoch())

	header, ok := headerHandler.(*block.Block)
	if !ok {
		err = common.ErrWrongTypeAssertion
		return err
	}

	marshalizedHeader, err := mp.marshalizer.Marshal(header.Header)
	if err != nil {
		return err
	}

	marshalizedBlock, err := mp.marshalizer.Marshal(header)
	if err != nil {
		return err
	}

	mp.commitEpochStart(header)
	committing = true
	headerHash := mp.hasher.Compute(string(marshalizedHeader))
	mp.saveHeader(header, headerHash, marshalizedBlock)

	mp.saveBody(header)

	// SC logs are cached during execution and persisted only once the block has
	// passed validation. Not critical: a missing log costs an API detail, never state.
	errNotCriticalLogs := mp.txCoordinator.SaveLogsToStorage()
	if errNotCriticalLogs != nil {
		log.Debug("txCoordinator.SaveLogsToStorage", "error", errNotCriticalLogs.Error())
	}

	err = mp.commitAll()
	if err != nil {
		return err
	}

	mp.validatorStatisticsProcessor.DisplayRatings(header.GetEpoch())

	log.Info("meta block has been committed successfully",
		"epoch", header.GetEpoch(),
		"slot", header.GetSlot(),
		"nonce", header.GetNonce(),
		"hash", headerHash)

	errNotCritical := mp.forkDetector.AddHeader(header, headerHash, process.BHProcessed, nil, nil)
	if errNotCritical != nil {
		log.Debug("forkDetector.AddHeader", "error", errNotCritical.Error())
	}

	log.Debug("highest final meta block",
		"nonce", mp.forkDetector.GetHighestFinalBlockNonce(),
	)

	lastMetaBlock := mp.blockChain.GetCurrentBlockHeader()
	mp.updateState(lastMetaBlock)

	// set blockchain header info atomically so readers cannot observe a
	// mismatched (header, hash) pair between the two updates
	err = mp.blockChain.SetCurrentBlockHeaderAndHash(header, headerHash)
	if err != nil {
		return err
	}

	// the head is committed; a failure before this still restores the pre-block snapshot
	mp.pendingRevert.Store(nil)

	mp.tpsBenchmark.Update(lastMetaBlock)

	mp.indexBlock(header, headerHash, header, lastMetaBlock)
	mp.indexSettledProposals()
	highestFinalBlockNonce := mp.forkDetector.GetHighestFinalBlockNonce()
	saveMetricsForCommitBlock(mp.appStatusHandler, header, headerHash, mp.nodesCoordinator, highestFinalBlockNonce)

	go mp.txCounter.displayLogInfo(
		header,
		headerHash,
		mp.appStatusHandler,
		uint64(mp.slotManager.TimeDuration().Seconds()),
	)

	headerInfo := &bootstrapStorage.BootstrapHeaderInfo{
		Epoch: header.GetEpoch(),
		Nonce: header.GetNonce(),
		Hash:  headerHash,
	}

	nodesCoordinatorKey := mp.nodesCoordinator.GetSavedStateKey()
	epochStartKey := mp.epochStartTrigger.GetSavedStateKey()

	args := &bootStorerDataArgs{
		headerInfo:                 headerInfo,
		slot:                       header.GetSlot(),
		nodesCoordinatorConfigKey:  nodesCoordinatorKey,
		epochStartTriggerConfigKey: epochStartKey,
		highestFinalBlockNonce:     highestFinalBlockNonce,
	}

	mp.prepareDataForBootStorer(args)

	mp.blockSizeThrottler.Succeed(header.GetSlot())

	mp.displayPoolsInfo()

	errNotCritical = mp.removeTxsFromPools(header)
	if errNotCritical != nil {
		log.Debug("removeTxsFromPools", "error", errNotCritical.Error())
	}

	mp.cleanupPools(headerHandler)

	return nil
}

func (mp *metaProcessor) displayPoolsInfo() {
	headersPool := mp.dataPool.Headers()

	log.Debug("pools info",
		"total headers", headersPool.Len(),
		"headers pool capacity", headersPool.MaxSize(),
	)
}

func (mp *metaProcessor) updateState(lastMetaBlock data.HeaderHandler) {
	if check.IfNil(lastMetaBlock) {
		log.Debug("updateState nil header")
		return
	}

	mp.validatorStatisticsProcessor.SetLastFinalizedRootHash(lastMetaBlock.GetValidatorsTrieRoot())

	prevHeader, errNotCritical := process.GetHeader(
		lastMetaBlock.GetParentHash(),
		mp.dataPool.Headers(),
		mp.marshalizer,
		mp.store,
	)
	if errNotCritical != nil {
		log.Debug("could not get meta header from storage", "error", errNotCritical.Error())
		return
	}

	if lastMetaBlock.GetIsEpochStart() {
		// Skip epoch snapshots during import-db mode to prevent TrieSnapshot directory growth
		// and memory accumulation from multiple LevelDB instances (see KLC-2057)
		if mp.processingMode == core.ImportDb {
			log.Trace("skipping epoch snapshot in import-db mode", "epoch", lastMetaBlock.GetEpoch())
		} else {
			log.Debug("trie snapshot", "rootHash", lastMetaBlock.GetTrieRoot())
			ctx := context.Background()
			mp.accountsDB[state.UserAccountsState].SnapshotState(lastMetaBlock.GetTrieRoot(), ctx)
			mp.accountsDB[state.PeerAccountsState].SnapshotState(lastMetaBlock.GetValidatorsTrieRoot(), ctx)
			mp.accountsDB[state.KAppAccountsState].SnapshotState(lastMetaBlock.GetKAppsTrieRoot(), ctx)
		}
	}

	mp.updateStateStorage(
		lastMetaBlock,
		lastMetaBlock.GetTrieRoot(),
		prevHeader.GetTrieRoot(),
		mp.accountsDB[state.UserAccountsState],
	)

	mp.updateStateStorage(
		lastMetaBlock,
		lastMetaBlock.GetValidatorsTrieRoot(),
		prevHeader.GetValidatorsTrieRoot(),
		mp.accountsDB[state.PeerAccountsState],
	)

	mp.updateStateStorage(
		lastMetaBlock,
		lastMetaBlock.GetKAppsTrieRoot(),
		prevHeader.GetKAppsTrieRoot(),
		mp.accountsDB[state.KAppAccountsState],
	)
}

func (mp *metaProcessor) commitEpochStart(header *block.Block) {
	if header.GetIsEpochStart() {
		mp.epochStartTrigger.SetProcessed(header)
		// TODO: save to storage
		// go mp.validatorInfoCreator.SaveValidatorInfoBlocksToStorage(header, body)
	} else {
		currentHeader := mp.blockChain.GetCurrentBlockHeader()
		if !check.IfNil(currentHeader) && currentHeader.GetIsEpochStart() {
			mp.epochStartTrigger.SetFinalityAttestingSlot(header.GetSlot())
			// TODO: check this process
			// mp.nodesCoordinator.ShuffleOutForEpoch(currentHeader.GetEpoch())
		}
	}
}

// RevertStateToBlock recreates the state tries to the root hashes indicated by the provided header
func (mp *metaProcessor) RevertStateToBlock(header data.HeaderHandler) error {
	mp.holdSettledProposals(nil)

	// an uncommitted block hands its epoch advance back first, or the trigger stays in its
	// epoch start; the trigger revert below then follows the committed chain, and the reload
	// at the end sets the parameters from the recreated trie
	mp.restorePendingEpoch()

	err := mp.accountsDB[state.UserAccountsState].RecreateTrie(header.GetTrieRoot())
	if err != nil {
		log.Debug("recreate trie with error for header",
			"nonce", header.GetNonce(),
			"hash", header.GetTrieRoot(),
			"error", err.Error(),
		)

		return err
	}

	err = mp.accountsDB[state.KAppAccountsState].RecreateTrie(header.GetKAppsTrieRoot())
	if err != nil {
		log.Debug("recreate kapps trie with error for header",
			"nonce", header.GetNonce(),
			"hash", header.GetTrieRoot(),
			"error", err.Error(),
		)

		return err
	}

	err = mp.validatorStatisticsProcessor.RevertPeerState(header)
	if err != nil {
		log.Debug("revert peer state with error for header",
			"nonce", header.GetNonce(),
			"validators root hash", header.GetValidatorsTrieRoot(),
			"error", err.Error(),
		)

		return err
	}

	err = mp.epochStartTrigger.RevertStateToBlock(header)
	if err != nil {
		log.Debug("revert epoch start trigger for header",
			"nonce", header.GetNonce(),
			"error", err,
		)
		return err
	}

	// realign the fork flags once a controller is published; storage bootstrap has not published one
	mp.blockChainHook.SetCurrentHeader(header)
	if !check.IfNil(mp.proposalController.Get()) && mp.epochNotifier.CurrentEpoch() != header.GetEpoch() {
		mp.epochNotifier.CheckEpoch(header.GetEpoch())
		mp.requestHandler.SetEpoch(header.GetEpoch())
	}

	return mp.reloadProposalParameters()
}

// RevertStateToSnapshot undoes a block that was processed or created but not committed:
// it restores the epoch state the block advanced, reverts the accounts, then reloads the
// proposal parameters from the reverted KApp trie. Worker.Extend reaches it after a
// successful ProcessBlock, so the epoch start trigger must be restored here too, or it
// keeps rejecting the retried epoch start block (KLC-2814).
func (mp *metaProcessor) RevertStateToSnapshot(header data.HeaderHandler) {
	// fork flags first: the reload backfills the defaults of every fork active at the
	// restored epoch, not the reverted one
	mp.restorePendingEpoch()

	mp.baseProcessor.RevertStateToSnapshot(header)

	err := mp.reloadProposalParameters()
	if err != nil {
		// the live set no longer matches the committed state, and fees are computed from it
		log.Error("RevertStateToSnapshot: reload proposal parameters", "error", err.Error())
		_ = bugsnag.Notify(fmt.Errorf("RevertStateToSnapshot: reload proposal parameters: %w", err),
			bugsnag.MetaData{"data": {"header": header}})
	}
}

// reloadProposalParameters replaces the live parameter set with the one in the KApp trie,
// which no accounts snapshot covers. It merges the defaults of the active forks, so restore
// the fork flags first (KLC-2814).
func (mp *metaProcessor) reloadProposalParameters() error {
	live := mp.proposalController.Get()
	if check.IfNil(live) {
		// storage bootstrap reverts before the node publishes the controller
		return nil
	}

	_, current, err := mp.loadProposalController()
	if errors.Is(err, common.ErrNilTrie) {
		// genesis holds no proposal KApp: startup writes it and block 1 commits it, so a
		// revert to genesis starts from the defaults, as StartProposalsKApp does
		current, err = &kapps.ProposalController{}, nil
	}
	if err != nil {
		return err
	}

	mergeInitialParameters(current, mp.forkController)
	live.RestoreParameters(current.ActiveParameters)

	return nil
}

// receivedHeader is a call back function which is called when a new header
// is added in the headers pool
func (mp *metaProcessor) receivedHeader(headerHandler data.HeaderHandler, headerHash []byte) {
	blk, ok := headerHandler.(*block.Block)
	if !ok {
		log.Warn("cannot convert data.HeaderHandler in *block.Block")
		return
	}

	log.Trace("block received header from network",
		"slot", blk.GetSlot(),
		"nonce", blk.GetNonce(),
		"hash", headerHash,
	)
}

// applyHeader creates a block header list
func (mp *metaProcessor) applyHeader(blk *block.Block) error {
	sw := tools.NewStopWatch()
	sw.Start("applyHeader")
	defer func() {
		sw.Stop("applyHeader")

		log.Debug("measurements", sw.GetMeasurements()...)
	}()

	if check.IfNil(blk) {
		return process.ErrNilBlockHeader
	}

	var err error

	blk.Header.Epoch = mp.epochStartTrigger.Epoch()
	blk.Header.TrieRoot = mp.getRootHashAccount()
	blk.Header.TxCount = uint32(len(blk.TxHashes)) // #nosec G115
	blk.Header.TxFees = mp.feeHandler.GetAccumulatedTxFees()
	blk.Header.TxBurnedFees = mp.feeHandler.GetAccumulatedTxFees() - mp.validatorStatisticsProcessor.LeaderRewards(blk.GetTxFees())
	blk.Header.KAppFees = mp.feeHandler.GetAccumulatedKAppFees()
	blk.Header.BlockRewards = mp.proposalController.Get().GetParameterInt(kapps.EnumParameter_BlockRewards)
	blk.Header.StakingRewards = mp.proposalController.Get().GetParameterInt(kapps.EnumParameter_StakingRewards)

	sw.Start("UpdatePeerState")
	currentBlockHeader := mp.currentOrGenesisHeader()

	blk.Header.ValidatorsTrieRoot, err = mp.validatorStatisticsProcessor.UpdatePeerState(blk, currentBlockHeader)
	sw.Stop("UpdatePeerState")
	if err != nil {
		return err
	}

	sw.Start("UpdateNativeStakingKapps")
	err = mp.UpdateNativeStakingKapps(blk)
	if err != nil {
		return err
	}
	sw.Stop("UpdateNativeStakingKapps")

	// Inflation = Block + Staking Rewards - TXFee Burned
	// Staking Rewards not claimed are burned in EpochStart
	err = mp.UpdateKLVCirculationSupply(blk.GetBlockRewards()+blk.GetStakingRewards(), blk.GetTxBurnedFees())
	if err != nil {
		return err
	}
	blk.Header.KAppsTrieRoot = mp.getRootHashKApp()

	marshalizedBody, err := mp.marshalizer.Marshal(blk)
	if err != nil {
		return err
	}
	mp.blockSizeThrottler.Add(blk.GetSlot(), uint32(len(marshalizedBody))) // #nosec G115

	return nil
}

// CreateNewHeader creates a new header
func (mp *metaProcessor) CreateNewHeader(slot uint64, nonce uint64) data.HeaderHandler {
	blk := &block.Block{
		Header: &block.BlockHeader{
			Nonce: nonce,
			Slot:  slot,
		},
	}

	return blk
}

// MarshalizedDataToBroadcast prepares underlying data into a marshalized object according to destination
func (mp *metaProcessor) MarshalizedDataToBroadcast(
	hdr data.HeaderHandler,
) ([]byte, [][]byte, error) {
	if check.IfNil(hdr) {
		return nil, nil, process.ErrNilBlockHeader
	}

	body, ok := hdr.(*block.Block)
	if !ok {
		return nil, nil, process.ErrWrongTypeAssertion
	}

	mrsTxs, err := mp.txCoordinator.CreateMarshalizedData(body)
	if err != nil {
		log.Warn("metaProcessor.CreateMarshalizedData.Marshal", "error", err.Error())
	}

	mrsData, err := mp.marshalizer.Marshal(body)
	if err != nil {
		log.Error("metaProcessor.MarshalizedDataToBroadcast.Marshal", "error", err.Error())
		return nil, nil, err
	}

	return mrsData, mrsTxs, nil
}

// IsInterfaceNil returns true if there is no value under the interface
func (mp *metaProcessor) IsInterfaceNil() bool {
	return mp == nil
}

// RestoreBlockIntoPools restores the block into associated pools
func (mp *metaProcessor) RestoreBlockIntoPools(headerHandler data.HeaderHandler) error {
	if check.IfNil(headerHandler) {
		return process.ErrNilBlockHeader
	}

	blk, ok := headerHandler.(*block.Block)
	if !ok {
		return common.ErrWrongTypeAssertion
	}

	hdrHash, err := tools.CalculateHash(mp.marshalizer, mp.hasher, blk.Header)
	if err != nil {
		return err
	}

	headersPool := mp.dataPool.Headers()

	header, errNotCritical := process.GetHeaderFromStorage(hdrHash, mp.marshalizer, mp.store)
	if errNotCritical != nil {
		log.Debug("header not found in BlockUnit",
			"hash", hdrHash,
		)
	}

	headersPool.AddHeader(hdrHash, header)

	hdrNonceHashDataUnit := retriever.HdrNonceHashDataUnit
	storer := mp.store.GetStorer(hdrNonceHashDataUnit)
	nonceToByteSlice := mp.uint64Converter.ToByteSlice(header.GetNonce())
	errNotCritical = storer.Remove(nonceToByteSlice)
	if errNotCritical != nil {
		log.Debug("HdrNonceHashDataUnit.Remove", "error", errNotCritical.Error())
	}

	mp.restoreBlockHeader(blk)

	return nil
}

func (bp *baseProcessor) restoreBlockHeader(blk *block.Block) {
	restoredTxNr, errNotCritical := bp.txCoordinator.RestoreBlockDataFromStorage(blk)
	if errNotCritical != nil {
		log.Debug("restoreBlockHeader RestoreBlockDataFromStorage", "error", errNotCritical.Error())
	}

	go bp.txCounter.subtractRestoredTxs(restoredTxNr)
}

// createBlockHeader -
func (mp *metaProcessor) createBlockHeader(blk *block.Block, haveTime func() bool) error {
	mp.createBlockStarted()

	mp.blockSizeThrottler.ComputeCurrentMaxSize()

	log.Debug("started creating block header",
		"epoch", blk.GetEpoch(),
		"slot", blk.GetSlot(),
		"nonce", blk.GetNonce(),
	)

	if !haveTime() {
		log.Debug("metaProcessor.createBlock", "error", process.ErrTimeIsOut)
		return nil
	}

	startTime := time.Now()
	processResults, err := mp.txCoordinator.CreateAndProcessBlockTransactions(blk, haveTime)
	elapsedTime := time.Since(startTime)
	log.Debug("elapsed time to select tx and create block",
		"time [s]", elapsedTime.Seconds(),
	)
	if err != nil {
		log.Debug("createAndProcessBlock", "error", err.Error())
	}

	if processResults != nil {
		log.Debug("select tx and create block results",
			"Num Txs", processResults.Length(),
			"Txs Size", processResults.Size(),
		)
	}

	return nil
}

func (mp *metaProcessor) indexValidatorsRating() {
	if !mp.indexRating || check.IfNil(mp.eventsProcessor) {
		return
	}

	latestHash, err := mp.validatorStatisticsProcessor.RootHash()
	if err != nil {
		log.Error("indexValidatorsRating Get RootHash", "err", err.Error())
		return
	}

	validators, err := mp.validatorStatisticsProcessor.GetValidatorAccountRootHash(latestHash)
	if err != nil {
		log.Error("indexValidatorsRating GetValidatorAccountRootHash", "err", err.Error())
		return
	}

	mp.eventsProcessor.SaveValidatorsRating(validators)
}

func (mp *metaProcessor) indexEpochInfo(
	epoch uint32,
) {
	if check.IfNil(mp.eventsProcessor) {
		return
	}

	latestHash, err := mp.validatorStatisticsProcessor.RootHash()
	if err != nil {
		log.Error("indexValidatorsRating Get RootHash", "err", err.Error())
		return
	}

	validators, err := mp.validatorStatisticsProcessor.GetValidatorAccountRootHash(latestHash)
	if err != nil {
		log.Error("indexValidatorsRating GetValidatorAccountRootHash", "err", err.Error())
		return
	}

	mp.eventsProcessor.SaveEpochInfo(epoch, validators)
}

func (mp *metaProcessor) indexBlock(
	header data.HeaderHandler,
	headerHash []byte,
	metaBlock *block.Block,
	lastMetaBlock data.HeaderHandler,
) {
	if check.IfNil(mp.eventsProcessor) || !mp.eventsProcessor.Enabled() {
		return
	}

	pool := &indexer.Pool{
		Txs:  mp.txCoordinator.GetAllCurrentUsedTxs(),
		Logs: mp.txCoordinator.GetAllCurrentLogs(),
	}

	log.Debug("preparing to index block", "hash", headerHash, "nonce", metaBlock.GetNonce(), "slot", metaBlock.GetSlot())

	consensusValidators, err := mp.nodesCoordinator.ComputeConsensusGroup(metaBlock.GetPrevRandSeed(), metaBlock.GetSlot(), metaBlock.GetEpoch())
	if err != nil {
		return
	}

	var publicKeys []string
	for i, validator := range consensusValidators {
		validatorSigned := (metaBlock.PubKeysBitmap[i/8] & (1 << (uint16(i) % 8))) != 0 // #nosec G115
		if validatorSigned {
			publicKeys = append(publicKeys, hex.EncodeToString(validator.PubKey()))
		}
	}

	args := &indexer.ArgsSaveBlockData{
		HeaderHash:       headerHash,
		Header:           header,
		Signer:           metaBlock.GetProducerSignature(),
		TransactionsPool: pool,
		Validators:       publicKeys,
	}
	mp.eventsProcessor.SaveBlock(args)
	log.Debug("indexed block", "hash", headerHash, "nonce", metaBlock.GetNonce(), "slot", metaBlock.GetSlot())

	if lastMetaBlock != nil && lastMetaBlock.GetIsEpochStart() {
		mp.indexEpochInfo(metaBlock.GetEpoch())
		return
	}

	mp.indexValidatorsRating()
}

func (mp *metaProcessor) processEconomicsEndOfEpoch(validatorInfos []*state.ValidatorInfo, headerHandler data.HeaderHandler) error {
	epoch := headerHandler.GetEpoch()
	minNodes, nodesToShuffle := mp.nodesCoordinator.ElectionLimits(epoch)
	election := kapp.ElectionParams{
		Randomness:     headerHandler.GetPrevRandSeed(),
		MinNodes:       minNodes,
		NodesToShuffle: nodesToShuffle,
	}

	err := mp.kAppController.GetValidatorsKApp().ProcessEconomicsEndOfEpoch(epoch, validatorInfos, election)
	if err != nil {
		return err
	}

	// Roll FPR
	err = mp.epochStartNativeStakingKapps(headerHandler)
	if err != nil {
		return err
	}

	return nil
}

// SetNumProcessedObj will set the num of processed transactions
func (mp *metaProcessor) SetNumProcessedObj(numObj uint64) {
	mp.txCounter.totalTxs = numObj
}

func (mp *metaProcessor) UpdateNativeStakingKapps(blk data.HeaderHandler) error {
	staking, klv, kfi, err := mp.getNativeStakingKApps()
	if err != nil {
		return err
	}

	// accumulate current epoch in tmp field, update slice on epoch start...
	klv.CurrentFPRAmount += blk.GetStakingRewards()
	kfi.CurrentFPRAmount += blk.GetKAppFees()

	return mp.setNativeStakingKApps(staking, klv, kfi)
}

func (mp *metaProcessor) epochStartNativeStakingKapps(blk data.HeaderHandler) error {
	staking, klv, kfi, err := mp.getNativeStakingKApps()
	if err != nil {
		return err
	}

	maxEpochUnclaimed := mp.proposalController.Get().GetParameterInt(kapps.EnumParameter_MaxEpochsUnclaimed)

	amountKLVToBurn := int64(0)
	if mp.forkController.FixAuditChangesV6() {
		amountKLVToBurn = trimExpiredFPR(klv, maxEpochUnclaimed)
	} else if len(klv.FPR) == int(maxEpochUnclaimed) {
		amountKLVToBurn = klv.FPR[0].TotalAmount - klv.FPR[0].TotalClaimed

		klv.FPR = klv.FPR[1:]
	}

	klv.FPR = append(klv.FPR, &kapps.FPRData{
		TotalAmount:  klv.GetCurrentFPRAmount(),
		TotalStaked:  klv.GetTotalStaked(),
		Epoch:        blk.GetEpoch(),
		TotalClaimed: 0,
	})

	amountKLVToBurnKFI := int64(0)
	if mp.forkController.FixAuditChangesV6() {
		amountKLVToBurnKFI = trimExpiredFPR(kfi, maxEpochUnclaimed)
	} else if len(kfi.FPR) == int(maxEpochUnclaimed) {
		amountKLVToBurnKFI = kfi.FPR[0].TotalAmount - kfi.FPR[0].TotalClaimed

		kfi.FPR = kfi.FPR[1:]
	}

	kfi.FPR = append(kfi.FPR, &kapps.FPRData{
		TotalAmount:  kfi.GetCurrentFPRAmount(),
		TotalStaked:  kfi.GetTotalStaked(),
		Epoch:        blk.GetEpoch(),
		TotalClaimed: 0,
	})

	// Reset current FPR amount
	klv.CurrentFPRAmount = 0
	kfi.CurrentFPRAmount = 0

	burned := amountKLVToBurn + amountKLVToBurnKFI
	// Inflation = Block + Staking Rewards - TXFee Burned
	// Stking Rewards not claimed are burned in EpochStart
	// Burn unclaimed rewards
	err = mp.UpdateKLVCirculationSupply(0, burned)
	if err != nil {
		return err
	}

	blk.SetBurnedUnclaimed(burned)

	return mp.setNativeStakingKApps(staking, klv, kfi)
}

// trimExpiredFPR drops the oldest entries until the one about to be appended fits
// within maxEpochUnclaimed, and returns their unclaimed remainder, which is burned.
// It is the FixAuditChangesV6 trim: the equality check it replaces stopped matching
// for good once a proposal lowered the parameter below the current length, so the
// list grew by one entry per epoch and nothing was burned again. While the parameter
// is not lowered the loop runs at most once, exactly like that check.
func trimExpiredFPR(staking *kapps.StakingData, maxEpochUnclaimed int64) int64 {
	amountToBurn := int64(0)
	for len(staking.FPR) > 0 && int64(len(staking.FPR)) >= maxEpochUnclaimed {
		amountToBurn += staking.FPR[0].TotalAmount - staking.FPR[0].TotalClaimed

		staking.FPR = staking.FPR[1:]
	}

	return amountToBurn
}

// processProposalsEndOfEpoch settles the proposals active in the header's epoch
// and returns the ids that must be pushed to the indexer. The notification
// itself is deliberately left to the caller: it is an external side effect that
// no state rollback can undo, so it may only fire once the block is verified.
func (mp *metaProcessor) processProposalsEndOfEpoch(headerHandler data.HeaderHandler) ([]string, error) {
	log.Debug("Started Proposals Processing")

	proposalKApp, controller, merged, err := mp.getProposalController()
	if err != nil {
		return nil, err
	}

	// check if there are active proposals for the current epoch
	if controller.ActiveProposals[headerHandler.GetEpoch()] == nil {
		if merged && mp.forkController.FixAuditChangesV7() {
			return nil, mp.accountsDB[state.KAppAccountsState].SaveAccount(proposalKApp)
		}

		return nil, nil
	}

	// retrieve staking data
	_, _, kfi, err := mp.getNativeStakingKApps()
	if err != nil {
		return nil, err
	}

	proposalsToUpdate, err := mp.processAllProposals(proposalKApp, controller, kfi, headerHandler)
	if err != nil {
		return nil, err
	}

	delete(controller.ActiveProposals, headerHandler.GetEpoch())

	err = mp.finalizeProposalUpdates(proposalKApp, controller)
	if err != nil {
		return nil, err
	}

	return proposalsToUpdate, nil
}

func (mp *metaProcessor) processAllProposals(proposalKApp state.KAppAccountHandler, controller *kapps.ProposalController, kfi *kapps.StakingData, headerHandler data.HeaderHandler) ([]string, error) {
	proposalIDs := controller.ActiveProposals[headerHandler.GetEpoch()].ProposalIDs

	var proposalsToUpdate []string
	for _, proposalID := range proposalIDs {
		proposal, err := mp.processSingleProposal(proposalKApp, controller, kfi, proposalID)
		if err != nil {
			return nil, err
		}

		proposalsToUpdate = append(proposalsToUpdate, strconv.FormatUint(proposalID, 10))

		if err := mp.setProposalKApp(proposalKApp, proposalID, proposal); err != nil {
			return nil, err
		}
	}

	return proposalsToUpdate, nil
}

func (mp *metaProcessor) processSingleProposal(proposalKApp state.KAppAccountHandler, controller *kapps.ProposalController, kfi *kapps.StakingData, proposalID uint64) (*kapps.ProposalData, error) {
	proposal, err := mp.getProposalKApp(proposalKApp, proposalID)
	if err != nil {
		return nil, err
	}

	proposal.ProposalStatus = mp.determineProposalStatus(proposal, kfi)
	proposal.TotalStaked = kfi.TotalStaked

	if proposal.ProposalStatus != kapps.ProposalData_ApprovedProposal {
		return proposal, nil
	}

	// Voters approved the parameters as one set, so it lands whole or not at all. Failing
	// here would fail the epoch start block identically on every node and every retry, so
	// from FixAuditChangesV6 a proposal holding an invalid parameter is denied instead.
	if mp.forkController.FixAuditChangesV6() {
		if err := mp.validateProposalParameters(proposal, controller); err != nil {
			log.Warn("denying approved proposal with an invalid parameter",
				"proposal", proposalID, "error", err)
			proposal.ProposalStatus = kapps.ProposalData_DeniedProposal

			return proposal, nil
		}
	}

	if err := mp.updateApprovedProposalParameters(proposal, controller); err != nil {
		return nil, err
	}

	return proposal, nil
}

func (mp *metaProcessor) determineProposalStatus(proposal *kapps.ProposalData, kfi *kapps.StakingData) kapps.ProposalData_EnumProposalStatus {
	if proposal.Votes[int32(kapps.ProposalData_VoteDetail_Yes)] > kfi.TotalStaked/2 {
		return kapps.ProposalData_ApprovedProposal
	}
	return kapps.ProposalData_DeniedProposal
}

// validateProposalParameters checks every parameter of proposal without applying any. Each
// check is against constant bounds, never against another parameter or chain state, so the
// result does not depend on map order and the apply pass that follows cannot fail.
func (mp *metaProcessor) validateProposalParameters(proposal *kapps.ProposalData, controller *kapps.ProposalController) error {
	for parameter, value := range proposal.Parameters {
		_, err := controller.ParseParamAndValidate(kapps.EnumParameter(parameter), value, mp.forkController)
		if err != nil {
			return fmt.Errorf("%s: %w", kapps.EnumParameter(parameter), err)
		}
	}

	return nil
}

func (mp *metaProcessor) updateApprovedProposalParameters(proposal *kapps.ProposalData, controller *kapps.ProposalController) error {
	for parameter, value := range proposal.Parameters {
		if err := mp.validateAndApplyParameter(parameter, value, controller); err != nil {
			return err
		}
	}
	return nil
}

func (mp *metaProcessor) validateAndApplyParameter(parameter int32, value []byte, controller *kapps.ProposalController) error {
	_, err := controller.ParseParamAndValidate(kapps.EnumParameter(parameter), value, mp.forkController)
	if err != nil {
		return err
	}

	controller.ActiveParameters[parameter].Value = make([]byte, len(value))
	copy(controller.ActiveParameters[parameter].Value, value)

	return nil
}

func (mp *metaProcessor) finalizeProposalUpdates(proposalKApp state.KAppAccountHandler, controller *kapps.ProposalController) error {
	if err := mp.setProposalController(proposalKApp, controller); err != nil {
		return err
	}

	if err := mp.accountsDB[state.KAppAccountsState].SaveAccount(proposalKApp); err != nil {
		return err
	}

	// After All processing, updates block activeParams instance.
	//
	// This lands mid-processing on purpose: epochStartNativeStakingKapps reads
	// MaxEpochsUnclaimed back out of it later in the same epoch start run. It is
	// also the one epoch start mutation that no accounts DB snapshot covers, so
	// every revert reloads the set from the reverted KApp trie, fork flags restored
	// first (see reloadProposalParameters).
	mp.proposalController.Get().UpdateParameters(controller.ActiveParameters)

	return nil
}
