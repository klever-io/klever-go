package storageResolvers

import (
	"encoding/binary"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/data/endProcess"
	"github.com/klever-io/klever-go/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	prefetchWait = 5 * time.Second
	prefetchTick = time.Millisecond
)

// importSource is an import source in memory that records what is read from it
type importSource struct {
	mut     sync.Mutex
	nonces  map[string][]byte
	headers map[string][]byte
	txs     map[string][]byte

	read map[string]int
	// gate, when set, holds every prefetch read until it is closed
	gate       chan struct{}
	waiting    int
	maxWaiting int
}

func nonceKey(nonce uint64) []byte {
	return binary.BigEndian.AppendUint64(nil, nonce)
}

func hashOf(nonce uint64) string {
	return fmt.Sprintf("hash-%d", nonce)
}

func txOf(nonce uint64) string {
	return fmt.Sprintf("tx-%d", nonce)
}

// newImportSource holds the blocks first..last, each with one transaction
func newImportSource(t *testing.T, first, last uint64) *importSource {
	src := &importSource{
		nonces:  make(map[string][]byte),
		headers: make(map[string][]byte),
		txs:     make(map[string][]byte),
		read:    make(map[string]int),
	}
	for nonce := first; nonce <= last; nonce++ {
		header := &block.Block{
			Header:   &block.BlockHeader{Nonce: nonce},
			TxHashes: [][]byte{[]byte(txOf(nonce))},
		}
		headerBytes, err := (&mock.MarshalizerMock{}).Marshal(header)
		require.NoError(t, err)

		src.nonces[string(nonceKey(nonce))] = []byte(hashOf(nonce))
		src.headers[hashOf(nonce)] = headerBytes
		src.txs[txOf(nonce)] = []byte("tx")
	}

	return src
}

func (src *importSource) get(values map[string][]byte, key []byte) ([]byte, error) {
	src.mut.Lock()
	defer src.mut.Unlock()

	src.read[string(key)]++
	value, ok := values[string(key)]
	if !ok {
		return nil, storage.ErrKeyNotFound
	}

	return value, nil
}

func (src *importSource) waitForGate() {
	if src.gate == nil {
		return
	}

	src.mut.Lock()
	src.waiting++
	src.maxWaiting = max(src.maxWaiting, src.waiting)
	src.mut.Unlock()

	<-src.gate

	src.mut.Lock()
	src.waiting--
	src.mut.Unlock()
}

func (src *importSource) timesRead(key string) int {
	src.mut.Lock()
	defer src.mut.Unlock()

	return src.read[key]
}

func (src *importSource) numWaiting() int {
	src.mut.Lock()
	defer src.mut.Unlock()

	return src.waiting
}

func (src *importSource) mostWaiting() int {
	src.mut.Lock()
	defer src.mut.Unlock()

	return src.maxWaiting
}

func (src *importSource) storer(values map[string][]byte) *mock.StorerStub {
	return &mock.StorerStub{
		GetCalled: func(key []byte) ([]byte, error) {
			return src.get(values, key)
		},
		SearchFirstCalled: func(key []byte) ([]byte, error) {
			return src.get(values, key)
		},
	}
}

func (src *importSource) resolverArg() ArgHeaderResolver {
	arg := createMockHeaderResolverArg()
	arg.NonceConverter = &mock.Uint64ByteSliceConverterMock{ToByteSliceCalled: nonceKey}
	arg.HdrStorage = src.storer(src.headers)
	arg.TxStorage = src.storer(src.txs)
	arg.ChanGracefullyClose = make(chan endProcess.ArgEndProcess, 1)
	arg.Messenger = &mock.MessengerStub{
		SendToConnectedPeerCalled: func(string, []byte, core.PeerID) error { return nil },
	}

	nonces := src.storer(src.nonces)
	nonces.GetCalled = func(key []byte) ([]byte, error) {
		src.waitForGate()
		return src.get(src.nonces, key)
	}
	arg.HeadersNoncesStorage = nonces

	return arg
}

