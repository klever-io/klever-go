package sync

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klever-io/klever-go/common/mock"
	consensusMock "github.com/klever-io/klever-go/core/consensus/mock"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/block"
	"github.com/stretchr/testify/require"
)

// newBootForPause returns a connected node at nonce 5 whose SyncBlock moves the tip to
// nonceAfter and returns syncErr. The returned counter holds the number of SyncBlock calls.
func newBootForPause(importMode bool, nonceAfter uint64, syncErr error) (*baseBootstrap, *int) {
	tip := uint64(5)
	calls := 0

	boot := &baseBootstrap{
		isInImportMode: importMode,
		networkWatcher: &mock.MessengerStub{
			IsConnectedToTheNetworkCalled: func() bool { return true },
		},
		slotManager: &consensusMock.SlotManagerMock{},
		chainHandler: &mock.BlockChainMock{
			GetCurrentBlockHeaderCalled: func() data.HeaderHandler {
				return &block.Block{Header: &block.BlockHeader{Nonce: tip}}
			},
		},
	}
	boot.syncStarter = syncStarterFunc(func() error {
		calls++
		tip = nonceAfter
		return syncErr
	})

	return boot, &calls
}

func TestSyncOnce_Pause(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		importMode bool
		nonceAfter uint64
		syncErr    error
		expected   time.Duration
	}{
		{"import that committed a block goes on at once", true, 6, nil, 0},
		{"import with nothing committed pauses", true, 5, nil, sleepTime},
		{"import that rolled back pauses", true, 4, nil, sleepTime},
		{"import whose sync failed pauses", true, 6, errors.New("sync failed"), sleepTime},
		{"live node that committed a block pauses", false, 6, nil, sleepTime},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			boot, calls := newBootForPause(tt.importMode, tt.nonceAfter, tt.syncErr)

			require.Equal(t, tt.expected, boot.syncOnce())
			require.Equal(t, 1, *calls)
		})
	}
}

func TestSyncOnce_NotReadyPausesWithoutSyncing(t *testing.T) {
	t.Parallel()

	t.Run("not connected", func(t *testing.T) {
		t.Parallel()

		boot, calls := newBootForPause(true, 6, nil)
		boot.networkWatcher = &mock.MessengerStub{
			IsConnectedToTheNetworkCalled: func() bool { return false },
		}

		require.Equal(t, sleepTime, boot.syncOnce())
		require.Zero(t, *calls)
	})

	t.Run("before genesis", func(t *testing.T) {
		t.Parallel()

		boot, calls := newBootForPause(true, 6, nil)
		boot.slotManager = &consensusMock.SlotManagerMock{
			BeforeGenesisCalled: func() bool { return true },
		}

		require.Equal(t, sleepTime, boot.syncOnce())
		require.Zero(t, *calls)
	})
}

func TestWaitBeforeSync(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	require.True(t, waitBeforeSync(ctx, 0))
	require.True(t, waitBeforeSync(ctx, time.Millisecond))

	cancel()
	require.False(t, waitBeforeSync(ctx, 0), "a stop must be noticed even with no pause")
	require.False(t, waitBeforeSync(ctx, time.Hour))
}

func TestSyncBlocks_ImportStopsWhileCommittingWithoutPause(t *testing.T) {
	t.Parallel()

	const stopAt = uint64(20)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	nonce := uint64(0)
	boot, _ := newBootForPause(true, 0, nil)
	boot.chainHandler = &mock.BlockChainMock{
		GetCurrentBlockHeaderCalled: func() data.HeaderHandler {
			return &block.Block{Header: &block.BlockHeader{Nonce: nonce}}
		},
	}
	boot.syncStarter = syncStarterFunc(func() error {
		nonce++
		if nonce == stopAt {
			cancel()
		}
		return nil
	})

	boot.syncBlocks(ctx)

	require.Equal(t, stopAt, nonce, "no block may be started after the stop")
}

func stopSyncing(boot *MetaBootstrap, maxWait time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), maxWait)
	defer cancel()

	return boot.StopSyncing(ctx)
}

// The databases close once StopSyncing returns, so no block may be under way or started after it.
func TestStopSyncing_WaitsForTheBlockUnderWay(t *testing.T) {
	t.Parallel()

	boot, _ := newBootForPause(true, 6, nil)
	started := make(chan struct{}, 1000)
	var underWay, blocks atomic.Int32
	boot.syncStarter = syncStarterFunc(func() error {
		underWay.Add(1)
		defer underWay.Add(-1)
		blocks.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		time.Sleep(50 * time.Millisecond)
		return nil
	})
	meta := &MetaBootstrap{baseBootstrap: boot}
	meta.StartSyncingBlocks()
	<-started

	require.NoError(t, stopSyncing(meta, 10*time.Second))
	require.Zero(t, underWay.Load())
	atStop := blocks.Load()
	time.Sleep(20 * time.Millisecond)
	require.Equal(t, atStop, blocks.Load())
	require.NoError(t, stopSyncing(meta, time.Second), "it can be called again")
}

