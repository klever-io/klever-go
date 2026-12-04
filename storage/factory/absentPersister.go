package factory

import "github.com/klever-io/klever-go/storage"

var _ storage.Persister = (*absentPersister)(nil)

// absentPersister stands for a database the import source does not have on
// disk, such as an epoch past the last one it holds. It holds no keys, and it
// refuses every write and destroy, so pushing a read-only storer to an epoch
// the source never had creates nothing on disk.
type absentPersister struct {
}

// Put is refused: the database does not exist and is never created
func (ap *absentPersister) Put(_, _ []byte) error {
	return storage.ErrReadOnlyPersister
}

// Get finds nothing
func (ap *absentPersister) Get(_ []byte) ([]byte, error) {
	return nil, storage.ErrKeyNotFound
}

// Has finds nothing
func (ap *absentPersister) Has(_ []byte) error {
	return storage.ErrKeyNotFound
}

// Init does nothing
func (ap *absentPersister) Init() error {
	return nil
}

// Close does nothing
func (ap *absentPersister) Close() error {
	return nil
}

// Remove is refused: the database does not exist and is never created
func (ap *absentPersister) Remove(_ []byte) error {
	return storage.ErrReadOnlyPersister
}

// Destroy is refused: there is nothing to destroy and nothing may be removed
func (ap *absentPersister) Destroy() error {
	return storage.ErrReadOnlyPersister
}

// DestroyClosed is refused: there is nothing to destroy and nothing may be removed
func (ap *absentPersister) DestroyClosed() error {
	return storage.ErrReadOnlyPersister
}

// RangeKeys visits nothing
func (ap *absentPersister) RangeKeys(_ func(key []byte, val []byte) bool) {
	// the database does not exist on disk, so there is no key to visit
}

// IsInterfaceNil returns true if there is no value under the interface
func (ap *absentPersister) IsInterfaceNil() bool {
	return ap == nil
}
