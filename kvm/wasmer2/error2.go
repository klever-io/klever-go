package wasmer2

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"
)

var ErrFailedInstantiation = errors.New("could not create wasmer instance")

var ErrFailedCacheImports = errors.New("could not cache imports")

var ErrInvalidBytecode = errors.New("invalid bytecode")

// errEmptyBytecode has no detail: no executor call ran, so there is no last error to read.
var errEmptyBytecode = fmt.Errorf("%w: ", ErrInvalidBytecode)

var ErrCachingFailed = errors.New("instance caching failed")

var ErrInstanceCleaned = errors.New("wasmer2 instance already cleaned")

var ErrFailedVMHooksSetup = errors.New("could not set the executor vm hooks")

// ErrOpcodeCostLayoutMismatch signals that the executor library reads an
// opcode cost struct of a different size than OpcodeCost.
var ErrOpcodeCostLayoutMismatch = errors.New("executor library opcode cost layout does not match OpcodeCost")

// ErrCompilationOptionsLayoutMismatch signals that the executor library reads a
// compilation options struct of a different size than executor.CompilationOptions.
var ErrCompilationOptionsLayoutMismatch = errors.New("executor library compilation options layout does not match CompilationOptions")

// GetLastError returns the last error message if any, otherwise returns an error.
// The executor keeps it per OS thread: read it through callExecutor, which holds
// the thread from before the failing call.
func GetLastError() (string, error) {
	var errorLength = cWasmerLastErrorLength()

	if errorLength == 0 {
		return "", nil
	}

	var errorMessage = make([]cChar, errorLength)
	// #nosec G103: unsafe.Pointer is used to convert to cChar pointer
	var errorMessagePointer = (*cChar)(unsafe.Pointer(&errorMessage[0]))

	var errorResult = cWasmerLastErrorMessage(errorMessagePointer, errorLength)

	if errorResult == -1 {
		return "", errors.New("cannot read last error")
	}

	return cGoString(errorMessagePointer), nil
}

// callExecutor runs an executor call and, when it fails, wraps target with the
// executor's last error.
func callExecutor(target error, call func() cWasmerResultT) error {
	return callExecutorWith(call, func(detail string, readErr error) error {
		return wrapLastError(target, detail, readErr)
	})
}

// callExecutorWith runs an executor call and, when it fails, hands the executor's
// last error to describe. The thread is held across both, because the executor
// keeps that error per OS thread.
func callExecutorWith(call func() cWasmerResultT, describe func(detail string, readErr error) error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if call() == cWasmerOk {
		return nil
	}

	return describe(GetLastError())
}

func wrapLastError(target error, detail string, readErr error) error {
	if readErr != nil {
		detail = "unknown details"
	}

	return fmt.Errorf("%w: %s", target, detail)
}