func TestStopSyncing_GivesUpOnABlockThatDoesNotFinish(t *testing.T) {
	t.Parallel()

	boot, _ := newBootForPause(true, 6, nil)
	started := make(chan struct{})
	var startOnce sync.Once
	release := make(chan struct{})
	defer close(release)
	boot.syncStarter = syncStarterFunc(func() error {
		startOnce.Do(func() { close(started) })
		<-release
		return nil
	})
	meta := &MetaBootstrap{baseBootstrap: boot}
	meta.StartSyncingBlocks()
	<-started

	require.ErrorIs(t, stopSyncing(meta, 20*time.Millisecond), ErrSyncNotStopped)
}

func TestStopSyncing_BeforeTheSyncStarted(t *testing.T) {
	t.Parallel()

	boot, _ := newBootForPause(true, 6, nil)
	require.NoError(t, boot.StopSyncing(context.Background()))
}

func TestWaitForHeader_EndsWhenTheSyncStops(t *testing.T) {
	t.Parallel()

	for name, wait := range map[string]func(boot *baseBootstrap) error{
		"by nonce": (*baseBootstrap).waitForHeaderNonce,
		"by hash":  (*baseBootstrap).waitForHeaderHash,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			stopping := make(chan struct{})
			boot := &baseBootstrap{waitTime: time.Minute, stopping: stopping}
			errWait := make(chan error, 1)
			go func() { errWait <- wait(boot) }()

			close(stopping)
			select {
			case err := <-errWait:
				require.ErrorIs(t, err, ErrSyncStopping)
			case <-time.After(10 * time.Second):
				require.Fail(t, "the wait did not end")
			}
		})
	}
}

const (
	slotThatRollsBack = int64(15)
	nextNonce         = uint64(6)
)

// newSimAtFailureLimit returns a node at block 5 that cannot get block 6, in a slot in which one
// more failure rolls block 5 back. The counter holds how many blocks were removed from the index.
func newSimAtFailureLimit(t *testing.T) (*syncSim, *baseBootstrap, *atomic.Int32) {
	sim, boot := newSyncSim(t)
	sim.setSlot(slotThatRollsBack)
	sim.queuedInPool = false
	boot.mapNonceSyncedWithErrors[nextNonce] = process.MaxSyncWithErrorsAllowed

	removed := &atomic.Int32{}
	boot.indexer = &consensusMock.IndexerMock{
		RevertIndexedBlockCalled: func(data.HeaderHandler) { removed.Add(1) },
	}

	return sim, boot, removed
}

func requireNothingRolledBack(t *testing.T, sim *syncSim, removed *atomic.Int32) {
	t.Helper()

	require.Zero(t, removed.Load(), "no block may be removed from the index")
	require.Equal(t, uint64(5), sim.currentHeader().GetNonce(), "the head must stay")
}

func TestSyncBlock_LiveNodeAtTheFailureLimitRollsBack(t *testing.T) {
	t.Parallel()

	sim, boot, removed := newSimAtFailureLimit(t)

	require.ErrorIs(t, boot.syncBlock(), process.ErrTimeIsOut)
	require.Equal(t, int32(1), removed.Load())
	require.Equal(t, uint64(4), sim.currentHeader().GetNonce())
}

// waitingBootstrapper waits for a header the way MetaBootstrap does when the pool lacks it
type waitingBootstrapper struct {
	*simBlockBootstrapper
	boot     *baseBootstrap
	waiting  chan struct{}
	waitOnce sync.Once
}

func (wb *waitingBootstrapper) getHeaderWithNonceRequestingIfMissing(_ uint64) (data.HeaderHandler, error) {
	wb.waitOnce.Do(func() { close(wb.waiting) })
	return nil, wb.boot.waitForHeaderNonce()
}

func TestStopSyncing_DuringTheHeaderWaitDoesNotRollBack(t *testing.T) {
	t.Parallel()

	sim, boot, removed := newSimAtFailureLimit(t)
	boot.waitTime = time.Minute
	boot.networkWatcher = &mock.MessengerStub{
		IsConnectedToTheNetworkCalled: func() bool { return true },
	}
	waiting := make(chan struct{})
	boot.blockBootstrapper = &waitingBootstrapper{
		simBlockBootstrapper: &simBlockBootstrapper{sim: sim}, boot: boot, waiting: waiting,
	}
	meta := &MetaBootstrap{baseBootstrap: boot}
	boot.syncStarter = meta
	meta.StartSyncingBlocks()
	<-waiting

	require.NoError(t, stopSyncing(meta, 10*time.Second))
	requireNothingRolledBack(t, sim, removed)
}

