package leveldb

import (
	"errors"
	"sync/atomic"

	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/opt"
	lstorage "github.com/syndtr/goleveldb/leveldb/storage"
)

var ErrJournalWriteFailed = errors.New("journal write failed")

type JournalFaultStorage struct {
	lstorage.Storage
	failJournalWrites atomic.Bool
}

func NewJournalFaultStorage() *JournalFaultStorage {
	return &JournalFaultStorage{Storage: lstorage.NewMemStorage()}
}

func (s *JournalFaultStorage) FailJournalWrites(fail bool) {
	s.failJournalWrites.Store(fail)
}

func (s *JournalFaultStorage) Create(fd lstorage.FileDesc) (lstorage.Writer, error) {
	w, err := s.Storage.Create(fd)
	if err != nil || fd.Type != lstorage.TypeJournal {
		return w, err
	}

	return &journalFaultWriter{Writer: w, storage: s}, nil
}

type journalFaultWriter struct {
	lstorage.Writer
	storage *JournalFaultStorage
}

func (w *journalFaultWriter) Write(p []byte) (int, error) {
	if w.storage.failJournalWrites.Load() {
		return 0, ErrJournalWriteFailed
	}

	return w.Writer.Write(p)
}

func openLevelDBOverStorage(st lstorage.Storage) (*leveldb.DB, error) {
	return leveldb.Open(st, &opt.Options{BlockCacheCapacity: -1})
}

func NewDBOverStorage(st lstorage.Storage, path string, batchDelaySeconds int, maxBatchSize int) (*DB, error) {
	db, err := openLevelDBOverStorage(st)
	if err != nil {
		return nil, err
	}

	return newDBFromLevelDB(db, path, batchDelaySeconds, maxBatchSize), nil
}

func NewSerialDBOverStorage(st lstorage.Storage, path string, batchDelaySeconds int, maxBatchSize int) (*SerialDB, error) {
	db, err := openLevelDBOverStorage(st)
	if err != nil {
		return nil, err
	}

	return newSerialDBFromLevelDB(db, path, batchDelaySeconds, maxBatchSize, nil), nil
}
