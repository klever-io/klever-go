package coordinator

import (
	"sync"
	"time"

	logger "github.com/klever-io/klever-go-logger"
	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/crypto/hashing"
	"github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/tools/check"
	"github.com/klever-io/klever-go/tools/marshal"
	"github.com/klever-io/klever-go/vmcommon"
)

var _ process.TransactionCoordinator = (*transactionCoordinator)(nil)

var log = logger.GetOrCreate("process/coordinator")

type transactionCoordinator struct {
	accounts    state.AccountsAdapter
	kapps       state.AccountsAdapter
	hasher      hashing.Hasher
	marshalizer marshal.Marshalizer

	mutPreProcessor sync.RWMutex
	txPreProcessor  process.PreProcessor

	mutRequestedTxs sync.RWMutex
	requestedTxs    int

	feeHandler     process.TransactionFeeHandler
	economicsFee   process.EconomicsDataHandler
	forkController core.ForkController
	scProcessor    process.SmartContractProcessor

	transactionsLogProcessor process.TransactionLogProcessor
}

// NewTransactionCoordinator creates a transaction coordinator to run and coordinate preprocessors and processors
func NewTransactionCoordinator(
	hasher hashing.Hasher,
	marshalizer marshal.Marshalizer,
	accounts state.AccountsAdapter,
	kapps state.AccountsAdapter,
	requestHandler process.RequestHandler,
	txPreProcessor process.PreProcessor,
	feeHandler process.TransactionFeeHandler,
	economicsFee process.EconomicsDataHandler,
	transactionsLogProcessor process.TransactionLogProcessor,
	forkController core.ForkController,
	scProcessor process.SmartContractProcessor,
) (*transactionCoordinator, error) {
	if check.IfNil(accounts) {
		return nil, common.ErrNilAccountsAdapter
	}
	if check.IfNil(kapps) {
		return nil, common.ErrNilKAppAccountsAdapter
	}
	if check.IfNil(requestHandler) {
		return nil, common.ErrNilRequestHandler
	}
	if check.IfNil(hasher) {
		return nil, common.ErrNilHasher
	}
	if check.IfNil(marshalizer) {
		return nil, process.ErrNilMarshalizer
	}
	if check.IfNil(txPreProcessor) {
		return nil, process.ErrNilPreProcessorsContainer
	}
	if check.IfNil(feeHandler) {
		return nil, process.ErrNilTxFeeHandler
	}
	if check.IfNil(economicsFee) {
		return nil, process.ErrNilEconomicsFeeHandler
	}
	if check.IfNil(forkController) {
		return nil, common.ErrNilForkController
	}
	if check.IfNil(transactionsLogProcessor) {
		return nil, process.ErrNilTxLogsProcessor
	}
	if check.IfNil(scProcessor) {
		return nil, process.ErrNilSmartContractProcessor
	}

	tc := &transactionCoordinator{
		accounts:       accounts,
		kapps:          kapps,
		hasher:         hasher,
		marshalizer:    marshalizer,
		txPreProcessor: txPreProcessor,
		feeHandler:     feeHandler,
		economicsFee:   economicsFee,
		forkController: forkController,
		scProcessor:    scProcessor,

		transactionsLogProcessor: transactionsLogProcessor,
	}

	return tc, nil
}

// RequestBlockTransactions verifies missing transaction and requests them
func (tc *transactionCoordinator) RequestBlockTransactions(block *block.Block) {
	if check.IfNil(block) {
		return
	}

	requestedTxs := tc.txPreProcessor.RequestBlockTransactions(block)

	tc.mutRequestedTxs.Lock()
	tc.requestedTxs = requestedTxs
	tc.mutRequestedTxs.Unlock()
}

// IsDataPreparedForProcessing verifies if all the needed data is prepared
func (tc *transactionCoordinator) IsDataPreparedForProcessing(haveTime func() time.Duration) error {
	var errFound error
	errMutex := sync.Mutex{}

	wg := sync.WaitGroup{}
	tc.mutRequestedTxs.RLock()
	wg.Add(1)

	go func() {
		err := tc.txPreProcessor.IsDataPrepared(tc.requestedTxs, haveTime)
		if err != nil {
			log.Trace("IsDataPrepared", "error", err.Error())

			errMutex.Lock()
			errFound = err
			errMutex.Unlock()
		}
		wg.Done()
	}()

	tc.mutRequestedTxs.RUnlock()
	wg.Wait()

	return errFound
}

