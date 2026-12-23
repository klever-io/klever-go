package storageResolversContainers_test

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/data/endProcess"
	"github.com/klever-io/klever-go/data/retriever"
	"github.com/klever-io/klever-go/data/retriever/factory/storageResolversContainers"
	"github.com/klever-io/klever-go/network/p2p"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/tools/check"
	"github.com/klever-io/klever-go/tools/typeConverters/uint64ByteSlice"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errExpected = errors.New("expected error")

func createStubTopicMessageHandlerForMeta(matchStrToErrOnCreate string, matchStrToErrOnRegister string) retriever.TopicMessageHandler {
	tmhs := mock.NewTopicMessageHandlerStub()

	tmhs.CreateTopicCalled = func(name string, createChannelForTopic bool) error {
		if matchStrToErrOnCreate == "" {
			return nil
		}
		if strings.Contains(name, matchStrToErrOnCreate) {
			return errExpected
		}

		return nil
	}

	tmhs.RegisterMessageProcessorCalled = func(topic string, handler p2p.MessageProcessor) error {
		if matchStrToErrOnRegister == "" {
			return nil
		}
		if strings.Contains(topic, matchStrToErrOnRegister) {
			return errExpected
		}

		return nil
	}

	return tmhs
}

func createStoreForMeta() retriever.StorageService {
	return &mock.ChainStorerMock{
		GetStorerCalled: func(unitType retriever.UnitType) storage.Storer {
			return &mock.StorerStub{}
		},
	}
}

//------- NewResolversContainerFactory

func TestNewMetaResolversContainerFactory_NilMessengerShouldErr(t *testing.T) {
	t.Parallel()

	args := getArgumentsMeta()
	args.Messenger = nil
	rcf, err := storageResolversContainers.NewMetaResolversContainerFactory(args)

	assert.Nil(t, rcf)
	assert.Equal(t, common.ErrNilMessenger, err)
}

func TestNewMetaResolversContainerFactory_NilStoreShouldErr(t *testing.T) {
	t.Parallel()

	args := getArgumentsMeta()
	args.Store = nil
	rcf, err := storageResolversContainers.NewMetaResolversContainerFactory(args)

	assert.Nil(t, rcf)
	assert.Equal(t, common.ErrNilStore, err)
}

func TestNewMetaResolversContainerFactory_NilMarshalizerShouldErr(t *testing.T) {
	t.Parallel()

	args := getArgumentsMeta()
	args.Marshalizer = nil
	rcf, err := storageResolversContainers.NewMetaResolversContainerFactory(args)

	assert.Nil(t, rcf)
	assert.Equal(t, common.ErrNilMarshalizer, err)
}

func TestNewMetaResolversContainerFactory_NilUint64SliceConverterShouldErr(t *testing.T) {
	t.Parallel()

	args := getArgumentsMeta()
	args.Uint64ByteSliceConverter = nil
	rcf, err := storageResolversContainers.NewMetaResolversContainerFactory(args)

	assert.Nil(t, rcf)
	assert.Equal(t, common.ErrNilUint64ByteSliceConverter, err)
}

func TestNewMetaResolversContainerFactory_NilDataPackerShouldErr(t *testing.T) {
	t.Parallel()

	args := getArgumentsMeta()
	args.DataPacker = nil
	rcf, err := storageResolversContainers.NewMetaResolversContainerFactory(args)

	assert.Nil(t, rcf)
	assert.Equal(t, common.ErrNilDataPacker, err)
}

func TestNewMetaResolversContainerFactory_ShouldWork(t *testing.T) {
	t.Parallel()

	args := getArgumentsMeta()
	rcf, err := storageResolversContainers.NewMetaResolversContainerFactory(args)

	assert.Nil(t, err)
	assert.False(t, check.IfNil(rcf))
}

//------- Create

func TestMetaResolversContainerFactory_CreateShouldWork(t *testing.T) {
	t.Parallel()

	args := getArgumentsMeta()
	rcf, _ := storageResolversContainers.NewMetaResolversContainerFactory(args)

	container, err := rcf.Create()

	assert.NotNil(t, container)
	assert.Nil(t, err)
}

// recordingStorer answers from values and records the keys it was asked for
type recordingStorer struct {
	*mock.StorerStub
	mut    sync.Mutex
	values map[string][]byte
	asked  map[string]bool
}

