package sync

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"time"

	logger "github.com/klever-io/klever-go-logger"
	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/closing"
	"github.com/klever-io/klever-go/core/consensus"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/crypto/hashing"
	"github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/data/endProcess"
	"github.com/klever-io/klever-go/data/retriever"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/statusHandler"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/tools"
	"github.com/klever-io/klever-go/tools/check"
	"github.com/klever-io/klever-go/tools/marshal"
	"github.com/klever-io/klever-go/tools/typeConverters"
)

var log = logger.GetOrCreate("process/sync")

var _ closing.Closer = (*baseBootstrap)(nil)

// sleepTime defines the time in milliseconds between each iteration made in syncBlocks method
const sleepTime = 5 * time.Millisecond

// noTimeLeft tells the block processor not to start or wait any more
const noTimeLeft = time.Duration(-1)

// HdrInfo hold the data related to a header
type HdrInfo struct {
	Nonce uint64
	Hash  []byte
}

type notarizedInfo struct {
	lastNotarized           map[uint32]*HdrInfo
	finalNotarized          map[uint32]*HdrInfo
	blockWithLastNotarized  map[uint32]uint64
	blockWithFinalNotarized map[uint32]uint64
	startNonce              uint64
}

type baseBootstrap struct {
	headers retriever.HeadersPool
	txPool  retriever.ShardedDataCacherNotifier

	chainHandler   data.ChainHandler
	blockProcessor process.BlockProcessor
	store          retriever.StorageService

	slotManager       consensus.SlotManager
	hasher            hashing.Hasher
	marshalizer       marshal.Marshalizer
	forkDetector      process.ForkDetector
	requestHandler    process.RequestHandler
	accounts          state.AccountsAdapter
	blockBootstrapper blockBootstrapper
	blackListHandler  process.TimeCacher

	mutHeader     sync.RWMutex
	headerNonce   *uint64
	headerhash    []byte
	chRcvHdrNonce chan bool
	chRcvHdrHash  chan bool

	requestedHashes process.RequiredDataPool

	statusHandler core.AppStatusHandler

	waitTime time.Duration

	mutNodeState          sync.RWMutex
	isNodeSynchronized    bool
	isNodeStateCalculated bool
	hasLastBlock          bool
	slotIndex             int64

	forkInfo *process.ForkInfo

	mutRcvHdrNonce           sync.RWMutex
	mutRcvHdrHash            sync.RWMutex
	syncStateListeners       []func(bool)
	mutSyncStateListeners    sync.RWMutex
	uint64Converter          typeConverters.Uint64ByteSliceConverter
	mapNonceSyncedWithErrors map[uint64]uint32
	mutNonceSyncedWithErrors sync.RWMutex

	// only accessed from the syncBlocks goroutine, like lastRollbackHash
	isSyncPostponedForSlot bool
	postponedSyncSlotIndex int64
	postponedSyncNonce     uint64

	requestBlockTXs func(headerHandler data.HeaderHandler)

	networkWatcher    process.NetworkConnectionWatcher
	getHeaderFromPool func([]byte) (data.HeaderHandler, error)

	headerStore          storage.Storer
	headerNonceHashStore storage.Storer
	syncStarter          syncStarter
	bootStorer           process.BootStorer
	storageBootstrapper  process.BootstrapperFromStorage

	lastRollbackHash               []byte
	avoidingSameRollbackRetryCount int

	lastRefusedRollBackHash     []byte
	lastRefusedRollBackWarnSlot int64

	indexer           process.Indexer
	isInImportMode    bool
	mutRequestHeaders sync.Mutex
	// lastStuckRequestSlotPlusOne is the slot index plus one of the last synced
	// stall burst, or 0 when none has been claimed. Only the synced path claims
	// a slot; the not-synced catch-up path does not.
	lastStuckRequestSlotPlusOne atomic.Int64
	// syncedStallWarned is set for one stretch of synced stalls and cleared
	// when that stretch ends, so the warning is a single line per episode.
	syncedStallWarned atomic.Bool
	// spawnRequest starts a header burst; nil runs it in a new goroutine.
	spawnRequest func(func())
	cancelFunc   func()
	// stopping is closed once the sync loop was told to stop, and nil before it starts
	stopping <-chan struct{}
	// syncStopped is closed once the sync loop has ended
	syncStopped chan struct{}
	hasStarted  bool

	// For Backtest Purpose
	chanStopNodeProcess chan endProcess.ArgEndProcess
	syncUntil           uint32
	epochToEndFinished  bool
}

// setRequestedHeaderNonce method sets the header nonce requested by the sync mechanism
func (boot *baseBootstrap) setRequestedHeaderNonce(nonce *uint64) {
	boot.mutHeader.Lock()
	boot.headerNonce = nonce
	boot.mutHeader.Unlock()
}

// setRequestedHeaderHash method sets the header hash requested by the sync mechanism
func (boot *baseBootstrap) setRequestedHeaderHash(hash []byte) {
	boot.mutHeader.Lock()
	boot.headerhash = hash
	boot.mutHeader.Unlock()
}

// requestedHeaderNonce method gets the header nonce requested by the sync mechanism
func (boot *baseBootstrap) requestedHeaderNonce() *uint64 {
	boot.mutHeader.RLock()
	defer boot.mutHeader.RUnlock()
	return boot.headerNonce
}

// requestedHeaderHash method gets the header hash requested by the sync mechanism
func (boot *baseBootstrap) requestedHeaderHash() []byte {
	boot.mutHeader.RLock()
	defer boot.mutHeader.RUnlock()
	return boot.headerhash
}

func (boot *baseBootstrap) processReceivedHeader(headerHandler data.HeaderHandler, headerHash []byte) {
	log.Trace("sync received header from network",
		"slot", headerHandler.GetSlot(),
		"nonce", headerHandler.GetNonce(),
		"hash", headerHash,
	)

	if headerHandler.GetSlot() > tools.SafeI64ToU64(boot.slotManager.Index()) {
		log.Trace("Skipping sync received header due to slot mismatch",
			"slot", headerHandler.GetSlot(),
			"slotManager.Index", boot.slotManager.Index(),
		)
		return
	}

	err := boot.forkDetector.AddHeader(headerHandler, headerHash, process.BHReceived, nil, nil)
	if err != nil {
		log.Debug("forkDetector.AddHeader", "error", err.Error())
	}

	// request block TXS on sync
	go boot.requestBlockTXs(headerHandler)

	boot.confirmHeaderReceivedByNonce(headerHandler, headerHash)
	boot.confirmHeaderReceivedByHash(headerHandler, headerHash)
}

