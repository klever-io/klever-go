package factory

import (
	"errors"
	"fmt"
	"os"

	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/storage/leveldb"
	"github.com/klever-io/klever-go/storage/memorydb"
	"github.com/klever-io/klever-go/storage/storageUnit"
)

// ReadOnlyPersisterFactory opens the databases of the import source without
// writing to them. A database on disk is opened read-only; a path with nothing
// on it gets a persister that holds no keys and is never written, so no
// directory or file is ever created under the source.
type ReadOnlyPersisterFactory struct {
	dbType       string
	maxOpenFiles int
}

// NewReadOnlyPersisterFactory returns a persister factory that only reads what is on disk
func NewReadOnlyPersisterFactory(config config.DBConfig) *ReadOnlyPersisterFactory {
	return &ReadOnlyPersisterFactory{
		dbType:       config.Type,
		maxOpenFiles: config.MaxOpenFiles,
	}
}

// Create opens the database at path read-only, or returns an empty persister
// when nothing is on disk at path
func (rpf *ReadOnlyPersisterFactory) Create(path string) (storage.Persister, error) {
	if len(path) == 0 {
		return nil, errors.New("invalid file path")
	}

	switch storageUnit.DBType(rpf.dbType) {
	case storageUnit.LvlDB, storageUnit.LvlDBSerial:
		return openReadOnlyLevelDB(path, rpf.maxOpenFiles)
	case storageUnit.MemoryDB:
		return memorydb.New(), nil
	default:
		return nil, storage.ErrNotSupportedDBType
	}
}

func openReadOnlyLevelDB(path string, maxOpenFiles int) (storage.Persister, error) {
	if maxOpenFiles < 1 {
		// a config mistake, not a source that cannot be read
		return nil, storage.ErrInvalidNumOpenFiles
	}

	_, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		log.Debug("read-only persister: nothing on disk, using an empty persister", "path", path)
		return &absentPersister{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: check of %s failed: %w", storage.ErrImportSourceUnreadable, path, err)
	}

	db, err := leveldb.NewReadOnlyDB(path, maxOpenFiles)
	if err != nil {
		return nil, fmt.Errorf("%w: read-only open of %s failed: %w", storage.ErrImportSourceUnreadable, path, err)
	}

	return db, nil
}

// CreateDisabled returns a new disabled persister
func (rpf *ReadOnlyPersisterFactory) CreateDisabled() storage.Persister {
	return &disabledPersister{}
}

// IsInterfaceNil returns true if there is no value under the interface
func (rpf *ReadOnlyPersisterFactory) IsInterfaceNil() bool {
	return rpf == nil
}
