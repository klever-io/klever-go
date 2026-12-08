package storageResolvers

import (
	"fmt"
	"testing"
	"time"

	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/data/endProcess"
	"github.com/klever-io/klever-go/storage"
	"github.com/stretchr/testify/assert"
)

const timeout = time.Second * 2

func TestStorageResolver_ImplementedMethodsShouldNotPanic(t *testing.T) {
	t.Parallel()

	defer func() {
		r := recover()
		if r != nil {
			assert.Fail(t, fmt.Sprintf("%v", r))
		}
	}()

	sr := &storageResolver{}
	assert.Nil(t, sr.ProcessReceivedMessage(nil, ""))
	assert.Nil(t, sr.SetResolverDebugHandler(nil))
	sr.SetNumPeersToQuery(0, 0)
	v1, v2 := sr.NumPeersToQuery()
	assert.Equal(t, 0, v1)
	assert.Equal(t, 0, v2)
}

func TestStorageResolver_signalGracefullyClose(t *testing.T) {
	t.Parallel()

	chanClose := make(chan endProcess.ArgEndProcess, 1)
	timeToWait := time.Millisecond * 100
	sr := &storageResolver{
		chanGracefullyClose: chanClose,
		manualEpochStartNotifier: &mock.ManualEpochStartNotifierStub{
			CurrentEpochCalled: func() uint32 {
				return 0
			},
		},
		delayBeforeGracefulClose: timeToWait,
	}

	startTime := time.Now()
	endTime := time.Now()
	sr.signalGracefullyClose(nil)
	endArg := endProcess.ArgEndProcess{}

	select {
	case endArg = <-chanClose:
		endTime = time.Now()
	case <-time.After(timeout):
		assert.Fail(t, "timeout. Should have written on the output chan")
	}

	assert.True(t, timeToWait <= endTime.Sub(startTime))
	assert.Equal(t, endArg.Reason, core.ImportComplete)
}

func TestStorageResolver_signalGracefullyCloseCanNotWriteOnChanShouldNotPanic(t *testing.T) {
	t.Parallel()

	defer func() {
		r := recover()
		if r != nil {
			assert.Fail(t, fmt.Sprintf("should have not panic: %v", r))
		}
	}()

	chanClose := make(chan endProcess.ArgEndProcess)
	sr := &storageResolver{
		chanGracefullyClose: chanClose,
		manualEpochStartNotifier: &mock.ManualEpochStartNotifierStub{
			CurrentEpochCalled: func() uint32 {
				return 0
			},
		},
	}

	sr.signalGracefullyClose(nil)

	time.Sleep(time.Second)
}

func TestStorageResolver_signalGracefullyCloseDoubleSignalShouldNotPanic(t *testing.T) {
	t.Parallel()

	defer func() {
		r := recover()
		if r != nil {
			assert.Fail(t, fmt.Sprintf("should have not panic: %v", r))
		}
	}()

	chanClose := make(chan endProcess.ArgEndProcess)
	sr := &storageResolver{
		chanGracefullyClose: chanClose,
		manualEpochStartNotifier: &mock.ManualEpochStartNotifierStub{
			CurrentEpochCalled: func() uint32 {
				return 0
			},
		},
	}

	sr.signalGracefullyClose(nil)
	sr.signalGracefullyClose(nil)

	time.Sleep(time.Second)
}

// A lookup that failed because an import source epoch could not be opened ends the import as failed.
// The description names the epoch from the cause, not the current epoch, which the header resolver
// has already pushed past the damaged one.
func TestStorageResolver_signalGracefullyCloseWithUnreadableSourceSignalsImportFailed(t *testing.T) {
	t.Parallel()

	chanClose := make(chan endProcess.ArgEndProcess, 1)
	sr := &storageResolver{
		chanGracefullyClose: chanClose,
		manualEpochStartNotifier: &mock.ManualEpochStartNotifierStub{
			CurrentEpochCalled: func() uint32 {
				return 5
			},
		},
	}

	cause := fmt.Errorf("%w - SearchFirst: %w", storage.ErrKeyNotFound,
		fmt.Errorf("%w: Epoch_3/BlocksStorage: damaged", storage.ErrImportSourceUnreadable))
	sr.signalGracefullyClose(cause)

	select {
	case endArg := <-chanClose:
		assert.Equal(t, core.ImportFailed, endArg.Reason)
		assert.Contains(t, endArg.Description, "Epoch_3/BlocksStorage")
		assert.NotContains(t, endArg.Description, "5")
	case <-time.After(timeout):
		assert.Fail(t, "timeout. Should have written on the output chan")
	}
}
