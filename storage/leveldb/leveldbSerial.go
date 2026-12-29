package leveldb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/klever-io/klever-go/storage"
	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/opt"
)

var _ storage.Persister = (*SerialDB)(nil)

// SerialDB holds a pointer to the leveldb database and the path to where it is stored.
type SerialDB struct {
	*baseLevelDb
	path                    string
	maxBatchSize            int
	batchDelaySeconds       int
	sizeBatch               int
	batch                   *batch
	flushingBatch           *batch
	flushErr                error
	mutBatch                sync.RWMutex
	mutAccess               sync.RWMutex
	mutFlush                sync.Mutex
	dbAccess                chan serialQueryer
	cancel                  context.CancelFunc
	mutClosed               sync.Mutex
	closed                  bool
	testHookBeforeBatchSend func()
}

// NewSerialDB is a constructor for the leveldb persister
// It creates the files in the location given as parameter
func NewSerialDB(path string, batchDelaySeconds int, maxBatchSize int, maxOpenFiles int) (s *SerialDB, err error) {
	return newSerialDB(path, batchDelaySeconds, maxBatchSize, maxOpenFiles, nil)
}

// newSerialDB is the internal constructor allowing tests to inject testHookBeforeBatchSend
// before the background goroutines start, avoiding a data race on the field.
func newSerialDB(path string, batchDelaySeconds int, maxBatchSize int, maxOpenFiles int, testHookBeforeBatchSend func()) (s *SerialDB, err error) {
	err = os.MkdirAll(path, rwxOwner)
	if err != nil {
		return nil, err
	}

	if maxOpenFiles < 1 {
		return nil, storage.ErrInvalidNumOpenFiles
	}

	options := &opt.Options{
		// disable internal cache
		BlockCacheCapacity:     -1,
		OpenFilesCacheCapacity: maxOpenFiles,
	}

	db, err := openLevelDB(path, options)
	if err != nil {
		return nil, fmt.Errorf("%w for path %s", err, path)
	}

	return newSerialDBFromLevelDB(db, path, batchDelaySeconds, maxBatchSize, testHookBeforeBatchSend), nil
}

func newSerialDBFromLevelDB(db *leveldb.DB, path string, batchDelaySeconds int, maxBatchSize int, testHookBeforeBatchSend func()) *SerialDB {
	bldb := &baseLevelDb{
		db: db,
	}

	ctx, cancel := context.WithCancel(context.Background())
	dbStore := &SerialDB{
		baseLevelDb:             bldb,
		path:                    path,
		maxBatchSize:            maxBatchSize,
		batchDelaySeconds:       batchDelaySeconds,
		sizeBatch:               0,
		dbAccess:                make(chan serialQueryer),
		cancel:                  cancel,
		closed:                  false,
		testHookBeforeBatchSend: testHookBeforeBatchSend,
	}

	dbStore.batch = NewBatch()

	go dbStore.batchTimeoutHandle(ctx)
	go dbStore.processLoop(ctx)

	runtime.SetFinalizer(dbStore, func(db *SerialDB) {
		_ = db.Close()
	})

	return dbStore
}

func (s *SerialDB) batchTimeoutHandle(ctx context.Context) {
	for {
		select {
		case <-time.After(time.Duration(s.batchDelaySeconds) * time.Second):
			err := s.putBatch()
			if err != nil {
				log.Debug("leveldb serial putBatch", "error", err.Error())
				continue
			}
		case <-ctx.Done():
			log.Debug("closing the timed batch handler", "path", s.path)
			return
		}
	}
}

func (s *SerialDB) updateBatchWithIncrementLocked() error {
	s.mutBatch.Lock()
	s.sizeBatch++
	if s.sizeBatch < s.maxBatchSize {
		s.mutBatch.Unlock()
		return nil
	}
	s.mutBatch.Unlock()

	return s.putBatchLocked()
}