func (boot *baseBootstrap) confirmHeaderReceivedByNonce(headerHandler data.HeaderHandler, hdrHash []byte) {
	boot.mutRcvHdrNonce.Lock()
	n := boot.requestedHeaderNonce()
	if n != nil && *n == headerHandler.GetNonce() {
		log.Debug("received requested header from network",
			"slot", headerHandler.GetSlot(),
			"nonce", headerHandler.GetNonce(),
			"hash", hdrHash,
		)
		boot.setRequestedHeaderNonce(nil)
		boot.mutRcvHdrNonce.Unlock()
		boot.chRcvHdrNonce <- true

		return
	}

	boot.mutRcvHdrNonce.Unlock()
}

func (boot *baseBootstrap) confirmHeaderReceivedByHash(headerHandler data.HeaderHandler, hdrHash []byte) {
	boot.mutRcvHdrHash.Lock()
	hash := boot.requestedHeaderHash()
	if hash != nil && bytes.Equal(hash, hdrHash) {
		log.Debug("received requested header from network",
			"slot", headerHandler.GetSlot(),
			"nonce", headerHandler.GetNonce(),
			"hash", hash,
		)
		boot.setRequestedHeaderHash(nil)
		boot.mutRcvHdrHash.Unlock()
		boot.chRcvHdrHash <- true

		return
	}
	boot.mutRcvHdrHash.Unlock()
}

// AddSyncStateListener adds a syncStateListener that get notified each time the sync status of the node changes
func (boot *baseBootstrap) AddSyncStateListener(syncStateListener func(isSyncing bool)) {
	boot.mutSyncStateListeners.Lock()
	boot.syncStateListeners = append(boot.syncStateListeners, syncStateListener)
	boot.mutSyncStateListeners.Unlock()
}

// SetStatusHandler will set the instance of the AppStatusHandler
func (boot *baseBootstrap) SetStatusHandler(handler core.AppStatusHandler) error {
	if handler == nil || handler.IsInterfaceNil() {
		return common.ErrNilAppStatusHandler
	}
	boot.statusHandler = handler

	return nil
}

func (boot *baseBootstrap) notifySyncStateListeners(isNodeSynchronized bool) {
	boot.mutSyncStateListeners.RLock()
	for i := 0; i < len(boot.syncStateListeners); i++ {
		go boot.syncStateListeners[i](isNodeSynchronized)
	}
	boot.mutSyncStateListeners.RUnlock()
}

// getNonceForNextBlock will get the nonce for the next block
func (boot *baseBootstrap) getNonceForNextBlock() uint64 {
	nonce := boot.chainHandler.GetGenesisHeader().GetNonce() + 1 // first block nonce after genesis block
	currentBlockHeader := boot.chainHandler.GetCurrentBlockHeader()
	if !check.IfNil(currentBlockHeader) {
		nonce = currentBlockHeader.GetNonce() + 1
	}
	return nonce
}

// getNonceForCurrentBlock will get the nonce for the current block
func (boot *baseBootstrap) getNonceForCurrentBlock() uint64 {
	nonce := boot.chainHandler.GetGenesisHeader().GetNonce() // genesis block nonce
	currentBlockHeader := boot.chainHandler.GetCurrentBlockHeader()
	if !check.IfNil(currentBlockHeader) {
		nonce = currentBlockHeader.GetNonce()
	}
	return nonce
}

// waitForHeaderNonce method wait for header with the requested nonce to be received
func (boot *baseBootstrap) waitForHeaderNonce() error {
	select {
	case <-boot.chRcvHdrNonce:
		return nil
	case <-boot.stopping:
		return ErrSyncStopping
	case <-time.After(boot.waitTime):
		return process.ErrTimeIsOut
	}
}

// waitForHeaderHash method wait for header with the requested hash to be received
func (boot *baseBootstrap) waitForHeaderHash() error {
	select {
	case <-boot.chRcvHdrHash:
		return nil
	case <-boot.stopping:
		return ErrSyncStopping
	case <-time.After(boot.waitTime):
		return process.ErrTimeIsOut
	}
}

func (boot *baseBootstrap) computeNodeState() {
	boot.mutNodeState.Lock()
	defer boot.mutNodeState.Unlock()

	isNodeStateCalculatedInCurrentSlot := boot.slotIndex == boot.slotManager.Index() && boot.isNodeStateCalculated
	if isNodeStateCalculatedInCurrentSlot {
		return
	}

	boot.forkInfo = boot.forkDetector.CheckFork()

	genesisNonce := boot.chainHandler.GetGenesisHeader().GetNonce()
	currentHeader := boot.chainHandler.GetCurrentBlockHeader()
	lastNonce := genesisNonce
	lastSlot := boot.chainHandler.GetGenesisHeader().GetSlot()
	if check.IfNil(currentHeader) {
		boot.hasLastBlock = boot.forkDetector.ProbableHighestNonce() == genesisNonce
		log.Debug("computeNodeState",
			"probableHighestNonce", boot.forkDetector.ProbableHighestNonce(),
			"currentBlockNonce", nil,
			"boot.hasLastBlock", boot.hasLastBlock)
	} else {
		lastNonce = currentHeader.GetNonce()
		lastSlot = currentHeader.GetSlot()
		boot.hasLastBlock = boot.forkDetector.ProbableHighestNonce() <= lastNonce
		log.Debug("computeNodeState",
			"probableHighestNonce", boot.forkDetector.ProbableHighestNonce(),
			"currentBlockNonce", lastNonce,
			"boot.hasLastBlock", boot.hasLastBlock)
	}

	if !boot.hasStarted && lastSlot >= tools.SafeI64ToU64(boot.slotManager.Index()) {
		boot.hasStarted = true

		log.Info("node has started")
	}

	isNodeConnectedToTheNetwork := boot.networkWatcher.IsConnectedToTheNetwork()
	isNodeSynchronized := !boot.forkInfo.IsDetected && boot.hasLastBlock && isNodeConnectedToTheNetwork && boot.hasStarted
	if isNodeSynchronized != boot.isNodeSynchronized {
		log.Debug("node has changed its synchronized state",
			"state", isNodeSynchronized, "hasLastBlock", boot.hasLastBlock, "forkInfo.IsDetected", boot.forkInfo.IsDetected,
			"isNodeConnectedToTheNetwork", isNodeConnectedToTheNetwork, "ProbableHighestNonce",
			boot.forkDetector.ProbableHighestNonce(), "GetNonce", lastNonce,
		)
	}

	boot.isNodeSynchronized = isNodeSynchronized
	boot.isNodeStateCalculated = true
	boot.slotIndex = boot.slotManager.Index()
	boot.notifySyncStateListeners(isNodeSynchronized)

	result := uint64(1)
	if isNodeSynchronized {
		result = uint64(0)
	}

	boot.statusHandler.SetUInt64Value(core.MetricIsSyncing, result)
	log.Debug("computeNodeState",
		"isNodeStateCalculated", boot.isNodeStateCalculated,
		"isNodeSynchronized", boot.isNodeSynchronized)

	// One slot snapshot and the tip read above for the lag and the claim, so a
	// pass that straddles a slot boundary cannot claim the next slot.
	lag := boot.slotLag(boot.slotIndex, lastSlot)
	tryRequest := boot.shouldTryToRequestHeaders(lag)
	// The not-synced catch-up path must keep retrying inside a slot. Claiming
	// here would make a lost burst wait a full slot, and a not-synced call that
	// claimed first would swallow the synced stall warning.
	stalledWhileSynced := tryRequest && boot.isNodeSynchronized
	// Forced-rollback passes return early with a false tryRequest while the
	// node is still stalled, so only a caught-up lag ends the episode.
	if lag <= process.MaxSlotsWithoutNewBlockReceived {
		boot.syncedStallWarned.Store(false)
	}
	if tryRequest && (!stalledWhileSynced || boot.claimSyncedStallSlot(boot.slotIndex)) {
		warn := stalledWhileSynced && boot.syncedStallWarned.CompareAndSwap(false, true)
		boot.spawn(func() { boot.requestHeadersIfSyncIsStuck(warn) })
	}
}

