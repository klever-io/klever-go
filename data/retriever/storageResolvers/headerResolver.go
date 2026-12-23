package storageResolvers

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	logger "github.com/klever-io/klever-go-logger"
	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/data/endProcess"
	"github.com/klever-io/klever-go/data/retriever"
	"github.com/klever-io/klever-go/data/retriever/resolvers/epochproviders"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/tools/check"
	"github.com/klever-io/klever-go/tools/marshal"
	"github.com/klever-io/klever-go/tools/typeConverters"
)

var log = logger.GetOrCreate("data/retriever/storageresolvers")

// incompleteSourceMargin is how many blocks after a missing one are looked at to tell a source that
// is incomplete from one that ends there: the last blocks of a database copied from a running node
// may be only partly written.
const incompleteSourceMargin = 1000

// ArgHeaderResolver is the argument structure used to create new HeaderResolver instance
type ArgHeaderResolver struct {
	Messenger                retriever.MessageHandler
	ResponseTopicName        string
	NonceConverter           typeConverters.Uint64ByteSliceConverter
	HdrStorage               storage.Storer
	HeadersNoncesStorage     storage.Storer
	TxStorage                storage.Storer
	Marshalizer              marshal.Marshalizer
	ManualEpochStartNotifier retriever.ManualEpochStartNotifier
	ChanGracefullyClose      chan endProcess.ArgEndProcess
	DelayBeforeGracefulClose time.Duration
	DataPacker               retriever.DataPacker
}

type headerResolver struct {
	*storageResolver
	nonceConverter   typeConverters.Uint64ByteSliceConverter
	mutEpochHandler  sync.RWMutex
	epochHandler     retriever.EpochHandler
	hdrStorage       storage.Storer
	dataPacker       retriever.DataPacker
	hdrNoncesStorage storage.Storer
	prefetcher       *blockPrefetcher
	// lastNonce is the nonce last asked for
	lastNonce atomic.Uint64
}

// NewHeaderResolver creates a new storage header resolver
func NewHeaderResolver(arg ArgHeaderResolver) (*headerResolver, error) {
	if check.IfNil(arg.Messenger) {
		return nil, common.ErrNilMessenger
	}
	if check.IfNil(arg.HdrStorage) {
		return nil, common.ErrNilHeadersStorage
	}
	if check.IfNil(arg.HeadersNoncesStorage) {
		return nil, common.ErrNilHeadersNoncesStorage
	}
	if check.IfNil(arg.DataPacker) {
		return nil, common.ErrNilDataPacker
	}
	if check.IfNil(arg.NonceConverter) {
		return nil, common.ErrNilUint64ByteSliceConverter
	}
	if check.IfNil(arg.TxStorage) {
		return nil, common.ErrNilTxStorage
	}
	if check.IfNil(arg.Marshalizer) {
		return nil, common.ErrNilMarshalizer
	}
	if check.IfNil(arg.ManualEpochStartNotifier) {
		return nil, common.ErrNilManualEpochStartNotifier
	}
	if arg.ChanGracefullyClose == nil {
		return nil, common.ErrNilGracefullyCloseChannel
	}

	epochHandler := epochproviders.NewNilEpochHandler()
	return &headerResolver{
		storageResolver: &storageResolver{
			messenger:                arg.Messenger,
			responseTopicName:        arg.ResponseTopicName,
			manualEpochStartNotifier: arg.ManualEpochStartNotifier,
			chanGracefullyClose:      arg.ChanGracefullyClose,
			delayBeforeGracefulClose: arg.DelayBeforeGracefulClose,
		},
		hdrStorage:       arg.HdrStorage,
		dataPacker:       arg.DataPacker,
		hdrNoncesStorage: arg.HeadersNoncesStorage,
		nonceConverter:   arg.NonceConverter,
		epochHandler:     epochHandler,
		prefetcher:       newBlockPrefetcher(arg),
	}, nil
}

