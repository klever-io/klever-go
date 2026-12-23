package storageResolvers

import (
	"sync"

	"github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/tools/marshal"
	"github.com/klever-io/klever-go/tools/typeConverters"
)

const (
	// numBlocksToPrefetch is how far ahead of the requested block the import source is read
	numBlocksToPrefetch = 64
	// maxConcurrentPrefetches is how many blocks are read at the same time
	maxConcurrentPrefetches = 8
)

// blockPrefetcher reads the blocks after the requested one from the import source, so that they
// are already in the storers' caches when the import asks for them. The source keeps blocks and
// transactions by hash, so consecutive blocks are apart on disk and each read may wait for it.
// It only warms caches: a block it cannot read is left for the import to request and report.
type blockPrefetcher struct {
	nonceConverter typeConverters.Uint64ByteSliceConverter
	marshalizer    marshal.Marshalizer
	noncesStorage  storage.Storer
	headersStorage storage.Storer
	txsStorage     storage.Storer

	slots     chan struct{}
	mutNext   sync.Mutex
	nextNonce uint64
}

func newBlockPrefetcher(arg ArgHeaderResolver) *blockPrefetcher {
	return &blockPrefetcher{
		nonceConverter: arg.NonceConverter,
		marshalizer:    arg.Marshalizer,
		noncesStorage:  arg.HeadersNoncesStorage,
		headersStorage: arg.HdrStorage,
		txsStorage:     arg.TxStorage,
		slots:          make(chan struct{}, maxConcurrentPrefetches),
	}
}

// prefetchAfter starts reading the blocks after nonce that were not started yet, as many as there
// are free slots, and returns without waiting for them. The next call goes on from there.
func (bp *blockPrefetcher) prefetchAfter(nonce uint64) {
	bp.mutNext.Lock()
	defer bp.mutNext.Unlock()

	isAhead := bp.nextNonce > nonce && bp.nextNonce <= nonce+numBlocksToPrefetch+1
	if !isAhead {
		bp.nextNonce = nonce + 1
	}

	for ; bp.nextNonce <= nonce+numBlocksToPrefetch; bp.nextNonce++ {
		select {
		case bp.slots <- struct{}{}:
			go bp.prefetch(bp.nextNonce)
		default:
			return
		}
	}
}

func (bp *blockPrefetcher) prefetch(nonce uint64) {
	defer func() {
		<-bp.slots
	}()

	hash, err := bp.noncesStorage.Get(bp.nonceConverter.ToByteSlice(nonce))
	if err != nil {
		return
	}

	headerBytes, err := bp.headersStorage.Get(hash)
	if err != nil {
		return
	}

	header := &block.Block{}
	err = bp.marshalizer.Unmarshal(header, headerBytes)
	if err != nil {
		return
	}

	for _, txHash := range header.GetTxHashes() {
		_, err = bp.txsStorage.Get(txHash)
		if err != nil {
			return
		}
	}
}