// Put adds the value to the (key, val) storage medium
func (s *SerialDB) Put(key, val []byte) error {
	s.mutAccess.RLock()
	defer s.mutAccess.RUnlock()

	if s.isClosed() {
		return storage.ErrSerialDBIsClosed
	}

	s.mutBatch.RLock()
	flushErr := s.flushErr
	if flushErr != nil {
		s.mutBatch.RUnlock()
		return fmt.Errorf("%w: %w", storage.ErrWriteRefused, flushErr)
	}
	err := s.batch.Put(key, val)
	s.mutBatch.RUnlock()
	if err != nil {
		return err
	}

	// an error from Put means the entry was not accepted. This one was, and stays readable even if
	// the flush it triggers fails: that failure is logged, and returned by the next write and by Close
	_ = s.updateBatchWithIncrementLocked()

	return nil
}

// getFromBatches looks the key up in the in-memory batches, newest first: the
// active batch, then the batch currently being handed off to processLoop, or the
// batch whose write failed and is kept as flushingBatch. Both are read under a
// single mutBatch.RLock so the swap performed by putBatchLocked is observed
// atomically and a key can never appear absent from both. A result that is not
// found means the key is not pending in memory and the caller must fall back to
// leveldb.
//
// Lock order is mutAccess -> mutFlush -> mutBatch. Readers take only mutAccess
// and mutBatch and never mutFlush, so they cannot invert the order or block
// behind an in-flight flush.
func (s *SerialDB) getFromBatches(key []byte) (batchEntry, bool) {
	s.mutBatch.RLock()
	defer s.mutBatch.RUnlock()

	entry, found := s.batch.lookup(key)
	if found {
		return entry, true
	}

	if s.flushingBatch != nil {
		return s.flushingBatch.lookup(key)
	}

	return batchEntry{}, false
}

// Get returns the value associated to the key
func (s *SerialDB) Get(key []byte) ([]byte, error) {
	s.mutAccess.RLock()
	defer s.mutAccess.RUnlock()

	if s.isClosed() {
		return nil, storage.ErrSerialDBIsClosed
	}

	entry, found := s.getFromBatches(key)

	if found {
		if entry.removed {
			return nil, storage.ErrKeyNotFound
		}
		return entry.value, nil
	}

	ch := make(chan *pairResult)
	req := &getAct{
		key:     key,
		resChan: ch,
	}

	s.dbAccess <- req
	result := <-ch
	close(ch)

	if errors.Is(result.err, leveldb.ErrNotFound) {
		return nil, storage.ErrKeyNotFound
	}
	if result.err != nil {
		return nil, result.err
	}

	return result.value, nil
}

// Has returns nil if the given key is present in the persistence medium
func (s *SerialDB) Has(key []byte) error {
	s.mutAccess.RLock()
	defer s.mutAccess.RUnlock()

	if s.isClosed() {
		return storage.ErrSerialDBIsClosed
	}

	entry, found := s.getFromBatches(key)

	if found {
		if entry.removed {
			return storage.ErrKeyNotFound
		}
		return nil
	}

	ch := make(chan error)
	req := &hasAct{
		key:     key,
		resChan: ch,
	}

	s.dbAccess <- req
	result := <-ch
	close(ch)

	return result
}

// Init initializes the storage medium and prepares it for usage
func (s *SerialDB) Init() error {
	// no special initialization needed
	return nil
}

// putBatch writes the Batch data into the database
func (s *SerialDB) putBatch() error {
	s.mutAccess.RLock()
	defer s.mutAccess.RUnlock()

	if s.isClosed() {
		return storage.ErrSerialDBIsClosed
	}

	return s.putBatchLocked()
}