func (boot *baseBootstrap) spawn(run func()) {
	if boot.spawnRequest != nil {
		boot.spawnRequest(run)
		return
	}
	go run()
}

// shouldTryToRequestHeaders reports whether a header burst should be considered
// for lag, the slots since the last committed block. The predicate itself does
// not request anything.
func (boot *baseBootstrap) shouldTryToRequestHeaders(lag uint64) bool {
	if boot.slotManager.BeforeGenesis() {
		return false
	}
	if boot.isForcedRollBackOneBlock() {
		return false
	}
	if boot.isForcedRollBackToNonce() {
		return false
	}
	// Import mode replays history, so the lag is unbounded and there are no
	// peers. GetNodeState stays NsNotSynchronized there, which is why this runs
	// before the not-synced return: otherwise the burst still fires.
	if boot.isInImportMode {
		return false
	}

	if !boot.isNodeSynchronized {
		return true
	}

	// Fork-detector counters stay frozen while header intake is blocked, so a
	// node can report itself synced at a stale nonce (issue #90). Slot lag does
	// not use those counters. The old every-20-slots trigger fired once in that
	// slot, on the pass after the forced rollback.
	return lag > process.MaxSlotsWithoutNewBlockReceived
}

// claimSyncedStallSlot records slotIndex as already used for a synced stall
// burst. The stored value is the slot index plus one, so slot 0 does not
// collide with the unset zero value. A repeat claim in the same slot is false.
func (boot *baseBootstrap) claimSyncedStallSlot(slotIndex int64) bool {
	slotPlusOne := slotIndex + 1
	return boot.lastStuckRequestSlotPlusOne.Swap(slotPlusOne) != slotPlusOne
}

// committedTip returns the slot and nonce of the last committed block, falling
// back to genesis, read from one header so the two always agree.
func (boot *baseBootstrap) committedTip() (uint64, uint64) {
	header := boot.chainHandler.GetCurrentBlockHeader()
	if check.IfNil(header) {
		header = boot.chainHandler.GetGenesisHeader()
	}

	return header.GetSlot(), header.GetNonce()
}

// slotsSinceLastCommittedBlock returns how many slots have passed since the slot
// of the last committed block. It deliberately avoids the fork detector, so that
// it remains meaningful when header intake is blocked and the fork detector's
// counters are frozen.
func (boot *baseBootstrap) slotsSinceLastCommittedBlock() uint64 {
	tipSlot, _ := boot.committedTip()
	return boot.slotLag(boot.slotManager.Index(), tipSlot)
}

// slotLag returns slotIndex minus tipSlot, or 0 when the tip is ahead.
func (boot *baseBootstrap) slotLag(slotIndex int64, tipSlot uint64) uint64 {
	lag, err := tools.SafeSubUint64(tools.SafeI64ToU64(slotIndex), tipSlot)
	if err != nil {
		// Debug: the once-per-episode warning for this clock-trails-tip state
		// is baseForkDetector.warnCheckpointAhead.
		log.Debug("last committed block is ahead of the local slot index",
			"local slot index", slotIndex,
			"last committed block slot", tipSlot)
		return 0
	}

	return lag
}

// requestHeadersIfSyncIsStuck requests the missing headers when the lag still
// exceeds MaxSlotsWithoutNewBlockReceived when it runs: the node may have caught
// up since computeNodeState decided. Lag, warning and request range all come
// from one committed tip. warnSyncedStall is decided once per episode by
// computeNodeState: the node is advertising NsSynchronized and MetricIsSyncing
// stays 0. The line is formatted here, outside mutNodeState.
func (boot *baseBootstrap) requestHeadersIfSyncIsStuck(warnSyncedStall bool) {
	tipSlot, tipNonce := boot.committedTip()
	lag := boot.slotLag(boot.slotManager.Index(), tipSlot)
	if lag <= process.MaxSlotsWithoutNewBlockReceived {
		if warnSyncedStall {
			// Hand the unused warning back: no later pass may see this lag
			// clear, and a held latch would silence the rest of the stall.
			boot.syncedStallWarned.CompareAndSwap(true, false)
		}
		return
	}

	if warnSyncedStall {
		log.Warn("node believes it is synchronized but has not committed a block for a while",
			"slots since last committed block", lag,
			"last committed nonce", tipNonce,
			"fork detector highest nonce", boot.forkDetector.ProbableHighestNonce())
	}

	fromNonce := tipNonce + 1
	numHeadersToRequest := tools.MinUint64(process.MaxHeadersToRequestInAdvance, lag-1)
	toNonce := fromNonce + numHeadersToRequest - 1

	if fromNonce > toNonce {
		return
	}

	log.Debug("requestHeadersIfSyncIsStuck",
		"from nonce", fromNonce,
		"to nonce", toNonce,
		"probable highest nonce", boot.forkDetector.ProbableHighestNonce())

	boot.requestHeaders(fromNonce, toNonce)
}