func (tc *transactionCoordinator) SaveTxsToStorage(block *block.Block) error {
	if check.IfNil(block) {
		return nil
	}

	err := tc.txPreProcessor.SaveTxsToStorage(block)
	if err != nil {
		log.Trace("SaveTxsToStorage", "error", err.Error())

		return err
	}

	return nil
}

// RestoreBlockDataFromStorage restores block data from storage to pool
func (tc *transactionCoordinator) RestoreBlockDataFromStorage(block *block.Block) (int, error) {
	if check.IfNil(block) {
		return 0, nil
	}

	restoredTxs, err := tc.txPreProcessor.RestoreBlockDataIntoPools(block)
	if err != nil {
		log.Trace("RestoreBlockDataIntoPools", "error", err.Error())

	}

	// the rolled-back block's logs go with it, whatever the tx restore returned. Not
	// critical: a stale log costs an API detail, never state.
	errNotCritical := tc.transactionsLogProcessor.RemoveStoredLogs(block.GetTxHashes(), block.GetEpoch())
	if errNotCritical != nil {
		log.Debug("RemoveStoredLogs", "error", errNotCritical.Error())
	}

	return restoredTxs, err
}

// RemoveBlockDataFromPool deletes block data from pools
func (tc *transactionCoordinator) RemoveBlockDataFromPool(body *block.Block) error {
	if check.IfNil(body) {
		return nil
	}

	return tc.txPreProcessor.RemoveTxsFromPools(body)
}

func (tc *transactionCoordinator) RemoveTxsFromPool(block *block.Block) error {
	if check.IfNil(block) {
		return nil
	}

	err := tc.txPreProcessor.RemoveTxsFromPools(block)
	if err != nil {
		log.Trace("RemoveTxsFromPools", "error", err.Error())
		return err
	}

	return nil
}

// ProcessBlockTransaction processes transactions and updates state tries
func (tc *transactionCoordinator) ProcessBlockTransactions(
	block *block.Block,
	timeRemaining func() time.Duration,
	isImportDB bool,
) (data.ProcessResults, error) {
	if check.IfNil(block) {
		return nil, process.ErrNilBlockHeader
	}

	// Set the execution mode before validating the block. Import-db replay uses Observer mode
	// (reproduce recorded results, no wall-clock SC timeout); live validation uses Validator mode
	// (tolerance band, KLC-1894).
	mode := vmcommon.ExecutionModeValidator
	if isImportDB {
		mode = vmcommon.ExecutionModeReplay
	}
	tc.setVMExecutionMode(mode)

	haveTime := func() bool {
		return timeRemaining() >= 0
	}

	AccsSnapshot := tc.accounts.JournalLen()
	KAppsSnapshot := tc.kapps.JournalLen()

	startTime := time.Now()
	processResult, err := tc.txPreProcessor.ProcessBlockTransactions(block, haveTime)
	elapsedTime := time.Since(startTime)
	log.Debug("elapsed time to processBlockTransactions", "time [s]", elapsedTime)
	if err != nil {
		log.Debug("ProcessBlockTransaction",
			"txs to be reverted", processResult.Length(),
			"error", err.Error(),
		)
		startTime = time.Now()

		errAccountState := tc.accounts.RevertToSnapshot(AccsSnapshot)
		if errAccountState != nil {
			// TODO: evaluate if reloading the trie from disk will might solve the problem
			log.Debug("AccRevertToSnapshot", "error", errAccountState.Error())
		}

		errKAppState := tc.kapps.RevertToSnapshot(KAppsSnapshot)
		if errKAppState != nil {
			// TODO: evaluate if reloading the trie from disk will might solve the problem
			log.Debug("KAppsRevertToSnapshot", "error", errKAppState.Error())
		}

		if processResult.Length() > 0 {
			tc.feeHandler.RevertFees(processResult.Hashes())
		}

		elapsedTime = time.Since(startTime)
		log.Debug("ProcessBlockTransaction Revert",
			"elapsedTime [s]", elapsedTime,
		)
		return nil, err
	}

	if block.GetTxFees() != tc.feeHandler.GetAccumulatedTxFees() {
		return nil, process.WrapBlockExecutionNotMatchingHeader(process.ErrInvalidTXFees)
	}

	if block.GetKAppFees() != tc.feeHandler.GetAccumulatedKAppFees() {
		return nil, process.WrapBlockExecutionNotMatchingHeader(process.ErrInvalidKAppsFees)
	}

	if tc.forkController.EnableSmartContracts() {
		if processResult.Length() != len(block.TxHashes) {
			return nil, process.ErrInvalidNumberOfBlockTxs
		}
	}

	return processResult, nil
}

