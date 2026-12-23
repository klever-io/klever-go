package sync

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klever-io/klever-go/common/mock"
	consensusMock "github.com/klever-io/klever-go/core/consensus/mock"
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

	require.NoError(t, meta.StopSyncing(10*time.Second))
	require.Zero(t, underWay.Load())
	atStop := blocks.Load()
	time.Sleep(20 * time.Millisecond)
	require.Equal(t, atStop, blocks.Load())
	require.NoError(t, meta.StopSyncing(time.Second), "it can be called again")
}

func TestStopSyncing_GivesUpOnABlockThatDoesNotFinish(t *testing.T) {
	t.Parallel()

	boot, _ := newBootForPause(true, 6, nil)
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	boot.syncStarter = syncStarterFunc(func() error {
		close(started)
		<-release
		return nil
	})
	meta := &MetaBootstrap{baseBootstrap: boot}
	meta.StartSyncingBlocks()
	<-started

	require.ErrorIs(t, meta.StopSyncing(20*time.Millisecond), ErrSyncNotStopped)
}

func TestStopSyncing_BeforeTheSyncStarted(t *testing.T) {
	t.Parallel()

	boot, _ := newBootForPause(true, 6, nil)
	require.NoError(t, boot.StopSyncing(time.Second))
}