func (boot *baseBootstrap) removeHeaderFromPools(blck data.HeaderHandler) []byte {
	blckData, ok := blck.(*block.Block)
	if !ok {
		log.Debug("CalculateHash", "error", common.ErrWrongTypeAssertion.Error())
		return nil
	}

	hash, err := tools.CalculateHash(boot.marshalizer, boot.hasher, blckData.Header)
	if err != nil {
		log.Debug("CalculateHash", "error", err.Error())
		return nil
	}

	log.Debug("removeHeaderFromPools",
		"epoch", blck.GetEpoch(),
		"slot", blck.GetSlot(),
		"nonce", blck.GetNonce(),
		"hash", hash)

	boot.headers.RemoveHeaderByHash(hash)

	return hash
}

func (boot *baseBootstrap) removeHeadersHigherThanNonceFromPool(nonce uint64) {
	log.Debug("removeHeadersHigherThanNonceFromPool",
		"nonce", nonce)

	nonces := boot.headers.Nonces()
	for _, currentNonce := range nonces {
		if currentNonce <= nonce {
			continue
		}

		boot.headers.RemoveHeaderByNonce(currentNonce)
	}

	boot.requestHandler.ResetRequests()
}

func (boot *baseBootstrap) cleanCachesAndStorageOnRollback(header data.HeaderHandler) {
	hash := boot.removeHeaderFromPools(header)
	boot.forkDetector.RemoveHeader(header.GetNonce(), hash)
	nonceToByteSlice := boot.uint64Converter.ToByteSlice(header.GetNonce())
	_ = boot.headerNonceHashStore.Remove(nonceToByteSlice)
}

// checkBootstrapNilParameters will check the imput parameters for nil values
func checkBootstrapNilParameters(arguments ArgBaseBootstrapper) error {
	if check.IfNil(arguments.ChainHandler) {
		return common.ErrNilBlockChain
	}
	if check.IfNil(arguments.SlotManager) {
		return process.ErrNilSlotManager
	}
	if check.IfNil(arguments.BlockProcessor) {
		return common.ErrNilBlockProcessor
	}
	if check.IfNil(arguments.Hasher) {
		return common.ErrNilHasher
	}
	if check.IfNil(arguments.Marshalizer) {
		return process.ErrNilMarshalizer
	}
	if check.IfNil(arguments.ForkDetector) {
		return common.ErrNilForkDetector
	}
	if check.IfNil(arguments.RequestHandler) {
		return common.ErrNilRequestHandler
	}
	if check.IfNil(arguments.Accounts) {
		return common.ErrNilAccountsAdapter
	}
	if check.IfNil(arguments.Store) {
		return common.ErrNilStore
	}
	if check.IfNil(arguments.BlackListHandler) {
		return process.ErrNilBlackListCacher
	}
	if check.IfNil(arguments.NetworkWatcher) {
		return process.ErrNilNetworkWatcher
	}

	return nil
}

func (boot *baseBootstrap) requestHeadersFromNonceIfMissing(fromNonce uint64) {
	toNonce := tools.MinUint64(fromNonce+process.MaxHeadersToRequestInAdvance-1, boot.forkDetector.ProbableHighestNonce())

	if fromNonce > toNonce {
		return
	}

	log.Debug("requestHeadersFromNonceIfMissing",
		"from nonce", fromNonce,
		"to nonce", toNonce,
		"probable highest nonce", boot.forkDetector.ProbableHighestNonce())

	boot.requestHeaders(fromNonce, toNonce)
}

// ReachedSyncUntil returns true when the header belongs to the --sync-until epoch or a later one.
// Such a header must not be processed or committed.
func (boot *baseBootstrap) ReachedSyncUntil(header data.HeaderHandler) bool {
	return boot.syncUntil != 0 && !check.IfNil(header) && header.GetEpoch() >= boot.syncUntil
}

// syncBlocks method calls repeatedly synchronization method SyncBlock
func (boot *baseBootstrap) syncBlocks(ctx context.Context) {
	pause := sleepTime
	for waitBeforeSync(ctx, pause) {
		pause = boot.syncOnce()
	}

	log.Debug("bootstrap's go routine is stopping...")
	if boot.syncStopped != nil {
		close(boot.syncStopped)
	}
	if boot.epochToEndFinished {
		boot.chanStopNodeProcess <- endProcess.ArgEndProcess{
			Reason:      "EndSyncUntil",
			Description: fmt.Sprintf("Node reached the passed epoch %d", boot.syncUntil),
		}
	}
}

// waitBeforeSync waits for the pause and returns false once ctx is done. With no pause it still
// checks ctx, so a stop is noticed before the next block is started.
func waitBeforeSync(ctx context.Context, pause time.Duration) bool {
	if pause <= 0 {
		return ctx.Err() == nil
	}

	select {
	case <-ctx.Done():
		return false
	case <-time.After(pause):
		return true
	}
}

// syncOnce runs one iteration of syncBlocks and returns the pause to make before the next one.
// The pause keeps the loop from spinning when there is nothing to sync, and spaces the retries.
// An import that has just committed a block has the next one in its local storage, so it goes
// on at once: over a whole chain these pauses add up to days.
func (boot *baseBootstrap) syncOnce() time.Duration {
	if boot.epochToEndFinished {
		log.Warn("finish sync", "epoch", boot.syncUntil)
		if err := boot.Close(); err != nil {
			log.Debug("Close", "error", err.Error())
		}
	}

	// check connection
	if !boot.networkWatcher.IsConnectedToTheNetwork() {
		return sleepTime
	}

	if boot.slotManager.BeforeGenesis() {
		// don't need to sync now
		return sleepTime
	}

	nonceBefore := boot.importedNonce()
	err := boot.syncStarter.SyncBlock()
	if err != nil {
		log.Debug("SyncBlock", "error", err.Error())
		return sleepTime
	}
	if boot.importedNonce() > nonceBefore {
		return 0
	}

	return sleepTime
}

// importedNonce returns the nonce of the last committed block during an import, and always 0
// outside import mode.
func (boot *baseBootstrap) importedNonce() uint64 {
	if !boot.isInImportMode {
		return 0
	}

	_, nonce := boot.committedTip()
	return nonce
}