// RequestDataFromHash searches the hash in provided storage and then will send to self the message
func (hdrRes *headerResolver) RequestDataFromHash(hash []byte, _ uint32) error {
	buff, err := hdrRes.readHeader(hash)
	if err != nil {
		hdrRes.signalGracefullyClose(err)

		return err
	}

	return hdrRes.sendToSelf(buff)
}

func (hdrRes *headerResolver) readHeader(hash []byte) ([]byte, error) {
	hdrRes.mutEpochHandler.RLock()
	epoch := hdrRes.epochHandler.Epoch()
	hdrRes.mutEpochHandler.RUnlock()

	hdrRes.manualEpochStartNotifier.NewEpoch(epoch + 1)
	hdrRes.manualEpochStartNotifier.NewEpoch(epoch + 2)

	return hdrRes.hdrStorage.SearchFirst(hash)
}

// RequestDataFromNonce requests a header by its nonce, and starts reading the blocks after it
func (hdrRes *headerResolver) RequestDataFromNonce(nonce uint64, _ uint32) error {
	hdrRes.lastNonce.Store(nonce)
	hdrRes.prefetcher.prefetchAfter(nonce)

	buff, err := hdrRes.readHeaderByNonce(nonce)
	if err != nil {
		hdrRes.signalGracefullyClose(hdrRes.explainMissing("block", nonce, err))

		return err
	}

	return hdrRes.sendToSelf(buff)
}

func (hdrRes *headerResolver) readHeaderByNonce(nonce uint64) ([]byte, error) {
	hash, err := hdrRes.hdrNoncesStorage.SearchFirst(hdrRes.nonceConverter.ToByteSlice(nonce))
	if err != nil {
		return nil, err
	}

	return hdrRes.readHeader(hash)
}

// ExplainMissingData does for the transactions of a block what explainMissing does for its header.
// Which block they belong to is not known here, but it is the one last asked for or shortly before it.
func (hdrRes *headerResolver) ExplainMissingData(cause error) error {
	return hdrRes.explainMissing("a transaction near block", hdrRes.lastNonce.Load(), cause)
}

// explainMissing tells an import that reached the end of its source from one that cannot find
// something although the source lists later blocks. That happens when the source was made with other
// storagePruning settings than the ones the import runs with, or when its old epochs were removed.
func (hdrRes *headerResolver) explainMissing(what string, nonce uint64, cause error) error {
	if errors.Is(cause, storage.ErrImportSourceUnreadable) {
		return cause
	}

	laterNonce := nonce + incompleteSourceMargin
	_, err := hdrRes.hdrNoncesStorage.SearchFirst(hdrRes.nonceConverter.ToByteSlice(laterNonce))
	if errors.Is(err, storage.ErrImportSourceUnreadable) {
		return err
	}
	if err != nil {
		return cause
	}

	return fmt.Errorf("%w: %s %d was not found but block %d is listed, "+
		"check that storagePruning in config.yaml matches the node that made the source: %w",
		storage.ErrImportSourceIncomplete, what, nonce, laterNonce, cause)
}

// RequestDataFromEpoch requests the epoch start block
func (hdrRes *headerResolver) RequestDataFromEpoch(identifier []byte) error {
	return hdrRes.RequestDataFromHash(identifier, 0)
}

// SetEpochHandler sets the epoch handler
func (hdrRes *headerResolver) SetEpochHandler(epochHandler retriever.EpochHandler) error {
	if check.IfNil(epochHandler) {
		return common.ErrNilEpochHandler
	}

	hdrRes.mutEpochHandler.Lock()
	hdrRes.epochHandler = epochHandler
	hdrRes.mutEpochHandler.Unlock()

	return nil
}

// IsInterfaceNil returns true if there is no value under the interface
func (hdrRes *headerResolver) IsInterfaceNil() bool {
	return hdrRes == nil
}
