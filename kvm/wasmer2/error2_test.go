package wasmer2

import (
	"errors"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/klever-io/klever-go/kvm/executor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The executor keeps its last error per OS thread. Leave a different message on many
// threads, then fail under scheduling pressure: each error must carry its own message.
func TestNewInstanceWithOptions_ErrorIsTheOneOfTheFailingCall(t *testing.T) {
	wasmerExecutor, err := CreateExecutor()
	require.NoError(t, err)

	// A module large enough that the runtime takes the P away during the call, so the
	// goroutine can come back on another thread.
	slowToReject, err := os.ReadFile("../test/features/basic-features-no-small-int-api/output/features-no-small-int-api.wasm")
	require.NoError(t, err)
	slowToReject = slowToReject[:len(slowToReject)-16]

	expected := func() string {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		_, err := wasmerExecutor.NewInstanceWithOptions(slowToReject, executor.CompilationOptions{})
		require.Error(t, err)
		return err.Error()
	}()

	const staleMarker = "stale_marker"
	require.Contains(t, expected, "Validation error", "the baseline must carry the executor's own detail")
	require.NotContains(t, expected, staleMarker)

	var seeded sync.WaitGroup
	var seeding sync.Mutex
	release := make(chan struct{})
	for i := 0; i < 4*runtime.GOMAXPROCS(0); i++ {
		seeded.Add(1)
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			seeding.Lock()
			_, seedErr := wasmerExecutor.NewInstanceWithOptions([]byte(staleMarker), executor.CompilationOptions{})
			seeding.Unlock()
			assert.ErrorContains(t, seedErr, staleMarker)
			seeded.Done()
			<-release // hold the thread so every seed lands on its own
		}()
	}
	seeded.Wait()
	close(release)

	var stop atomic.Bool
	var spinners sync.WaitGroup
	for i := 0; i < 2*runtime.GOMAXPROCS(0); i++ {
		spinners.Add(1)
		go func() {
			defer spinners.Done()
			for !stop.Load() {
			}
		}()
	}
	defer spinners.Wait()
	defer stop.Store(true)

	for i := 0; i < 3000; i++ {
		_, err := wasmerExecutor.NewInstanceWithOptions(slowToReject, executor.CompilationOptions{})
		require.ErrorIs(t, err, ErrFailedInstantiation)
		require.Equal(t, expected, err.Error(), "call %d reported another thread's error", i)
	}
}

func TestNewInstance_EmptyCodeErrorDoesNotDependOnEarlierCalls(t *testing.T) {
	wasmerExecutor, err := CreateExecutor()
	require.NoError(t, err)

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	_, err = wasmerExecutor.NewInstanceWithOptions([]byte("leftover"), executor.CompilationOptions{})
	require.Error(t, err)

	_, err = wasmerExecutor.NewInstanceWithOptions(nil, executor.CompilationOptions{})
	require.ErrorIs(t, err, ErrInvalidBytecode)
	require.Equal(t, "invalid bytecode: ", err.Error())

	_, err = wasmerExecutor.NewInstanceFromCompiledCodeWithOptions(nil, executor.CompilationOptions{})
	require.ErrorIs(t, err, ErrInvalidBytecode)
	require.Equal(t, "invalid bytecode: ", err.Error())
}

func TestCallFunction_ErrorKeepsItsText(t *testing.T) {
	instance := newLiveInstance(t)
	defer instance.Clean()

	err := instance.CallFunction("missing")
	require.Error(t, err)
	require.True(t, strings.HasPrefix(err.Error(), "failed to call the `missing` exported function: "), err.Error())
	require.NotEqual(t, "failed to call the `missing` exported function: ", err.Error())
}

func TestMemGrow_ErrorKeepsItsText(t *testing.T) {
	instance := newLiveInstance(t)
	defer instance.Clean()

	err := instance.MemGrow(1 << 20)
	require.Error(t, err)
	require.True(t, strings.HasPrefix(err.Error(), "memory grow error: Failed to grow the memory:\n    "), err.Error())
}

func TestLastErrorFormats(t *testing.T) {
	readErr := errors.New("cannot read")

	require.Equal(t, "could not create wasmer instance: detail",
		wrapLastError(ErrFailedInstantiation, "detail", nil).Error())
	require.Equal(t, "could not create wasmer instance: unknown details",
		wrapLastError(ErrFailedInstantiation, "", readErr).Error())

	require.Equal(t, "memory grow error: Failed to grow the memory:\n    detail",
		growError("detail", nil).Error())
	require.Equal(t, "memory grow error: Failed to grow the memory:\n    (unknown details)",
		growError("", readErr).Error())
}