// doJobOnSyncBlockFail handles a failed sync attempt; slotIndex is the chronology slot the
// failed ProcessBlock or CommitBlock ran against.
func (boot *baseBootstrap) doJobOnSyncBlockFail(headerHandler data.HeaderHandler, err error, slotIndex int64) {
	if boot.isNotCountedAsFailure(headerHandler, err) {
		return
	}

	if boot.postponeIfNotCausedByBlock(headerHandler, err, slotIndex) {
		return
	}

	if isBlockBodyRejected(err) && !check.IfNil(headerHandler) {
		log.Debug("block body was rejected, dropping it from the pool",
			"nonce", headerHandler.GetNonce(),
			"error", err.Error())
		hash := boot.removeHeaderFromPools(headerHandler)
		boot.requestHandler.RemoveHeaderRequests(headerHandler.GetNonce(), hash)
		return
	}

	processBlockStarted := !check.IfNil(headerHandler)
	isProcessWithError := processBlockStarted && !errors.Is(err, process.ErrTimeIsOut)

	numSyncedWithErrors := boot.incrementSyncedWithErrorsForNonce(boot.getNonceForNextBlock())
	allowedSyncWithErrorsLimitReached := numSyncedWithErrors >= process.MaxSyncWithErrorsAllowed
	isInProperSlot := process.IsInProperSlot(boot.slotManager.Index())
	isSyncWithErrorsLimitReachedInProperSlot := allowedSyncWithErrorsLimitReached && isInProperSlot

	shouldRollBack := isProcessWithError || isSyncWithErrorsLimitReachedInProperSlot
	if shouldRollBack {
		if !check.IfNil(headerHandler) {
			hash := boot.removeHeaderFromPools(headerHandler)
			boot.forkDetector.RemoveHeader(headerHandler.GetNonce(), hash)
		}

		errNotCritical := boot.rollBack(false)
		if errNotCritical != nil {
			log.Log(rollBackErrorLogLevel(errNotCritical), "rollBack", "error", errNotCritical.Error())
		}

		if isSyncWithErrorsLimitReachedInProperSlot {
			boot.forkDetector.ResetProbableHighestNonce()
			boot.removeHeadersHigherThanNonceFromPool(boot.getNonceForCurrentBlock())
		}
	}
}

func (boot *baseBootstrap) postponeIfNotCausedByBlock(headerHandler data.HeaderHandler, err error, slotIndex int64) bool {
	if check.IfNil(headerHandler) {
		return false
	}

	// The header is only early against the local chronology, so rolling back here would
	// revert an honest block whenever the chronology steps back a slot (KLR-39), and it
	// is not counted as a sync failure either. It stays queued however far ahead it is:
	// dropping it would only get it requested again, and a header dated after the current
	// slot is never confirmed as received, so that wait would time out and be counted
	// towards the rollback this avoids. Kept in the pool it costs one cheap failed check
	// per slot, and any header for the same nonce that arrives later is picked over it.
	if errors.Is(err, process.ErrSlotAheadOfChronology) {
		boot.postponeSync(slotIndex, headerHandler.GetNonce())
		return true
	}

	if isStorageRefusingWrites(err) {
		log.Warn("sync block postponed, the storage does not accept writes",
			"nonce", headerHandler.GetNonce(),
			"error", err.Error())
		boot.postponeSync(slotIndex, headerHandler.GetNonce())
		boot.endImportAsFailed(err)
		return true
	}

	return false
}

func (boot *baseBootstrap) endImportAsFailed(err error) {
	if !boot.isInImportMode {
		return
	}

	select {
	case boot.chanStopNodeProcess <- endProcess.ArgEndProcess{
		Reason:      core.ImportFailed,
		Description: "import stopped: " + err.Error(),
	}:
	default:
		log.Debug("endImportAsFailed: the node was already told to stop")
	}
}

// isNotCountedAsFailure returns true if a failed attempt says nothing against the committed blocks
func (boot *baseBootstrap) isNotCountedAsFailure(headerHandler data.HeaderHandler, err error) bool {
	return boot.isStopping() || boot.isImportWaitingForData(headerHandler, err)
}

// isStopping returns true once the sync loop was told to stop. An attempt that fails from then on
// may have failed because of it, and a block rolled back now would not be committed again.
func (boot *baseBootstrap) isStopping() bool {
	select {
	case <-boot.stopping:
		return true
	default:
		return false
	}
}

// isImportWaitingForData returns true if an import could not get the next header or its transactions.
// The source it replays has one chain, so the committed blocks are not the reason and rolling them
// back would not help. It happens at the end of every import, where it would remove the last block.
func (boot *baseBootstrap) isImportWaitingForData(headerHandler data.HeaderHandler, err error) bool {
	return boot.isInImportMode && (check.IfNil(headerHandler) || errors.Is(err, process.ErrTimeIsOut))
}

func rollBackErrorLogLevel(err error) logger.LogLevel {
	isExpectedRefusal := errors.Is(err, ErrRollBackBehindFinalHeader) || errors.Is(err, process.ErrNilBlockHeader)
	isLoggedByRollBack := errors.Is(err, process.ErrStateNotAvailable)
	if isExpectedRefusal || isLoggedByRollBack {
		return logger.LogDebug
	}

	return logger.LogWarning
}

func isStorageRefusingWrites(err error) bool {
	return errors.Is(err, storage.ErrWriteRefused) || errors.Is(err, storage.ErrSerialDBIsClosed)
}

func isBlockBodyRejected(err error) bool {
	return errors.Is(err, process.ErrBlockBodyNotMatchingHeader) ||
		errors.Is(err, process.ErrTransactionResultMismatch) ||
		errors.Is(err, process.ErrBlockExecutionNotMatchingHeader)
}

// postponeSync records the chronology position a header was postponed at, so the
// sync loop - which spins every few milliseconds - does not rebuild the same
// doomed attempt, and its header requests, until something moves. The position is
// the one the attempt ran at, not the current one, so a slot that ticked over in
// the meantime is still tried.
func (boot *baseBootstrap) postponeSync(slotIndex int64, nonce uint64) {
	log.Debug("sync block postponed until the slot or the chain changes",
		"nonce", nonce,
		"current slot", slotIndex)

	boot.isSyncPostponedForSlot = true
	boot.postponedSyncSlotIndex = slotIndex
	boot.postponedSyncNonce = nonce
}