// prefetchUntil repeats the request of one block until the given transaction was read, as an import
// repeats it for each block: one call starts only as many reads as there are free slots.
func prefetchUntil(t *testing.T, bp *blockPrefetcher, src *importSource, nonce uint64, key string) {
	t.Helper()

	require.Eventually(t, func() bool {
		bp.prefetchAfter(nonce)
		return src.timesRead(key) > 0
	}, prefetchWait, prefetchTick)
}

func requireIdle(t *testing.T, bp *blockPrefetcher) {
	t.Helper()

	require.Eventually(t, func() bool { return len(bp.slots) == 0 }, prefetchWait, prefetchTick)
}

func TestBlockPrefetcher_ReadsTheNextBlocksOnceAndNoFurther(t *testing.T) {
	t.Parallel()

	src := newImportSource(t, 1, 3*numBlocksToPrefetch)
	bp := newBlockPrefetcher(src.resolverArg())

	last := uint64(10 + numBlocksToPrefetch)
	prefetchUntil(t, bp, src, 10, txOf(last))
	bp.prefetchAfter(10)
	requireIdle(t, bp)

	assert.Zero(t, src.timesRead(txOf(10)), "the requested block is not prefetched")
	assert.Zero(t, src.timesRead(txOf(last+1)), "read too far ahead")
	for nonce := uint64(11); nonce <= last; nonce++ {
		assert.Equal(t, 1, src.timesRead(hashOf(nonce)), "header %d", nonce)
		assert.Equal(t, 1, src.timesRead(txOf(nonce)), "transaction of block %d", nonce)
	}
}

func TestBlockPrefetcher_DoesNotWaitAndBoundsTheReads(t *testing.T) {
	t.Parallel()

	src := newImportSource(t, 1, 2*numBlocksToPrefetch)
	src.gate = make(chan struct{})
	bp := newBlockPrefetcher(src.resolverArg())

	// every read is held, so these calls would not return if they waited for one
	for nonce := uint64(0); nonce < 20; nonce++ {
		bp.prefetchAfter(nonce)
	}
	require.Eventually(t, func() bool {
		return src.numWaiting() == maxConcurrentPrefetches
	}, prefetchWait, prefetchTick)

	close(src.gate)
	prefetchUntil(t, bp, src, 20, txOf(20+numBlocksToPrefetch))
	requireIdle(t, bp)
	assert.Equal(t, maxConcurrentPrefetches, src.mostWaiting())
}

func TestBlockPrefetcher_FollowsAJump(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		from uint64
		to   uint64
	}{
		"forward":  {from: 1, to: 1000},
		"backward": {from: 1000, to: 1},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			src := newImportSource(t, 1, 1200)
			bp := newBlockPrefetcher(src.resolverArg())

			prefetchUntil(t, bp, src, tt.from, txOf(tt.from+numBlocksToPrefetch))
			prefetchUntil(t, bp, src, tt.to, txOf(tt.to+numBlocksToPrefetch))
			requireIdle(t, bp)

			assert.Equal(t, 1, src.timesRead(txOf(tt.to+1)))
			assert.Zero(t, src.timesRead(txOf(500)), "the blocks jumped over are not read")
		})
	}
}

func TestBlockPrefetcher_SkipsWhatItCannotRead(t *testing.T) {
	t.Parallel()

	src := newImportSource(t, 1, 100)
	delete(src.nonces, string(nonceKey(2)))
	delete(src.headers, hashOf(3))
	src.headers[hashOf(4)] = []byte("not a header")
	delete(src.txs, txOf(5))
	bp := newBlockPrefetcher(src.resolverArg())

	prefetchUntil(t, bp, src, 1, txOf(6))
	requireIdle(t, bp)

	assert.Zero(t, src.timesRead(hashOf(2)))
	assert.Zero(t, src.timesRead(txOf(3)))
	assert.Zero(t, src.timesRead(txOf(4)))
	assert.Equal(t, 1, src.timesRead(txOf(5)))
}

