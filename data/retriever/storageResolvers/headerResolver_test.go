package storageResolvers

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/partitioning"
	"github.com/klever-io/klever-go/data/endProcess"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/tools/check"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func createMockHeaderResolverArg() ArgHeaderResolver {
	marshalizer := &mock.MarshalizerMock{}
	dataPacker, _ := partitioning.NewSimpleDataPacker(marshalizer)

	return ArgHeaderResolver{
		Messenger:         &mock.MessageHandlerStub{},
		ResponseTopicName: "",
		NonceConverter: &mock.Uint64ByteSliceConverterMock{
			ToByteSliceCalled: func(u uint64) []byte {
				return make([]byte, 0)
			},
			ToUint64Called: func(bytes []byte) (uint64, error) {
				return 0, nil
			},
		},
		HdrStorage:               mock.NewStorerMock("Hdr", 0),
		HeadersNoncesStorage:     mock.NewStorerMock("HeadersNonces", 0),
		TxStorage:                mock.NewStorerMock("Txs", 0),
		Marshalizer:              marshalizer,
		ManualEpochStartNotifier: &mock.ManualEpochStartNotifierStub{},
		ChanGracefullyClose:      make(chan endProcess.ArgEndProcess),
		DataPacker:               dataPacker,
	}
}

func TestNewHeaderResolver_NilMessengerShouldErr(t *testing.T) {
	t.Parallel()

	arg := createMockHeaderResolverArg()
	arg.Messenger = nil
	hdRes, err := NewHeaderResolver(arg)

	assert.True(t, check.IfNil(hdRes))
	assert.Equal(t, common.ErrNilMessenger, err)
}

func TestNewHeaderResolver_NilHeaderStorageShouldErr(t *testing.T) {
	t.Parallel()

	arg := createMockHeaderResolverArg()
	arg.HdrStorage = nil
	hdRes, err := NewHeaderResolver(arg)

	assert.True(t, check.IfNil(hdRes))
	assert.Equal(t, common.ErrNilHeadersStorage, err)
}

func TestNewHeaderResolver_NilHeaderNonceStorageShouldErr(t *testing.T) {
	t.Parallel()

	arg := createMockHeaderResolverArg()
	arg.HeadersNoncesStorage = nil
	hdRes, err := NewHeaderResolver(arg)

	assert.True(t, check.IfNil(hdRes))
	assert.Equal(t, common.ErrNilHeadersNoncesStorage, err)
}

func TestNewHeaderResolver_NilNonceConverterShouldErr(t *testing.T) {
	t.Parallel()

	arg := createMockHeaderResolverArg()
	arg.NonceConverter = nil
	hdRes, err := NewHeaderResolver(arg)

	assert.True(t, check.IfNil(hdRes))
	assert.Equal(t, common.ErrNilUint64ByteSliceConverter, err)
}

func TestNewHeaderResolver_NilTxStorageShouldErr(t *testing.T) {
	t.Parallel()

	arg := createMockHeaderResolverArg()
	arg.TxStorage = nil
	hdRes, err := NewHeaderResolver(arg)

	assert.True(t, check.IfNil(hdRes))
	assert.Equal(t, common.ErrNilTxStorage, err)
}

func TestNewHeaderResolver_NilMarshalizerShouldErr(t *testing.T) {
	t.Parallel()

	arg := createMockHeaderResolverArg()
	arg.Marshalizer = nil
	hdRes, err := NewHeaderResolver(arg)

	assert.True(t, check.IfNil(hdRes))
	assert.Equal(t, common.ErrNilMarshalizer, err)
}

func TestNewHeaderResolver_NilManualEpochStartNotifierShouldErr(t *testing.T) {
	t.Parallel()

	arg := createMockHeaderResolverArg()
	arg.ManualEpochStartNotifier = nil
	hdRes, err := NewHeaderResolver(arg)

	assert.True(t, check.IfNil(hdRes))
	assert.Equal(t, common.ErrNilManualEpochStartNotifier, err)
}

func TestNewHeaderResolver_NilChanShouldErr(t *testing.T) {
	t.Parallel()

	arg := createMockHeaderResolverArg()
	arg.ChanGracefullyClose = nil
	hdRes, err := NewHeaderResolver(arg)

	assert.True(t, check.IfNil(hdRes))
	assert.Equal(t, common.ErrNilGracefullyCloseChannel, err)
}

func TestNewHeaderResolver_ShouldWork(t *testing.T) {
	t.Parallel()

	arg := createMockHeaderResolverArg()
	hdRes, err := NewHeaderResolver(arg)

	assert.False(t, check.IfNil(hdRes))
	assert.Nil(t, err)
}