// isSyncPostponed returns true while neither the chronology nor the chain has moved
// since the last postponed header, which is exactly when a retry would fail again.
func (boot *baseBootstrap) isSyncPostponed() bool {
	return boot.isSyncPostponedForSlot &&
		boot.postponedSyncSlotIndex == boot.slotManager.Index() &&
		boot.postponedSyncNonce == boot.getNonceForNextBlock()
}

func (boot *baseBootstrap) incrementSyncedWithErrorsForNonce(nonce uint64) uint32 {
	boot.mutNonceSyncedWithErrors.Lock()
	boot.mapNonceSyncedWithErrors[nonce]++
	numSyncedWithErrors := boot.mapNonceSyncedWithErrors[nonce]
	boot.mutNonceSyncedWithErrors.Unlock()

	return numSyncedWithErrors
}

// handleDetectedFork resolves a detected fork; it returns false when the sync attempt ends here.
func (boot *baseBootstrap) handleDetectedFork() (bool, error) {
	if !boot.forkInfo.IsDetected {
		return true, nil
	}
	// The fork detector forces this when no block was committed for some slots. An import commits
	// blocks from long ago, so that is so whenever it waits for data, as at the end of its source.
	if boot.isInImportMode && boot.isForcedRollBackOneBlock() {
		return true, nil
	}

	boot.statusHandler.Increment(core.MetricNumTimesInForkChoice)

	if boot.isForcedRollBackOneBlock() {
		boot.forceRollBackOneBlock()
		return false, nil
	}

	if boot.isForcedRollBackToNonce() {
		log.Debug("roll back to nonce has been forced", "nonce", boot.forkInfo.Nonce)
		boot.rollBackToNonceForced()
		return false, nil
	}

	log.Debug("fork detected",
		"nonce", boot.forkInfo.Nonce,
		"slot", boot.forkInfo.Slot,
		"hash", boot.forkInfo.Hash,
	)
	err := boot.rollBack(true)

	return err == nil, err
}

func (boot *baseBootstrap) forceRollBackOneBlock() {
	//Avoid multiple rollbacks if the next block is always the same to prevent stuck state
	currHeader := boot.chainHandler.GetCurrentBlockHeader()
	currHeaderHash := boot.chainHandler.GetCurrentBlockHeaderHash()

	currNonce := uint64(0)
	if currHeader != nil && !currHeader.IsInterfaceNil() {
		currNonce = currHeader.GetNonce()
	}
	log.Debug("fork detected", "currNonce", currNonce, "currHeader", currHeaderHash, "lastRollbackHash", boot.lastRollbackHash, "lastRollbackRetry", boot.avoidingSameRollbackRetryCount)

	if bytes.Equal(currHeaderHash, []byte(boot.lastRollbackHash)) {
		boot.avoidingSameRollbackRetryCount++
		if boot.avoidingSameRollbackRetryCount <= core.MaxRetriesAvoidingSameRollback {
			log.Debug("avoiding roll back with same block hash", "retry", boot.avoidingSameRollbackRetryCount, "of", core.MaxRetriesAvoidingSameRollback)
			boot.forkDetector.SoftResetFork(currNonce + 1)
			return
		}
	}

	boot.avoidingSameRollbackRetryCount = 0
	boot.lastRollbackHash = currHeaderHash

	log.Debug("roll back one block has been forced")
	boot.rollBackOneBlockForced()
}

// syncBlock method actually does the synchronization. It requests the next block header from the pool
// and if it is not found there it will be requested from the network. After the header is received,
// it requests the block body in the same way(pool and than, if it is not found in the pool, from network).
// If either header and body are received the ProcessBlock and CommitBlock method will be called successively.
// These methods will execute the block and its transactions. Finally if everything works, the block will be committed
// in the blockchain, and all this mechanism will be reiterated for the next block.
func (boot *baseBootstrap) syncBlock() error {
	boot.computeNodeState()
	nodeState := boot.GetNodeState()
	if nodeState != core.NsNotSynchronized {
		// Leaves isNodeStateCalculated set, so computeNodeState skips the rest
		// of the slot. The synced stall burst claims its slot before spawning,
		// so this return is not what limits that burst.
		return nil
	}

	defer func() {
		boot.mutNodeState.Lock()
		boot.isNodeStateCalculated = false
		boot.mutNodeState.Unlock()
	}()

	proceed, errFork := boot.handleDetectedFork()
	if !proceed {
		return errFork
	}

	var header data.HeaderHandler
	var err error
	var attemptSlotIndex int64

	defer func() {
		if err != nil {
			boot.doJobOnSyncBlockFail(header, err, attemptSlotIndex)
		}
	}()

	if boot.isSyncPostponed() {
		return nil
	}

	header, err = boot.getNextHeaderRequestingIfMissing()
	if err != nil {
		return err
	}

	go boot.requestHeadersFromNonceIfMissing(header.GetNonce() + 1)

	if boot.ReachedSyncUntil(header) {
		// send signal to stop sync and close node
		log.Debug("current epoch is equal to epoch to end, close the node.", "current epoch", header.GetEpoch())
		boot.epochToEndFinished = true
		return nil
	}

	startTime := time.Now()
	waitTime := boot.slotManager.TimeDuration() * process.TimeDurationMultiplierForProcessBlockWhenSync
	haveTime := func() time.Duration {
		if boot.isStopping() {
			return noTimeLeft
		}
		return waitTime - time.Since(startTime)
	}

	startProcessBlockTime := time.Now()
	attemptSlotIndex = boot.slotManager.Index()
	err = boot.blockProcessor.ProcessBlock(header, haveTime)
	elapsedTime := time.Since(startProcessBlockTime)
	log.Debug("elapsed time to process block",
		"time [s]", elapsedTime,
	)
	if err != nil {
		return err
	}

	// A slot-ahead failure here only postpones the sync. The revert puts back the tries and
	// the epoch state ProcessBlock advanced (epoch notifier, epoch start trigger), but not the
	// validators info. That relies on ProcessBlock being idempotent for the same header when
	// it is retried; a different header failing for this nonce rolls back and realigns it.
	startCommitBlockTime := time.Now()
	attemptSlotIndex = boot.slotManager.Index()
	err = boot.blockProcessor.CommitBlock(header)
	elapsedTime = time.Since(startCommitBlockTime)
	if elapsedTime >= core.CommitMaxTime {
		log.Warn("syncBlock.CommitBlock", "elapsed time", elapsedTime)
	} else {
		log.Debug("syncBlock elapsed time to commit block",
			"time [s]", elapsedTime,
		)
	}
	if err != nil {
		return err
	}

	log.Debug("block has been synced successfully",
		"nonce", header.GetNonce(),
	)

	boot.cleanNoncesSyncedWithErrorsBehindFinal()

	return nil
}