func TestHeaderResolver_RequestDataFromNoncePrefetchesTheNextBlocks(t *testing.T) {
	t.Parallel()

	src := newImportSource(t, 1, 10)
	hdRes, err := NewHeaderResolver(src.resolverArg())
	require.NoError(t, err)

	require.NoError(t, hdRes.RequestDataFromNonce(1, 0))
	require.Eventually(t, func() bool { return src.timesRead(txOf(2)) == 1 }, prefetchWait, prefetchTick)
}

// An import whose source lists blocks well after the one it cannot find did not reach the end.
// The later block is only looked up to explain a missing one. If that cannot be read, the import
// must not be reported as complete.
func TestHeaderResolver_RequestDataFromNonceUnreadableLaterNonceEndsTheImportAsFailed(t *testing.T) {
	t.Parallel()

	src := newImportSource(t, 1, 10)
	arg := src.resolverArg()
	arg.HeadersNoncesStorage = &mock.StorerStub{
		GetCalled: func(key []byte) ([]byte, error) { return src.get(src.nonces, key) },
		SearchFirstCalled: func(key []byte) ([]byte, error) {
			if string(key) == string(nonceKey(11+incompleteSourceMargin)) {
				return nil, storage.ErrImportSourceUnreadable
			}
			return src.get(src.nonces, key)
		},
	}
	hdRes, err := NewHeaderResolver(arg)
	require.NoError(t, err)

	require.ErrorIs(t, hdRes.RequestDataFromNonce(11, 0), storage.ErrKeyNotFound)
	select {
	case argClose := <-arg.ChanGracefullyClose:
		assert.Equal(t, core.ImportFailed, argClose.Reason)
	case <-time.After(prefetchWait):
		assert.Fail(t, "did not write on end chan")
	}
}

func TestHeaderResolver_RequestDataFromNonceMissingHeaderEndsTheImport(t *testing.T) {
	t.Parallel()

	const missing = uint64(50)
	tests := map[string]struct {
		lastNonce uint64
		readErr   error
		reason    string
	}{
		"source ends there":                          {lastNonce: missing - 1, reason: core.ImportComplete},
		"only the last blocks are partly written":    {lastNonce: missing + incompleteSourceMargin - 1, reason: core.ImportComplete},
		"source lists later blocks":                  {lastNonce: missing + incompleteSourceMargin, reason: core.ImportFailed},
		"source that cannot be read keeps its error": {lastNonce: missing + incompleteSourceMargin, readErr: storage.ErrImportSourceUnreadable, reason: core.ImportFailed},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			src := newImportSource(t, 1, tt.lastNonce)
			delete(src.headers, hashOf(missing))
			arg := src.resolverArg()
			if tt.readErr != nil {
				arg.HdrStorage = &mock.StorerStub{
					GetCalled:         func([]byte) ([]byte, error) { return nil, tt.readErr },
					SearchFirstCalled: func([]byte) ([]byte, error) { return nil, tt.readErr },
				}
			}
			hdRes, err := NewHeaderResolver(arg)
			require.NoError(t, err)

			err = hdRes.RequestDataFromNonce(missing, 0)
			require.Error(t, err)
			require.NotErrorIs(t, err, storage.ErrImportSourceIncomplete, "the caller gets the lookup error")

			select {
			case argClose := <-arg.ChanGracefullyClose:
				assert.Equal(t, tt.reason, argClose.Reason)
				isIncomplete := tt.reason == core.ImportFailed && tt.readErr == nil
				if isIncomplete {
					assert.Contains(t, argClose.Description, "storagePruning")
				} else {
					assert.NotContains(t, argClose.Description, "storagePruning")
				}
			case <-time.After(prefetchWait):
				assert.Fail(t, "did not write on end chan")
			}
		})
	}
}