func TestHeaderResolver_SetEpochHandlerNilHandlerShouldErr(t *testing.T) {
	t.Parallel()

	arg := createMockHeaderResolverArg()
	hdRes, _ := NewHeaderResolver(arg)

	err := hdRes.SetEpochHandler(nil)

	assert.Equal(t, common.ErrNilEpochHandler, err)
}

func TestHeaderResolver_SetEpochHandlerShouldWork(t *testing.T) {
	t.Parallel()

	arg := createMockHeaderResolverArg()
	hdRes, _ := NewHeaderResolver(arg)

	handler := &mock.EpochHandlerStub{}
	err := hdRes.SetEpochHandler(handler)

	assert.Nil(t, err)
	assert.True(t, handler == hdRes.epochHandler) //pointer testing
}

func TestHeaderResolver_RequestDataFromHashNotFoundNotBufferedChannelShouldErr(t *testing.T) {
	t.Parallel()

	expectedErr := errors.New("expected error")
	newEpochCalled := false
	sendCalled := false
	arg := createMockHeaderResolverArg()
	arg.HdrStorage = &mock.StorerStub{
		SearchFirstCalled: func(key []byte) ([]byte, error) {
			return nil, expectedErr
		},
	}
	arg.ManualEpochStartNotifier = &mock.ManualEpochStartNotifierStub{
		NewEpochCalled: func(epoch uint32) {
			newEpochCalled = true
		},
	}
	arg.Messenger = &mock.MessengerStub{
		SendToConnectedPeerCalled: func(topic string, buff []byte, peerID core.PeerID) error {
			sendCalled = true

			return nil
		},
	}
	hdRes, _ := NewHeaderResolver(arg)

	err := hdRes.RequestDataFromHash([]byte("hash"), 0)

	assert.Equal(t, expectedErr, err)
	assert.True(t, newEpochCalled)
	assert.False(t, sendCalled)
}

func TestHeaderResolver_RequestDataFromHashNotFoundShouldErr(t *testing.T) {
	t.Parallel()

	expectedErr := errors.New("expected error")
	newEpochCalled := false
	sendCalled := false
	arg := createMockHeaderResolverArg()
	arg.HdrStorage = &mock.StorerStub{
		SearchFirstCalled: func(key []byte) ([]byte, error) {
			return nil, expectedErr
		},
	}
	arg.ManualEpochStartNotifier = &mock.ManualEpochStartNotifierStub{
		NewEpochCalled: func(epoch uint32) {
			newEpochCalled = true
		},
	}
	arg.Messenger = &mock.MessengerStub{
		SendToConnectedPeerCalled: func(topic string, buff []byte, peerID core.PeerID) error {
			sendCalled = true

			return nil
		},
	}
	arg.ChanGracefullyClose = make(chan endProcess.ArgEndProcess, 1)
	hdRes, _ := NewHeaderResolver(arg)

	err := hdRes.RequestDataFromHash([]byte("hash"), 0)

	assert.Equal(t, expectedErr, err)
	assert.True(t, newEpochCalled)
	assert.False(t, sendCalled)

	time.Sleep(time.Second)

	select {
	case argClose := <-arg.ChanGracefullyClose:
		assert.Equal(t, core.ImportComplete, argClose.Reason)
	default:
		assert.Fail(t, "did not wrote on end chan")
	}
}

func TestHeaderResolver_RequestDataFromHashShouldWork(t *testing.T) {
	t.Parallel()

	newEpochCalled := false
	sendCalled := false
	arg := createMockHeaderResolverArg()
	arg.HdrStorage = &mock.StorerStub{
		SearchFirstCalled: func(key []byte) ([]byte, error) {
			return make([]byte, 0), nil
		},
	}
	arg.ManualEpochStartNotifier = &mock.ManualEpochStartNotifierStub{
		NewEpochCalled: func(epoch uint32) {
			newEpochCalled = true
		},
	}
	arg.Messenger = &mock.MessengerStub{
		SendToConnectedPeerCalled: func(topic string, buff []byte, peerID core.PeerID) error {
			sendCalled = true

			return nil
		},
	}
	hdRes, _ := NewHeaderResolver(arg)

	err := hdRes.RequestDataFromHash([]byte("hash"), 0)

	assert.Nil(t, err)
	assert.True(t, newEpochCalled)
	assert.True(t, sendCalled)
}