// putBatchLocked swaps out the current batch and sends it for writing. mutFlush
// serializes the swap-and-send end-to-end so concurrent flushes (from Put/Remove
// triggering a size-based flush and the timer-based flush) can't interleave and
// reorder or drop batches, even though callers now only hold mutAccess.RLock().
//
// The detached batch is published as flushingBatch in the same mutBatch critical
// section that installs the new empty batch, so readers never observe a window in
// which an acknowledged entry is neither in a batch nor durable in leveldb. Once
// the write has returned successfully, leveldb holds every entry, so the batch is
// dropped and readers fall through to leveldb. If the write fails, the batch stays
// as flushingBatch so readers still see its entries, and the error is kept in
// flushErr: from then on putBatchLocked returns it without writing again, and Put
// and Remove refuse new entries with it.
func (s *SerialDB) putBatchLocked() error {
	s.mutFlush.Lock()
	defer s.mutFlush.Unlock()

	s.mutBatch.Lock()
	flushErr := s.flushErr
	if flushErr != nil {
		s.mutBatch.Unlock()
		return flushErr
	}
	dbBatch := s.batch
	s.sizeBatch = 0
	s.batch = NewBatch()
	s.flushingBatch = dbBatch
	s.mutBatch.Unlock()

	if s.testHookBeforeBatchSend != nil {
		s.testHookBeforeBatchSend()
	}

	ch := make(chan error)
	req := &putBatchAct{
		batch:   dbBatch,
		resChan: ch,
	}

	s.dbAccess <- req
	result := <-ch
	close(ch)

	s.mutBatch.Lock()
	if result != nil {
		s.flushErr = result
	} else {
		s.flushingBatch = nil
	}
	s.mutBatch.Unlock()

	if result != nil {
		log.Error("leveldb serial batch write failed, refusing further writes", "path", s.path, "error", result.Error())
	}

	return result
}

func (s *SerialDB) isClosed() bool {
	s.mutClosed.Lock()
	isClosed := s.closed
	s.mutClosed.Unlock()

	return isClosed
}

// Close closes the files/resources associated to the storage medium
func (s *SerialDB) Close() error {
	s.mutAccess.Lock()
	defer s.mutAccess.Unlock()

	s.mutClosed.Lock()

	if s.closed {
		s.mutClosed.Unlock()
		return nil
	}

	s.closed = true
	s.mutClosed.Unlock()

	flushErr := s.putBatchLocked()

	s.cancel()

	return joinCloseErrors(flushErr, s.db.Close())
}

// Remove removes the data associated to the given key
func (s *SerialDB) Remove(key []byte) error {
	s.mutAccess.RLock()
	defer s.mutAccess.RUnlock()

	if s.isClosed() {
		return storage.ErrSerialDBIsClosed
	}

	s.mutBatch.Lock()
	flushErr := s.flushErr
	if flushErr != nil {
		s.mutBatch.Unlock()
		return fmt.Errorf("%w: %w", storage.ErrWriteRefused, flushErr)
	}
	_ = s.batch.Delete(key)
	s.mutBatch.Unlock()

	// as in Put, the removal was accepted even if the flush it triggers fails: that failure is
	// logged, and returned by the next write and by Close
	_ = s.updateBatchWithIncrementLocked()

	return nil
}

// Destroy removes the storage medium stored data
func (s *SerialDB) Destroy() error {
	s.mutAccess.Lock()
	defer s.mutAccess.Unlock()

	s.mutBatch.Lock()
	s.batch.Reset()
	s.sizeBatch = 0
	s.flushingBatch = nil
	s.mutBatch.Unlock()

	s.cancel()

	s.mutClosed.Lock()
	s.closed = true
	s.mutClosed.Unlock()

	err := s.db.Close()

	if err != nil {
		return err
	}

	err = os.RemoveAll(s.path)

	return err
}

// DestroyClosed removes the already closed storage medium stored data
func (s *SerialDB) DestroyClosed() error {
	err := os.RemoveAll(s.path)
	if err != nil {
		log.Error("error destroy closed", "error", err, "path", s.path)
	}
	return err
}

func (s *SerialDB) processLoop(ctx context.Context) {
	for {
		select {
		case queryer := <-s.dbAccess:
			queryer.request(s)
		case <-ctx.Done():
			log.Debug("closing the leveldb process loop")
			return
		}
	}
}

// IsInterfaceNil returns true if there is no value under the interface
func (s *SerialDB) IsInterfaceNil() bool {
	return s == nil
}