func (boot *baseBootstrap) cleanNoncesSyncedWithErrorsBehindFinal() {
	boot.mutNonceSyncedWithErrors.Lock()
	defer boot.mutNonceSyncedWithErrors.Unlock()

	finalNonce := boot.forkDetector.GetHighestFinalBlockNonce()
	for nonce := range boot.mapNonceSyncedWithErrors {
		if nonce < finalNonce {
			delete(boot.mapNonceSyncedWithErrors, nonce)
		}
	}
}

// rollBack decides if rollBackOneBlock must be called
func (boot *baseBootstrap) rollBack(revertUsingForkNonce bool) error {
	if boot.headerStore == nil {
		return common.ErrNilHeadersStorage
	}
	if boot.headerNonceHashStore == nil {
		return common.ErrNilHeadersNonceHashStorage
	}

	log.Debug("starting roll back")
	for {
		currHeaderHash := boot.chainHandler.GetCurrentBlockHeaderHash()
		currHeader, err := boot.blockBootstrapper.getCurrHeader()
		if err != nil {
			return err
		}
		if !revertUsingForkNonce && currHeader.GetNonce() <= boot.forkDetector.GetHighestFinalBlockNonce() {
			return ErrRollBackBehindFinalHeader
		}

		shouldEndRollBack := revertUsingForkNonce && currHeader.GetNonce() < boot.forkInfo.Nonce
		if shouldEndRollBack {
			return ErrRollBackBehindForkNonce
		}

		prevHeaderHash := currHeader.GetParentHash()
		prevHeader, err := boot.blockBootstrapper.getPrevHeader(currHeader, boot.headerStore)
		if err != nil {
			return err
		}

		log.Debug("roll back to block",
			"nonce", currHeader.GetNonce()-1,
			"hash", currHeader.GetParentHash(),
		)
		log.Debug("highest final block nonce",
			"nonce", boot.forkDetector.GetHighestFinalBlockNonce(),
		)

		currBody, err := boot.rollBackOneBlock(
			currHeaderHash,
			currHeader,
			prevHeaderHash,
			prevHeader,
		)
		if err != nil {
			return err
		}

		_, _ = updateMetricsFromStorage(boot.store, boot.uint64Converter, boot.marshalizer, boot.statusHandler, prevHeader.GetNonce())

		boot.saveFinalNonceOnRollBack(prevHeaderHash, prevHeader)

		err = boot.bootStorer.SaveLastSlot(tools.SafeU64ToI64(prevHeader.GetSlot()))
		if err != nil {
			log.Debug("save last slot in storage",
				"error", err.Error(),
				"slot", prevHeader.GetSlot(),
			)
		}

		boot.indexer.RevertIndexedBlock(currBody)

		shouldAddHeaderToBlackList := revertUsingForkNonce && boot.blockBootstrapper.isForkTriggeredByMeta()
		if shouldAddHeaderToBlackList {
			process.AddHeaderToBlackList(boot.blackListHandler, currHeaderHash)
		}

		shouldContinueRollBack := revertUsingForkNonce && currHeader.GetNonce() > boot.forkInfo.Nonce
		if shouldContinueRollBack {
			continue
		}

		break
	}

	log.Debug("ending roll back")
	return nil
}

func (boot *baseBootstrap) saveFinalNonceOnRollBack(prevHeaderHash []byte, prevHeader data.HeaderHandler) {
	if prevHeader.GetNonce() <= boot.chainHandler.GetGenesisHeader().GetNonce() {
		return
	}

	finalNonce := tools.MinUint64(boot.forkDetector.GetHighestFinalBlockNonce(), prevHeader.GetNonce())
	err := boot.bootStorer.RaiseHighestFinalBlockNonce(tools.SafeU64ToI64(prevHeader.GetSlot()), finalNonce, prevHeaderHash)
	if err != nil {
		log.Warn("roll back: highest final block nonce not saved in boot storage",
			"slot", prevHeader.GetSlot(),
			"nonce", finalNonce,
			"error", err.Error(),
		)
	}
}

func (boot *baseBootstrap) rollBackOneBlock(
	currHeaderHash []byte,
	currHeader data.HeaderHandler,
	prevHeaderHash []byte,
	prevHeader data.HeaderHandler,
) (data.HeaderHandler, error) {

	errStateNotAvailable := boot.blockProcessor.CheckStateAvailable(prevHeader)
	if errStateNotAvailable != nil {
		boot.logRollBackRefused(prevHeaderHash, prevHeader, errStateNotAvailable)

		return nil, errStateNotAvailable
	}

	var err error

	defer func() {
		if err != nil {
			boot.restoreState(currHeaderHash, currHeader)
		}
	}()

	if currHeader.GetNonce() > 1 {
		err = boot.setCurrentBlockInfo(prevHeaderHash, prevHeader)
		if err != nil {
			return nil, err
		}
	} else {
		err = boot.setCurrentBlockInfo(nil, nil)
		if err != nil {
			return nil, err
		}
	}

	err = boot.blockProcessor.RevertStateToBlock(prevHeader)
	if err != nil {
		return nil, err
	}
	boot.blockProcessor.PruneStateOnRollback(currHeader, prevHeader)

	err = boot.blockProcessor.RestoreBlockIntoPools(currHeader)
	if err != nil {
		return nil, err
	}

	boot.cleanCachesAndStorageOnRollback(currHeader)

	return currHeader, nil
}

func (boot *baseBootstrap) logRollBackRefused(prevHeaderHash []byte, prevHeader data.HeaderHandler, err error) {
	slotIndex := boot.slotManager.Index()
	isSameTarget := boot.lastRefusedRollBackHash != nil && bytes.Equal(boot.lastRefusedRollBackHash, prevHeaderHash)
	isWarnDue := slotIndex < boot.lastRefusedRollBackWarnSlot ||
		slotIndex-boot.lastRefusedRollBackWarnSlot >= process.SlotModulusTrigger

	logLevel := logger.LogDebug
	if !isSameTarget || isWarnDue {
		logLevel = logger.LogWarning
		boot.lastRefusedRollBackHash = append([]byte{}, prevHeaderHash...)
		boot.lastRefusedRollBackWarnSlot = slotIndex
	}

	log.Log(logLevel, "roll back refused, state of the target block is not available",
		"nonce", prevHeader.GetNonce(),
		"error", err.Error(),
	)
}