func TestHeaderResolver_RequestDataFromNonceNotFoundShouldErr(t *testing.T) {
	t.Parallel()

	expectedErr := errors.New("expected error")
	newEpochCalled := false
	sendCalled := false
	arg := createMockHeaderResolverArg()
	arg.HdrStorage = &mock.StorerStub{
		SearchFirstCalled: func(key []byte) ([]byte, error) {
			return make([]byte, 0), nil
		},
	}
	arg.HeadersNoncesStorage = &mock.StorerStub{
		GetCalled: func(key []byte) ([]byte, error) {
			return nil, storage.ErrKeyNotFound
		},
		SearchFirstCalled: func(key []byte) ([]byte, error) {
			return nil, expectedErr
		},
	}
	arg.ManualEpochStartNotifier = &mock.ManualEpochStartNotifierStub{
		NewEpochCalled: func(epoch uint32) {
			newEpochCalled = true
		},
	}
	arg.Messenger = &mock.MessengerStub{
		SendToConnectedPeerCalled: func(topic string, buff []byte, peerID core.PeerID) error {
			sendCalled = true

			return nil
		},
	}
	hdRes, _ := NewHeaderResolver(arg)

	err := hdRes.RequestDataFromNonce(1, 0)

	assert.Equal(t, expectedErr, err)
	assert.False(t, newEpochCalled)
	assert.False(t, sendCalled)
}

func TestHeaderResolver_RequestDataFromNonceShouldWork(t *testing.T) {
	t.Parallel()

	newEpochCalled := false
	sendCalled := false
	arg := createMockHeaderResolverArg()
	arg.HdrStorage = &mock.StorerStub{
		SearchFirstCalled: func(key []byte) ([]byte, error) {
			return make([]byte, 0), nil
		},
	}
	arg.HeadersNoncesStorage = &mock.StorerStub{
		GetCalled: func(key []byte) ([]byte, error) {
			return nil, storage.ErrKeyNotFound
		},
		SearchFirstCalled: func(key []byte) ([]byte, error) {
			return make([]byte, 0), nil
		},
	}
	arg.ManualEpochStartNotifier = &mock.ManualEpochStartNotifierStub{
		NewEpochCalled: func(epoch uint32) {
			newEpochCalled = true
		},
	}
	arg.Messenger = &mock.MessengerStub{
		SendToConnectedPeerCalled: func(topic string, buff []byte, peerID core.PeerID) error {
			sendCalled = true

			return nil
		},
	}
	hdRes, _ := NewHeaderResolver(arg)

	err := hdRes.RequestDataFromNonce(1, 0)

	assert.Nil(t, err)
	assert.True(t, newEpochCalled)
	assert.True(t, sendCalled)
}

func TestHeaderResolver_RequestDataFromEpochShouldWork(t *testing.T) {
	t.Parallel()

	newEpochCalled := false
	sendCalled := false
	epochIdentifier := []byte("epoch identifier")
	arg := createMockHeaderResolverArg()
	arg.HdrStorage = &mock.StorerStub{
		SearchFirstCalled: func(key []byte) ([]byte, error) {
			assert.Equal(t, epochIdentifier, key)
			return make([]byte, 0), nil
		},
	}
	arg.ManualEpochStartNotifier = &mock.ManualEpochStartNotifierStub{
		NewEpochCalled: func(epoch uint32) {
			newEpochCalled = true
		},
	}
	arg.Messenger = &mock.MessengerStub{
		SendToConnectedPeerCalled: func(topic string, buff []byte, peerID core.PeerID) error {
			sendCalled = true

			return nil
		},
	}
	hdRes, err := NewHeaderResolver(arg)
	require.Nil(t, err)

	err = hdRes.RequestDataFromEpoch(epochIdentifier)

	assert.Nil(t, err)
	assert.True(t, newEpochCalled)
	assert.True(t, sendCalled)
}

// A header lookup that fails because the import source could not be read ends the import as failed.
func TestHeaderResolver_RequestDataFromHashUnreadableSourceSignalsImportFailed(t *testing.T) {
	t.Parallel()

	errRead := fmt.Errorf("%w - SearchFirst: %w", storage.ErrKeyNotFound,
		fmt.Errorf("%w: Epoch_2/BlockStorage: file missing", storage.ErrImportSourceUnreadable))
	arg := createMockHeaderResolverArg()
	arg.HdrStorage = &mock.StorerStub{
		SearchFirstCalled: func(key []byte) ([]byte, error) {
			return nil, errRead
		},
	}
	arg.ChanGracefullyClose = make(chan endProcess.ArgEndProcess, 1)
	hdRes, _ := NewHeaderResolver(arg)

	err := hdRes.RequestDataFromHash([]byte("hash"), 0)
	require.ErrorIs(t, err, storage.ErrImportSourceUnreadable)

	select {
	case argClose := <-arg.ChanGracefullyClose:
		assert.Equal(t, core.ImportFailed, argClose.Reason)
	case <-time.After(timeout):
		assert.Fail(t, "did not write on end chan")
	}
}
