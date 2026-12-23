package storageResolvers

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/data/endProcess"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/tools/check"
	"github.com/klever-io/klever-go/tools/typeConverters/uint64ByteSlice"
	"github.com/stretchr/testify/assert"
)

func createMockSliceResolverArg() ArgSliceResolver {
	return ArgSliceResolver{
		Messenger:                &mock.MessageHandlerStub{},
		ResponseTopicName:        "",
		Storage:                  mock.NewStorerMock("Storage", 0),
		DataPacker:               &mock.DataPackerStub{},
		Marshalizer:              &mock.MarshalizerMock{},
		ManualEpochStartNotifier: &mock.ManualEpochStartNotifierStub{},
		ChanGracefullyClose:      make(chan endProcess.ArgEndProcess),
		MissingDataExplainer:     explainerStub(func(cause error) error { return cause }),
	}
}

type explainerStub func(cause error) error

func (e explainerStub) ExplainMissingData(cause error) error { return e(cause) }

func (e explainerStub) IsInterfaceNil() bool { return e == nil }

func TestNewSliceResolver_NilMessengerShouldErr(t *testing.T) {
	t.Parallel()

	arg := createMockSliceResolverArg()
	arg.Messenger = nil
	sr, err := NewSliceResolver(arg)

	assert.True(t, check.IfNil(sr))
	assert.Equal(t, common.ErrNilMessenger, err)
}

func TestNewSliceResolver_NilStorageShouldErr(t *testing.T) {
	t.Parallel()

	arg := createMockSliceResolverArg()
	arg.Storage = nil
	sr, err := NewSliceResolver(arg)

	assert.True(t, check.IfNil(sr))
	assert.Equal(t, common.ErrNilStore, err)
}

func TestNewSliceResolver_NilMarshalizerShouldErr(t *testing.T) {
	t.Parallel()

	arg := createMockSliceResolverArg()
	arg.Marshalizer = nil
	sr, err := NewSliceResolver(arg)

	assert.True(t, check.IfNil(sr))
	assert.Equal(t, common.ErrNilMarshalizer, err)
}

func TestNewSliceResolver_NilDataPackerShouldErr(t *testing.T) {
	t.Parallel()

	arg := createMockSliceResolverArg()
	arg.DataPacker = nil
	sr, err := NewSliceResolver(arg)

	assert.True(t, check.IfNil(sr))
	assert.Equal(t, common.ErrNilDataPacker, err)
}

func TestNewSliceResolver_NilManualEpochStartNotifierShouldErr(t *testing.T) {
	t.Parallel()

	arg := createMockSliceResolverArg()
	arg.ManualEpochStartNotifier = nil
	sr, err := NewSliceResolver(arg)

	assert.True(t, check.IfNil(sr))
	assert.Equal(t, common.ErrNilManualEpochStartNotifier, err)
}

func TestNewSliceResolver_NilGracefullyCloseChanShouldErr(t *testing.T) {
	t.Parallel()

	arg := createMockSliceResolverArg()
	arg.ChanGracefullyClose = nil
	sr, err := NewSliceResolver(arg)

	assert.True(t, check.IfNil(sr))
	assert.Equal(t, common.ErrNilGracefullyCloseChannel, err)
}

func TestNewSliceResolver_ShouldWork(t *testing.T) {
	t.Parallel()

	arg := createMockSliceResolverArg()
	sr, err := NewSliceResolver(arg)

	assert.False(t, check.IfNil(sr))
	assert.Nil(t, err)
}

func TestSliceResolver_RequestDataFromHashNotFoundShouldErr(t *testing.T) {
	t.Parallel()

	expectedErr := errors.New("expected error")
	sendWasCalled := false
	arg := createMockSliceResolverArg()
	arg.Storage = &mock.StorerStub{
		GetCalled: func(key []byte) ([]byte, error) {
			return nil, expectedErr
		},
	}
	arg.Messenger = &mock.MessengerStub{
		SendToConnectedPeerCalled: func(topic string, buff []byte, peerID core.PeerID) error {
			sendWasCalled = true
			return nil
		},
	}
	arg.ChanGracefullyClose = make(chan endProcess.ArgEndProcess, 1)
	sr, _ := NewSliceResolver(arg)

	err := sr.RequestDataFromHash([]byte("hash"), 0)

	assert.Equal(t, expectedErr, err)
	assert.False(t, sendWasCalled)

	time.Sleep(time.Second)

	select {
	case argClose := <-arg.ChanGracefullyClose:
		assert.Equal(t, core.ImportComplete, argClose.Reason)
	default:
		assert.Fail(t, "did not wrote on end chan")
	}
}