func (tc *transactionCoordinator) CreateAndProcessBlockTransactions(
	blk *block.Block,
	haveTime func() bool,
) (data.ProcessResults, error) {
	if check.IfNil(blk) {
		return nil, process.ErrNilBlockHeader
	}

	// Set leader mode before creating block
	tc.setVMExecutionMode(vmcommon.ExecutionModeLeader)

	AccsSnapshot := tc.accounts.JournalLen()
	KAppsSnapshot := tc.kapps.JournalLen()

	startTime := time.Now()
	processResult, err := tc.txPreProcessor.CreateAndProcessBlockTransactions(blk, haveTime)
	elapsedTime := time.Since(startTime)
	log.Debug("elapsed time to processBlockTransactions", "time [s]", elapsedTime)
	if err != nil {
		log.Debug("ProcessBlockTransaction",
			"txs to be reverted", processResult.Length(),
			"error", err.Error(),
		)

		errAccountState := tc.accounts.RevertToSnapshot(AccsSnapshot)
		if errAccountState != nil {
			log.Debug("AccRevertToSnapshot", "error", errAccountState.Error())
		}

		errKAppState := tc.kapps.RevertToSnapshot(KAppsSnapshot)
		if errAccountState != nil {
			log.Debug("KAppRevertToSnapshot", "error", errKAppState.Error())
		}

		if processResult.Length() > 0 {
			tc.feeHandler.RevertFees(processResult.Hashes())
		}

		return nil, err
	}

	return processResult, nil
}

// CreateBlockStarted initializes necessary data for preprocessors at block create or block process
func (tc *transactionCoordinator) CreateBlockStarted() {
	tc.mutPreProcessor.RLock()
	tc.txPreProcessor.CreateBlockStarted()
	tc.mutPreProcessor.RUnlock()

	tc.transactionsLogProcessor.Clean()
}

func (tc *transactionCoordinator) GetAllCurrentUsedTxs() map[string]data.TransactionHandler {
	return tc.txPreProcessor.GetAllCurrentUsedTxs()
}

// GetAllCurrentLogs return the cached logs data from current round
func (tc *transactionCoordinator) GetAllCurrentLogs() []*data.LogData {
	return tc.transactionsLogProcessor.GetAllCurrentLogs()
}

// SaveLogsToStorage persists the logs cached for the current block, once it passed validation
func (tc *transactionCoordinator) SaveLogsToStorage() error {
	return tc.transactionsLogProcessor.SaveLogsToStorage()
}

// setVMExecutionMode sets the execution mode directly on the smart contract processor
func (tc *transactionCoordinator) setVMExecutionMode(mode vmcommon.ExecutionMode) {
	tc.scProcessor.SetVMExecutionMode(mode)
}

// IsInterfaceNil returns true if there is no value under the interface
func (tc *transactionCoordinator) IsInterfaceNil() bool {
	return tc == nil
}

// CreateMarshalizedData creates marshalized data for broadcasting
func (tc *transactionCoordinator) CreateMarshalizedData(blk *block.Block) ([][]byte, error) {
	if check.IfNil(blk) {
		return nil, common.ErrNilHeader
	}

	return tc.txPreProcessor.CreateMarshalizedData(blk.TxHashes)
}
