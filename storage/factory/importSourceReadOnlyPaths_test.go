package factory

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/data/retriever"
	"github.com/klever-io/klever-go/eventNotifier/notifier"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/storage/leveldb"
	"github.com/klever-io/klever-go/storage/storageUnit"
	"github.com/klever-io/klever-go/storage/storagetest"
	"github.com/stretchr/testify/require"
)

func TestNewImportSourceStorageServiceFactory_RefusesWhatTheNodeFactoryRefuses(t *testing.T) {
	t.Parallel()

	psf, err := NewImportSourceStorageServiceFactory(importSourceConfig(true), nil, notifier.NewManualEpochStartNotifier(), 0)
	require.Nil(t, psf)
	require.ErrorIs(t, err, common.ErrNilPathManager)
}

// With lookup extensions on, the import source also opens their storers
// read-only: a source written without them gets empty persisters and nothing
// is created under it.
func TestImportSourceStore_LookupExtensionsCreateNothing(t *testing.T) {
	t.Parallel()

	cfg := onDiskImportSourceConfig()
	// With lookup extensions on, the blocks-metadata storer replaces the block
	// storer under BlockUnit, so CloseAll never closes the block storer
	// (KLC-3120) and its LOCK stays open. t.TempDir's cleanup fails on that on
	// Windows, so the directory is removed best-effort instead.
	dbPath, err := os.MkdirTemp("", "import-source-lookup")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dbPath) })
	writeImportSource(t, cfg, dbPath)
	before := storagetest.SnapshotDir(t, dbPath)

	lookupStorage := func(filePath string) config.StorageConfig {
		storageConfig := cfg.Storages.HdrNonceHashStorage
		storageConfig.DB.FilePath = filePath
		return storageConfig
	}
	cfg.DbLookupExtensions = config.DbLookupExtensionsConfig{
		Enabled:                  true,
		BlocksMetadataStorage:    lookupStorage("BlocksMetadata"),
		BlockHashByTxHashStorage: lookupStorage("BlockHashByTxHash"),
		EpochByHashStorage:       lookupStorage("EpochByHash"),
	}

	sourceFactory, err := NewImportSourceStorageServiceFactory(cfg, newSourcePathManager(t, dbPath), notifier.NewManualEpochStartNotifier(), lastSourceEpoch)
	require.NoError(t, err)
	store, err := sourceFactory.CreateForMeta()
	require.NoError(t, err)

	for _, unit := range []retriever.UnitType{retriever.BlockHashByTxHashUnit, retriever.EpochByHashUnit} {
		_, err = store.GetStorer(unit).Get([]byte("any"))
		require.Error(t, err, "a lookup unit the source does not have holds no keys")
	}
	require.NoError(t, store.CloseAll())

	storagetest.RequireDirUnchanged(t, before, dbPath, "the lookup extensions created something in the import source")
}

func readOnlyStorageServiceFactory(t *testing.T) *StorageServiceFactory {
	t.Helper()

	psf, err := NewImportSourceStorageServiceFactory(onDiskImportSourceConfig(), newSourcePathManager(t, t.TempDir()), notifier.NewManualEpochStartNotifier(), 0)
	require.NoError(t, err)

	return psf
}

func TestImportSourceStore_StaticUnit(t *testing.T) {
	t.Parallel()

	cacheConf := storageUnit.CacheConfig{Type: storageUnit.LRUCache, Capacity: 10, Shards: 1}
	bloomConf := storageUnit.BloomConfig{Size: 2048, HashFunc: []storageUnit.HasherType{storageUnit.Keccak}}

	t.Run("a database on disk is opened read-only with its bloom filter", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "Static", "MetaHdrHashNonce")
		db, err := leveldb.NewSerialDB(path, 1, 1, 10)
		require.NoError(t, err)
		require.NoError(t, db.Put([]byte("nonce"), []byte("hash")))
		require.NoError(t, db.Close())

		unit, err := readOnlyStorageServiceFactory(t).createStaticStorageUnit(
			cacheConf,
			storageUnit.DBConfig{FilePath: path, Type: storageUnit.LvlDBSerial, MaxOpenFiles: 10},
			bloomConf,
		)
		require.NoError(t, err)
		require.ErrorIs(t, unit.Put([]byte("new"), []byte("hash")), storage.ErrReadOnlyPersister)
		require.NoError(t, unit.Close())
	})
	t.Run("an unsupported database type is refused", func(t *testing.T) {
		t.Parallel()

		unit, err := readOnlyStorageServiceFactory(t).createStaticStorageUnit(
			cacheConf,
			storageUnit.DBConfig{FilePath: t.TempDir(), Type: "unknown", MaxOpenFiles: 10},
			storageUnit.BloomConfig{},
		)
		require.Nil(t, unit)
		require.ErrorIs(t, err, storage.ErrNotSupportedDBType)
	})
	t.Run("an invalid cache is refused", func(t *testing.T) {
		t.Parallel()

		unit, err := readOnlyStorageServiceFactory(t).createStaticStorageUnit(
			storageUnit.CacheConfig{Type: "unknown"},
			storageUnit.DBConfig{FilePath: filepath.Join(t.TempDir(), "missing"), Type: storageUnit.LvlDBSerial, MaxOpenFiles: 10},
			storageUnit.BloomConfig{},
		)
		require.Nil(t, unit)
		require.Error(t, err)
	})
	t.Run("an invalid bloom filter is refused", func(t *testing.T) {
		t.Parallel()

		unit, err := readOnlyStorageServiceFactory(t).createStaticStorageUnit(
			cacheConf,
			storageUnit.DBConfig{FilePath: filepath.Join(t.TempDir(), "missing"), Type: storageUnit.LvlDBSerial, MaxOpenFiles: 10},
			storageUnit.BloomConfig{Size: 2048, HashFunc: []storageUnit.HasherType{"not a hasher"}},
		)
		require.Nil(t, unit)
		require.Error(t, err)
	})
}

func TestReadOnlyPersisterFactory_Helpers(t *testing.T) {
	t.Parallel()

	rpf := NewReadOnlyPersisterFactory(config.DBConfig{Type: string(storageUnit.LvlDBSerial), MaxOpenFiles: 10})
	require.False(t, rpf.IsInterfaceNil())
	require.NotNil(t, rpf.CreateDisabled())

	var nilFactory *ReadOnlyPersisterFactory
	require.True(t, nilFactory.IsInterfaceNil())
	var nilAbsent *absentPersister
	require.True(t, nilAbsent.IsInterfaceNil())
}