func TestSliceResolver_RequestDataFromHashShouldWork(t *testing.T) {
	t.Parallel()

	sendWasCalled := false
	arg := createMockSliceResolverArg()
	arg.Storage = &mock.StorerStub{
		GetCalled: func(key []byte) ([]byte, error) {
			return make([]byte, 0), nil
		},
	}
	arg.Messenger = &mock.MessengerStub{
		SendToConnectedPeerCalled: func(topic string, buff []byte, peerID core.PeerID) error {
			sendWasCalled = true
			return nil
		},
	}
	sr, _ := NewSliceResolver(arg)

	err := sr.RequestDataFromHash([]byte("hash"), 0)

	assert.Nil(t, err)
	assert.True(t, sendWasCalled)
}

func TestSliceResolver_RequestDataFromHashesShouldWork(t *testing.T) {
	t.Parallel()

	numSendCalled := 0
	numGetCalled := 0
	arg := createMockSliceResolverArg()
	arg.Storage = &mock.StorerStub{
		GetCalled: func(key []byte) ([]byte, error) {
			numGetCalled++
			return make([]byte, 0), nil
		},
	}
	arg.Messenger = &mock.MessengerStub{
		SendToConnectedPeerCalled: func(topic string, buff []byte, peerID core.PeerID) error {
			numSendCalled++
			return nil
		},
	}
	sr, _ := NewSliceResolver(arg)

	hashes := [][]byte{[]byte("hash1"), []byte("hash2")}
	err := sr.RequestDataFromHashArray(hashes, 0)

	assert.Nil(t, err)
	assert.Equal(t, len(hashes), numSendCalled)
	assert.Equal(t, len(hashes), numGetCalled)
}

func TestSliceResolver_GetErroredShouldReturnErr(t *testing.T) {
	t.Parallel()

	numSendCalled := 0
	numGetCalled := 0
	expectedErr := errors.New("expected err")
	arg := createMockSliceResolverArg()
	arg.Storage = &mock.StorerStub{
		GetCalled: func(key []byte) ([]byte, error) {
			numGetCalled++
			if numGetCalled == 1 {
				return nil, expectedErr
			}

			return make([]byte, 0), nil
		},
	}
	arg.Messenger = &mock.MessengerStub{
		SendToConnectedPeerCalled: func(topic string, buff []byte, peerID core.PeerID) error {
			numSendCalled++
			return nil
		},
	}
	arg.ChanGracefullyClose = make(chan endProcess.ArgEndProcess, 1)
	sr, _ := NewSliceResolver(arg)

	hashes := [][]byte{[]byte("hash1"), []byte("hash2")}
	err := sr.RequestDataFromHashArray(hashes, 0)

	assert.True(t, errors.Is(err, expectedErr))
	assert.Equal(t, len(hashes)-1, numSendCalled)
	assert.Equal(t, len(hashes), numGetCalled)

	time.Sleep(time.Second)

	select {
	case argClose := <-arg.ChanGracefullyClose:
		assert.Equal(t, core.ImportComplete, argClose.Reason)
	default:
		assert.Fail(t, "did not wrote on end chan")
	}
}

func TestSliceResolver_SendErroredShouldReturnErr(t *testing.T) {
	t.Parallel()

	numSendCalled := 0
	numGetCalled := 0
	expectedErr := errors.New("expected err")
	arg := createMockSliceResolverArg()
	arg.Storage = &mock.StorerStub{
		GetCalled: func(key []byte) ([]byte, error) {
			numGetCalled++
			return make([]byte, 0), nil
		},
	}
	arg.Messenger = &mock.MessengerStub{
		SendToConnectedPeerCalled: func(topic string, buff []byte, peerID core.PeerID) error {
			numSendCalled++
			if numSendCalled == 1 {
				return expectedErr
			}
			return nil
		},
	}
	sr, _ := NewSliceResolver(arg)

	hashes := [][]byte{[]byte("hash1"), []byte("hash2")}
	err := sr.RequestDataFromHashArray(hashes, 0)

	assert.True(t, errors.Is(err, expectedErr))
	assert.Equal(t, 1, numSendCalled)
	assert.Equal(t, len(hashes), numGetCalled)
}

