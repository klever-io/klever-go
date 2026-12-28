package leveldb

import (
	"sync"

	"github.com/klever-io/klever-go/storage"
	"github.com/syndtr/goleveldb/leveldb"
)

var _ storage.Batcher = (*batch)(nil)

type batchEntry struct {
	value   []byte
	removed bool
}

type batch struct {
	batch      *leveldb.Batch
	cachedData map[string]batchEntry
	mutBatch   sync.RWMutex
}

// NewBatch creates a batch
func NewBatch() *batch {
	return &batch{
		batch:      &leveldb.Batch{},
		cachedData: make(map[string]batchEntry),
		mutBatch:   sync.RWMutex{},
	}
}

// Put inserts one entry - key, value pair - into the batch
func (b *batch) Put(key []byte, val []byte) error {
	if val == nil {
		val = []byte{}
	}
	b.mutBatch.Lock()
	b.batch.Put(key, val)
	b.cachedData[string(key)] = batchEntry{value: val}
	b.mutBatch.Unlock()
	return nil
}

// Delete deletes the entry for the provided key from the batch
func (b *batch) Delete(key []byte) error {
	b.mutBatch.Lock()
	b.batch.Delete(key)
	b.cachedData[string(key)] = batchEntry{removed: true}
	b.mutBatch.Unlock()
	return nil
}

// Reset clears the contents of the batch
func (b *batch) Reset() {
	b.mutBatch.Lock()
	b.batch.Reset()
	b.cachedData = make(map[string]batchEntry)
	b.mutBatch.Unlock()
}

// Get returns the value
func (b *batch) Get(key []byte) []byte {
	entry, _ := b.lookup(key)

	return entry.value
}

func (b *batch) lookup(key []byte) (batchEntry, bool) {
	b.mutBatch.RLock()
	defer b.mutBatch.RUnlock()

	entry, found := b.cachedData[string(key)]

	return entry, found
}

// IsInterfaceNil returns true if there is no value under the interface
func (b *batch) IsInterfaceNil() bool {
	return b == nil
}