func TestSyncBlock_AFailureAfterTheStopDoesNotRollBack(t *testing.T) {
	t.Parallel()

	sim, boot, removed := newSimAtFailureLimit(t)
	sim.queuedInPool = true
	stopping := make(chan struct{})
	boot.stopping = stopping
	errProcess := errors.New("process failed")
	sim.processBlockErr = func(data.HeaderHandler) error {
		close(stopping)
		return errProcess
	}

	require.ErrorIs(t, boot.syncBlock(), errProcess)
	requireNothingRolledBack(t, sim, removed)
}

// failingBootstrapper fails to look a header up without waiting for it
type failingBootstrapper struct {
	*simBlockBootstrapper
}

func (fb *failingBootstrapper) getHeaderWithNonceRequestingIfMissing(_ uint64) (data.HeaderHandler, error) {
	return nil, process.ErrMissingHeader
}

// At the end of its source an import waits for a block that does not come. The last block must stay.
func TestSyncBlock_ImportWaitingForDataDoesNotRollBack(t *testing.T) {
	t.Parallel()

	t.Run("for the header", func(t *testing.T) {
		t.Parallel()

		sim, boot, removed := newSimAtFailureLimit(t)
		boot.isInImportMode = true

		require.ErrorIs(t, boot.syncBlock(), process.ErrTimeIsOut)
		requireNothingRolledBack(t, sim, removed)
	})

	t.Run("for a header whose look-up fails without a timeout", func(t *testing.T) {
		t.Parallel()

		sim, boot, removed := newSimAtFailureLimit(t)
		boot.isInImportMode = true
		boot.blockBootstrapper = &failingBootstrapper{&simBlockBootstrapper{sim: sim}}

		require.ErrorIs(t, boot.syncBlock(), process.ErrMissingHeader)
		requireNothingRolledBack(t, sim, removed)
	})

	t.Run("for the transactions", func(t *testing.T) {
		t.Parallel()

		sim, boot, removed := newSimAtFailureLimit(t)
		boot.isInImportMode = true
		sim.queuedInPool = true
		sim.processBlockErr = func(data.HeaderHandler) error { return process.ErrTimeIsOut }

		require.ErrorIs(t, boot.syncBlock(), process.ErrTimeIsOut)
		requireNothingRolledBack(t, sim, removed)
	})

	t.Run("when the fork detector reports no progress", func(t *testing.T) {
		t.Parallel()

		sim, boot, removed := newSimAtFailureLimit(t)
		boot.isInImportMode = true
		forkDetector, ok := boot.forkDetector.(*mock.ForkDetectorMock)
		require.True(t, ok)
		forkDetector.CheckForkCalled = func() *process.ForkInfo {
			info := process.NewForkInfo()
			info.IsDetected = true
			return info
		}

		require.ErrorIs(t, boot.syncBlock(), process.ErrTimeIsOut, "it must go on to request the block")
		requireNothingRolledBack(t, sim, removed)
	})
}

func TestSyncBlock_ImportWhoseBlockIsInvalidStillRollsBack(t *testing.T) {
	t.Parallel()

	sim, boot, removed := newSimAtFailureLimit(t)
	boot.isInImportMode = true
	sim.queuedInPool = true
	sim.processBlockErr = func(data.HeaderHandler) error { return process.ErrBlockHashDoesNotMatch }

	require.ErrorIs(t, boot.syncBlock(), process.ErrBlockHashDoesNotMatch)
	require.Equal(t, int32(1), removed.Load())
}

func TestSyncBlock_TheStopLeavesNoTimeForTheBlock(t *testing.T) {
	t.Parallel()

	sim, boot := newSyncSim(t)
	stopping := make(chan struct{})
	boot.stopping = stopping
	blockProcessor, ok := boot.blockProcessor.(*consensusMock.BlockProcessorMock)
	require.True(t, ok)
	blockProcessor.ProcessBlockCalled = func(_ data.HeaderHandler, haveTime func() time.Duration) error {
		require.Positive(t, haveTime())
		close(stopping)
		require.Negative(t, haveTime())
		return process.ErrTimeIsOut
	}

	require.ErrorIs(t, boot.syncBlock(), process.ErrTimeIsOut)
	require.Equal(t, uint64(5), sim.currentHeader().GetNonce(), "the head must stay")
}