func newRecordingStorer(values map[string][]byte) *recordingStorer {
	rs := &recordingStorer{values: values, asked: make(map[string]bool)}
	rs.StorerStub = &mock.StorerStub{GetCalled: rs.get, SearchFirstCalled: rs.get}

	return rs
}

func (rs *recordingStorer) get(key []byte) ([]byte, error) {
	rs.mut.Lock()
	defer rs.mut.Unlock()

	rs.asked[string(key)] = true
	value, ok := rs.values[string(key)]
	if !ok {
		return nil, storage.ErrKeyNotFound
	}

	return value, nil
}

func (rs *recordingStorer) wasAsked(key []byte) bool {
	rs.mut.Lock()
	defer rs.mut.Unlock()

	return rs.asked[string(key)]
}

// The header resolver has to read ahead from the transaction storage, and the transaction resolver
// has to ask it why a transaction is missing. Errors in either are not reported, so this checks
// which storages are read.
func TestMetaResolversContainerFactory_CreateConnectsTheResolvers(t *testing.T) {
	t.Parallel()

	const (
		requestedNonce = uint64(7)
		laterNonce     = requestedNonce + 1000
	)
	converter := uint64ByteSlice.NewBigEndianConverter()
	marshalizer := &mock.MarshalizerMock{}
	hash, nextHash, txHash := []byte("hash"), []byte("next hash"), []byte("tx hash")
	nextHeader, err := marshalizer.Marshal(&block.Block{
		Header:   &block.BlockHeader{Nonce: requestedNonce + 1},
		TxHashes: [][]byte{txHash},
	})
	require.NoError(t, err)

	nonces := newRecordingStorer(map[string][]byte{
		string(converter.ToByteSlice(requestedNonce)):     hash,
		string(converter.ToByteSlice(requestedNonce + 1)): nextHash,
	})
	headers := newRecordingStorer(map[string][]byte{string(hash): []byte("header"), string(nextHash): nextHeader})
	txs := newRecordingStorer(nil)

	messenger := mock.NewTopicMessageHandlerStub()
	messenger.SendToConnectedPeerCalled = func(string, []byte, core.PeerID) error { return nil }

	args := getArgumentsMeta()
	args.Messenger = messenger
	args.Uint64ByteSliceConverter = converter
	args.Marshalizer = marshalizer
	args.Store = &mock.ChainStorerMock{
		GetStorerCalled: func(unitType retriever.UnitType) storage.Storer {
			switch unitType {
			case retriever.HdrNonceHashDataUnit:
				return nonces
			case retriever.BlockUnit:
				return headers
			case retriever.TransactionUnit:
				return txs
			default:
				return &mock.StorerStub{}
			}
		},
	}
	rcf, err := storageResolversContainers.NewMetaResolversContainerFactory(args)
	require.NoError(t, err)
	container, err := rcf.Create()
	require.NoError(t, err)

	resolver, err := container.Get(common.BlocksTopic)
	require.NoError(t, err)
	headerResolver, ok := resolver.(retriever.HeaderResolver)
	require.True(t, ok)
	require.NoError(t, headerResolver.RequestDataFromNonce(requestedNonce, 0))
	require.Eventually(t, func() bool { return txs.wasAsked(txHash) }, 5*time.Second, time.Millisecond,
		"the transactions of the next block must be read ahead")

	txResolver, err := container.Get(common.TransactionTopic)
	require.NoError(t, err)
	require.False(t, nonces.wasAsked(converter.ToByteSlice(laterNonce)))
	require.ErrorIs(t, txResolver.RequestDataFromHash([]byte("missing"), 0), storage.ErrKeyNotFound)
	require.True(t, nonces.wasAsked(converter.ToByteSlice(laterNonce)),
		"it must look for later blocks to tell an incomplete source from its end")
}

func getArgumentsMeta() storageResolversContainers.FactoryArgs {
	return storageResolversContainers.FactoryArgs{
		Messenger:                createStubTopicMessageHandlerForMeta("", ""),
		Store:                    createStoreForMeta(),
		Marshalizer:              &mock.MarshalizerMock{},
		Uint64ByteSliceConverter: &mock.Uint64ByteSliceConverterMock{},
		DataPacker:               &mock.DataPackerStub{},
		ManualEpochStartNotifier: &mock.ManualEpochStartNotifierStub{},
		ChanGracefullyClose:      make(chan endProcess.ArgEndProcess),
	}
}