func (boot *baseBootstrap) getNextHeaderRequestingIfMissing() (data.HeaderHandler, error) {
	nonce := boot.getNonceForNextBlock()

	boot.setRequestedHeaderHash(nil)
	boot.setRequestedHeaderNonce(nil)

	hash := boot.forkDetector.GetNotarizedHeaderHash(nonce)
	if boot.forkInfo.IsDetected {
		hash = boot.forkInfo.Hash
	}

	if hash != nil {
		return boot.blockBootstrapper.getHeaderWithHashRequestingIfMissing(hash)
	}

	return boot.blockBootstrapper.getHeaderWithNonceRequestingIfMissing(nonce)
}

func (boot *baseBootstrap) isForcedRollBackOneBlock() bool {
	return boot.forkInfo.IsDetected &&
		boot.forkInfo.Nonce == math.MaxUint64 &&
		boot.forkInfo.Hash == nil
}

func (boot *baseBootstrap) isForcedRollBackToNonce() bool {
	return boot.forkInfo.IsDetected &&
		boot.forkInfo.Slot == math.MaxUint64 &&
		boot.forkInfo.Hash == nil
}

func (boot *baseBootstrap) rollBackOneBlockForced() {
	err := boot.rollBack(false)
	if err != nil {
		log.Log(rollBackErrorLogLevel(err), "rollBackOneBlockForced", "error", err.Error())
	}

	boot.forkDetector.ResetFork()
	boot.removeHeadersHigherThanNonceFromPool(boot.getNonceForCurrentBlock())
}

func (boot *baseBootstrap) rollBackToNonceForced() {
	err := boot.rollBack(true)
	if err != nil {
		log.Log(rollBackErrorLogLevel(err), "rollBackToNonceForced", "error", err.Error())
	}

	boot.forkDetector.ResetProbableHighestNonce()
	boot.removeHeadersHigherThanNonceFromPool(boot.getNonceForCurrentBlock())
}

func (boot *baseBootstrap) restoreState(
	currHeaderHash []byte,
	currHeader data.HeaderHandler,
) {
	log.Debug("revert state to header",
		"nonce", currHeader.GetNonce(),
		"hash", currHeaderHash)

	err := boot.chainHandler.SetCurrentBlockHeaderAndHash(currHeader, currHeaderHash)
	if err != nil {
		// recovery path after a failed rollback — surface double-failures so ops can react
		log.Warn("restoreState: SetCurrentBlockHeaderAndHash", "error", err.Error())
	}

	err = boot.blockProcessor.RevertStateToBlock(currHeader)
	if err != nil {
		log.Warn("restoreState: RevertStateToBlock", "error", err.Error())
	}
}

func (boot *baseBootstrap) setCurrentBlockInfo(
	headerHash []byte,
	header data.HeaderHandler,
) error {
	return boot.chainHandler.SetCurrentBlockHeaderAndHash(header, headerHash)
}

func (boot *baseBootstrap) init() {
	boot.forkInfo = process.NewForkInfo()

	boot.chRcvHdrNonce = make(chan bool)
	boot.chRcvHdrHash = make(chan bool)

	boot.setRequestedHeaderNonce(nil)
	boot.setRequestedHeaderHash(nil)

	boot.headers.RegisterHandler(boot.processReceivedHeader)

	boot.statusHandler = statusHandler.NewNilStatusHandler()

	boot.syncStateListeners = make([]func(bool), 0)
	boot.requestedHashes = process.RequiredDataPool{}
	boot.mapNonceSyncedWithErrors = make(map[uint64]uint32)
}

func (boot *baseBootstrap) requestHeaders(fromNonce uint64, toNonce uint64) {
	boot.mutRequestHeaders.Lock()
	defer boot.mutRequestHeaders.Unlock()

	for currentNonce := fromNonce; currentNonce <= toNonce; currentNonce++ {
		haveHeader := boot.blockBootstrapper.haveHeaderInPoolWithNonce(currentNonce)
		if haveHeader {
			continue
		}

		boot.blockBootstrapper.requestHeaderByNonce(currentNonce)
	}
}

// GetNodeState method returns the sync state of the node. If it returns 'NsNotSynchronized', this means that the node
// is not synchronized yet and it has to continue the bootstrapping mechanism. If it returns 'NsSynchronized', this means
// that the node is already synced and it can participate to the consensus. This method could also returns 'NsNotCalculated'
// which means that the state of the node in the current slot is not calculated yet. Note that when the node is not
// connected to the network, GetNodeState could return 'NsNotSynchronized' but the SyncBlock is not automatically called.
func (boot *baseBootstrap) GetNodeState() core.NodeState {
	if boot.isInImportMode {
		return core.NsNotSynchronized
	}

	boot.mutNodeState.RLock()
	isNodeStateCalculatedInCurrentSlot := boot.slotIndex == boot.slotManager.Index() && boot.isNodeStateCalculated
	isNodeSynchronized := boot.isNodeSynchronized
	boot.mutNodeState.RUnlock()

	if !isNodeStateCalculatedInCurrentSlot {
		return core.NsNotCalculated
	}

	if isNodeSynchronized {
		return core.NsSynchronized
	}

	return core.NsNotSynchronized
}

// Close will close the endless running go routine
func (boot *baseBootstrap) Close() error {
	if boot.cancelFunc != nil {
		boot.cancelFunc()
	}

	return nil
}

// StopSyncing stops the sync loop and waits until it has finished the block it is working on, so
// that no block is written after it returned nil. It returns ErrSyncNotStopped if ctx ends first.
// The databases may only be closed after the loop ended: a block committed while they close is in the
// state but not in the block storage, and a node may be unable to start from such a database.
func (boot *baseBootstrap) StopSyncing(ctx context.Context) error {
	if boot.syncStopped == nil {
		return nil
	}

	err := boot.Close()
	if err != nil {
		return err
	}

	select {
	case <-boot.syncStopped:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%w: %w", ErrSyncNotStopped, ctx.Err())
	}
}

// IsInterfaceNil returns true if there is no value under the interface
func (boot *baseBootstrap) IsInterfaceNil() bool {
	return boot == nil
}