// A batch whose first miss is a failed read of the import source and whose last is a plain miss
// still ends the import as failed.
func TestSliceResolver_RequestDataFromHashArrayKeepsAnEarlierUnreadableSource(t *testing.T) {
	t.Parallel()

	errRead := fmt.Errorf("%w: Epoch_2/MiniBlocks: file missing", storage.ErrImportSourceUnreadable)
	arg := createMockSliceResolverArg()
	arg.Storage = &mock.StorerStub{
		GetCalled: func(key []byte) ([]byte, error) {
			if string(key) == "hash1" {
				return nil, errRead
			}

			return nil, storage.ErrKeyNotFound
		},
	}
	arg.ChanGracefullyClose = make(chan endProcess.ArgEndProcess, 1)
	sr, _ := NewSliceResolver(arg)

	err := sr.RequestDataFromHashArray([][]byte{[]byte("hash1"), []byte("hash2")}, 0)
	assert.ErrorIs(t, err, storage.ErrImportSourceUnreadable)
	assert.ErrorIs(t, err, storage.ErrKeyNotFound)

	select {
	case argClose := <-arg.ChanGracefullyClose:
		assert.Equal(t, core.ImportFailed, argClose.Reason)
	case <-time.After(timeout):
		assert.Fail(t, "did not write on end chan")
	}
}

func TestNewSliceResolver_NilMissingDataExplainerShouldErr(t *testing.T) {
	t.Parallel()

	arg := createMockSliceResolverArg()
	arg.MissingDataExplainer = nil

	sr, err := NewSliceResolver(arg)

	assert.Equal(t, common.ErrNilMissingDataExplainer, err)
	assert.True(t, check.IfNil(sr))
}

// A transaction that is missing although the source lists later blocks ends the import as failed,
// one that is missing at the end of the source ends it as complete.
func TestSliceResolver_MissingTransaction(t *testing.T) {
	t.Parallel()

	const requestedNonce = uint64(5)
	requests := map[string]func(sr *sliceResolver) error{
		"one hash":       func(sr *sliceResolver) error { return sr.RequestDataFromHash([]byte("hash"), 0) },
		"several hashes": func(sr *sliceResolver) error { return sr.RequestDataFromHashArray([][]byte{[]byte("hash")}, 0) },
	}
	sources := map[string]struct {
		lastNonce uint64
		reason    string
	}{
		"later blocks are listed":       {requestedNonce + incompleteSourceMargin, core.ImportFailed},
		"the source ends in the margin": {requestedNonce + incompleteSourceMargin - 1, core.ImportComplete},
	}

	for requestName, request := range requests {
		for sourceName, source := range sources {
			t.Run(requestName+", "+sourceName, func(t *testing.T) {
				t.Parallel()

				converter := uint64ByteSlice.NewBigEndianConverter()
				argHeader := createMockHeaderResolverArg()
				argHeader.NonceConverter = converter
				argHeader.Messenger = &mock.MessageHandlerStub{
					SendToConnectedPeerCalled: func(string, []byte, core.PeerID) error { return nil },
				}
				argHeader.HeadersNoncesStorage = &mock.StorerStub{
					GetCalled: func([]byte) ([]byte, error) { return nil, storage.ErrKeyNotFound },
					SearchFirstCalled: func(key []byte) ([]byte, error) {
						nonce, err := converter.ToUint64(key)
						if err != nil || nonce > source.lastNonce {
							return nil, storage.ErrKeyNotFound
						}
						return []byte("header hash"), nil
					},
				}
				argHeader.HdrStorage = &mock.StorerStub{
					SearchFirstCalled: func([]byte) ([]byte, error) { return []byte("header"), nil },
				}
				hdrRes, err := NewHeaderResolver(argHeader)
				assert.NoError(t, err)
				assert.NoError(t, hdrRes.RequestDataFromNonce(requestedNonce, 0))

				arg := createMockSliceResolverArg()
				arg.Storage = &mock.StorerStub{
					GetCalled: func([]byte) ([]byte, error) { return nil, storage.ErrKeyNotFound },
				}
				arg.ChanGracefullyClose = make(chan endProcess.ArgEndProcess, 1)
				arg.MissingDataExplainer = hdrRes
				sr, err := NewSliceResolver(arg)
				assert.NoError(t, err)

				assert.ErrorIs(t, request(sr), storage.ErrKeyNotFound)
				select {
				case argClose := <-arg.ChanGracefullyClose:
					assert.Equal(t, source.reason, argClose.Reason)
				case <-time.After(timeout):
					assert.Fail(t, "did not write on end chan")
				}
			})
		}
	}
}
