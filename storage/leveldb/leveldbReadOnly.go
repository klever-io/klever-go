package leveldb

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/klever-io/klever-go/storage"
	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/opt"
	lvlstorage "github.com/syndtr/goleveldb/leveldb/storage"
)

var _ storage.Persister = (*ReadOnlyDB)(nil)

const (
	currentFileName = "CURRENT"
	lockFileName    = "LOCK"

	// readOnlyPathErrFormat adds the path of the database to an error: the error, then the path
	readOnlyPathErrFormat = "%w for read-only path %s"

	// readOnlyStrict refuses a damaged journal record or manifest edit instead of letting goleveldb
	// skip it while the journal is replayed in memory: skipping it would expose an incomplete source
	// as if it were whole. A torn last journal record is removed before goleveldb replays the journal
	// (see tornJournalStorage), so the replay stays strict about every record before it.
	readOnlyStrict = opt.DefaultStrict | opt.StrictManifest | opt.StrictJournal
)

// ReadOnlyDB is a LevelDB persister that only reads an existing database. It
// never creates the directory, never takes a write lock, never writes the LOG,
// CURRENT or MANIFEST files, never compacts and never recovers a corrupted
// database: what is on disk before it is opened is what is on disk after it is
// closed. Every write and every destroy is refused with storage.ErrReadOnlyPersister.
type ReadOnlyDB struct {
	*baseLevelDb
	path string
	stor lvlstorage.Storage
}

// NewReadOnlyDB opens the LevelDB database at path read-only. The directory and
// the database in it must already exist.
func NewReadOnlyDB(path string, maxOpenFiles int) (*ReadOnlyDB, error) {
	if maxOpenFiles < 1 {
		return nil, storage.ErrInvalidNumOpenFiles
	}

	err := checkExistingLevelDB(path)
	if err != nil {
		return nil, err
	}

	options := &opt.Options{
		// disable internal cache
		BlockCacheCapacity:     -1,
		OpenFilesCacheCapacity: maxOpenFiles,
		ReadOnly:               true,
		ErrorIfMissing:         true,
		Strict:                 readOnlyStrict,
	}

	db, stor, err := openLevelDBReadOnly(path, options)
	if err != nil {
		return nil, fmt.Errorf(readOnlyPathErrFormat, err, path)
	}

	return &ReadOnlyDB{
		baseLevelDb: &baseLevelDb{db: db},
		path:        path,
		stor:        stor,
	}, nil
}

// checkExistingLevelDB refuses a path that is not a LevelDB database already on
// disk. goleveldb opens the LOCK file even in read-only mode and creates it
// when it is missing, so a database without it is refused here rather than
// written to.
func checkExistingLevelDB(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf(readOnlyPathErrFormat, err, path)
	}
	if !info.IsDir() {
		return fmt.Errorf("read-only path %s is not a directory", path)
	}

	for _, name := range []string{currentFileName, lockFileName} {
		_, err = os.Stat(filepath.Join(path, name))
		if err != nil {
			return fmt.Errorf("%w: read-only path %s holds no LevelDB database (%s)", err, path, name)
		}
	}

	return nil
}

// openLevelDBReadOnly retries a busy database like openLevelDB does, but never
// falls back to leveldb.RecoverFile: a recovery rewrites the MANIFEST. It returns
// the storage under the database, which the caller closes after the database.
func openLevelDBReadOnly(path string, options *opt.Options) (*leveldb.DB, lvlstorage.Storage, error) {
	retries := 0
	for {
		db, stor, err := openReadOnlyStorage(path, options)
		if err == nil {
			return db, stor, nil
		}
		if err.Error() != resourceUnavailable {
			return nil, nil, err
		}

		log.Debug("error opening read-only DB",
			"error", err,
			"path", path,
			"retry", retries,
		)

		time.Sleep(timeBetweenRetries)
		retries++
		if retries > maxRetries {
			return nil, nil, fmt.Errorf("%w, retried %d number of times", err, maxRetries)
		}
	}
}

// openReadOnlyStorage opens the database like leveldb.OpenFile does, through a storage that drops a
// torn last journal record before goleveldb replays it
func openReadOnlyStorage(path string, options *opt.Options) (*leveldb.DB, lvlstorage.Storage, error) {
	stor, err := lvlstorage.OpenFile(path, true)
	if err != nil {
		return nil, nil, err
	}

	db, err := leveldb.Open(&tornJournalStorage{Storage: stor, path: path}, options)
	if err != nil {
		_ = stor.Close()
		return nil, nil, err
	}

	return db, stor, nil
}

// Put is refused: the database is read-only
func (s *ReadOnlyDB) Put(_, _ []byte) error {
	return storage.ErrReadOnlyPersister
}

// Get returns the value associated to the key
func (s *ReadOnlyDB) Get(key []byte) ([]byte, error) {
	data, err := s.db.Get(key, nil)
	if errors.Is(err, leveldb.ErrNotFound) {
		return nil, storage.ErrKeyNotFound
	}
	if err != nil {
		return nil, s.readFailure(err)
	}

	return data, nil
}

// readFailure marks a read that failed on an open source database, for example on a table the
// manifest names but that is missing, so the import stops as failed instead of treating it as a miss
func (s *ReadOnlyDB) readFailure(err error) error {
	return fmt.Errorf("%w: read from %s failed after it opened: %w", storage.ErrImportSourceUnreadable, s.path, err)
}

// Has returns nil if the given key is present in the database
func (s *ReadOnlyDB) Has(key []byte) error {
	has, err := s.db.Has(key, nil)
	if err != nil {
		return s.readFailure(err)
	}
	if has {
		return nil
	}

	return storage.ErrKeyNotFound
}

// Init does nothing: the database is opened by the constructor
func (s *ReadOnlyDB) Init() error {
	return nil
}

// Close releases the database files and the shared lock
func (s *ReadOnlyDB) Close() error {
	err := s.db.Close()
	errStor := s.stor.Close()
	if err != nil {
		return err
	}

	return errStor
}

// Remove is refused: the database is read-only
func (s *ReadOnlyDB) Remove(_ []byte) error {
	return storage.ErrReadOnlyPersister
}

// Destroy is refused and leaves the database open: the database is read-only
func (s *ReadOnlyDB) Destroy() error {
	return storage.ErrReadOnlyPersister
}

// DestroyClosed is refused: the database is read-only
func (s *ReadOnlyDB) DestroyClosed() error {
	return storage.ErrReadOnlyPersister
}

// IsInterfaceNil returns true if there is no value under the interface
func (s *ReadOnlyDB) IsInterfaceNil() bool {
	return s == nil
}
