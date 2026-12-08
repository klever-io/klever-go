package factory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/data/retriever"
	"github.com/klever-io/klever-go/eventNotifier/notifier"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/storage/leveldb"
	"github.com/klever-io/klever-go/storage/pathmanager"
	"github.com/klever-io/klever-go/storage/storageUnit"
	"github.com/klever-io/klever-go/storage/storagetest"
	"github.com/stretchr/testify/require"
)

const lastSourceEpoch = 4

// onDiskImportSourceConfig is importSourceConfig with every storer the import
// source is built from kept on disk (LevelDB) instead of in memory.
func onDiskImportSourceConfig() *config.Config {
	cfg := importSourceConfig(true)
	for _, storageConfig := range []*config.StorageConfig{
		&cfg.Storages.TxStorage,
		&cfg.Storages.BlocksStorage,
		&cfg.Storages.BootstrapStorage,
		&cfg.Storages.HdrNonceHashStorage,
		&cfg.Storages.HeartbeatStorage,
		&cfg.Storages.StatusMetricsStorage,
		&cfg.LogsAndEvents.TxLogsStorage,
	} {
		storageConfig.DB.Type = string(storageUnit.LvlDBSerial)
	}

	return cfg
}

func newSourcePathManager(t *testing.T, dbPath string) storage.PathManagerHandler {
	t.Helper()

	pathManager, err := pathmanager.NewPathManager(
		filepath.Join(dbPath, "Epoch_[E]", "[I]"),
		filepath.Join(dbPath, "Static", "[I]"),
		dbPath,
	)
	require.NoError(t, err)

	return pathManager
}

// blockKey is the key written to the block unit of epoch in the source
func blockKey(epoch uint32) []byte {
	return []byte("block-of-epoch-" + strings.Repeat("x", int(epoch)))
}

// writeImportSource builds the database an import-db run reads from, the way
// the node writes it: every storer on disk, Epoch_0..Epoch_lastSourceEpoch for
// each pruning unit, one block per epoch. It is closed when this returns.
func writeImportSource(t *testing.T, cfg *config.Config, dbPath string) {
	t.Helper()

	nodeConfig := *cfg
	nodeConfig.StoragePruning.CleanOldEpochsData = false
	nodeConfig.StoragePruning.NumEpochsToKeep = lastSourceEpoch + 1
	nodeConfig.StoragePruning.NumActivePersisters = lastSourceEpoch + 1

	nodeFactory, err := NewStorageServiceFactory(&nodeConfig, newSourcePathManager(t, dbPath), notifier.NewManualEpochStartNotifier(), lastSourceEpoch)
	require.NoError(t, err)
	store, err := nodeFactory.CreateForMeta()
	require.NoError(t, err)

	blockUnit := store.GetStorer(retriever.BlockUnit)
	for epoch := uint32(0); epoch <= lastSourceEpoch; epoch++ {
		require.NoError(t, blockUnit.PutInEpoch(blockKey(epoch), []byte("block"), epoch))
	}
	require.NoError(t, store.GetStorer(retriever.HdrNonceHashDataUnit).Put([]byte("nonce"), []byte("hash")))
	require.NoError(t, store.CloseAll())

	for epoch := 0; epoch <= lastSourceEpoch; epoch++ {
		_, err = os.Stat(newSourcePathManager(t, dbPath).PathForEpoch(uint32(epoch), cfg.Storages.BlocksStorage.DB.FilePath))
		require.NoError(t, err, "the source holds epoch %d", epoch)
	}
}

// The storage resolvers push the import source forward from its current
// epoch, first over epochs it holds and then past the last one. Opened by the import
// source factory, the source is read and nothing on disk changes: no Epoch_*
// directory appears, no file is created or rewritten, even when every storer
// is asked to destroy itself.
func TestImportSourceStore_EpochPushesAndDestroyLeaveTheSourceUnchanged(t *testing.T) {
	t.Parallel()

	cfg := onDiskImportSourceConfig()
	dbPath := t.TempDir()
	writeImportSource(t, cfg, dbPath)
	before := storagetest.SnapshotDir(t, dbPath)

	sourceNotifier := notifier.NewManualEpochStartNotifier()
	sourceFactory, err := NewImportSourceStorageServiceFactory(cfg, newSourcePathManager(t, dbPath), sourceNotifier, 0)
	require.NoError(t, err)
	store, err := sourceFactory.CreateForMeta()
	require.NoError(t, err)

	blockUnit := store.GetStorer(retriever.BlockUnit)
	for epoch := uint32(1); epoch <= lastSourceEpoch+3; epoch++ {
		sourceNotifier.NewEpoch(epoch)
	}

	got, err := blockUnit.GetFromEpoch(blockKey(lastSourceEpoch), lastSourceEpoch)
	require.NoError(t, err, "a block of an epoch the source holds is read")
	require.Equal(t, []byte("block"), got)
	got, err = store.GetStorer(retriever.HdrNonceHashDataUnit).Get([]byte("nonce"))
	require.NoError(t, err, "a static unit of the source is read")
	require.Equal(t, []byte("hash"), got)

	require.ErrorIs(t, blockUnit.Put([]byte("new"), []byte("block")), storage.ErrReadOnlyPersister)

	for _, unit := range []retriever.UnitType{
		retriever.TransactionUnit,
		retriever.BlockUnit,
		retriever.BootstrapUnit,
		retriever.TxLogsUnit,
		retriever.HdrNonceHashDataUnit,
		retriever.HeartbeatUnit,
		retriever.StatusMetricsUnit,
	} {
		require.Error(t, store.GetStorer(unit).DestroyUnit(), "destroying a storer of the import source is refused")
	}
	require.NoError(t, store.CloseAll())

	storagetest.RequireDirUnchanged(t, before, dbPath, "the import source changed on disk")
	_, err = os.Stat(filepath.Join(dbPath, "Epoch_5"))
	require.ErrorIs(t, err, os.ErrNotExist, "a push past the last epoch created an Epoch_* directory")
}

// A source without a unit (here the static heartbeat storage) is opened with
// an empty persister for it: nothing is created under the source.
func TestImportSourceStore_MissingUnitCreatesNothing(t *testing.T) {
	t.Parallel()

	cfg := onDiskImportSourceConfig()
	dbPath := t.TempDir()
	writeImportSource(t, cfg, dbPath)
	heartbeatPath := newSourcePathManager(t, dbPath).PathForStatic(cfg.Storages.HeartbeatStorage.DB.FilePath)
	require.NoError(t, os.RemoveAll(heartbeatPath))
	before := storagetest.SnapshotDir(t, dbPath)

	sourceFactory, err := NewImportSourceStorageServiceFactory(cfg, newSourcePathManager(t, dbPath), notifier.NewManualEpochStartNotifier(), lastSourceEpoch)
	require.NoError(t, err)
	store, err := sourceFactory.CreateForMeta()
	require.NoError(t, err)

	_, err = store.GetStorer(retriever.HeartbeatUnit).Get([]byte("any"))
	require.Error(t, err)
	require.NoError(t, store.CloseAll())

	storagetest.RequireDirUnchanged(t, before, dbPath, "opening a source without a unit created it")
}

// When a storer of the import source fails to open, the storers already
// opened are closed, not destroyed: every epoch they had stays on disk as it
// was, and their LevelDB locks are released.
func TestImportSourceStore_FailedOpenClosesTheStorersAlreadyOpened(t *testing.T) {
	t.Parallel()

	cfg := onDiskImportSourceConfig()
	dbPath := t.TempDir()
	writeImportSource(t, cfg, dbPath)
	pathManager := newSourcePathManager(t, dbPath)

	// TxLogs is the last pruning unit CreateForMeta opens: damage its newest epoch
	txLogsPath := pathManager.PathForEpoch(lastSourceEpoch, cfg.LogsAndEvents.TxLogsStorage.DB.FilePath)
	require.NoError(t, os.Remove(filepath.Join(txLogsPath, "CURRENT")))
	before := storagetest.SnapshotDir(t, dbPath)

	sourceFactory, err := NewImportSourceStorageServiceFactory(cfg, pathManager, notifier.NewManualEpochStartNotifier(), lastSourceEpoch)
	require.NoError(t, err)
	store, err := sourceFactory.CreateForMeta()
	require.Nil(t, store)
	require.Error(t, err)

	storagetest.RequireDirUnchanged(t, before, dbPath, "a failed open of the import source changed it")

	// a database still held open by the failed CreateForMeta could not be opened read-write
	for _, path := range []string{
		pathManager.PathForStatic(cfg.Storages.HdrNonceHashStorage.DB.FilePath),
		pathManager.PathForEpoch(lastSourceEpoch, cfg.Storages.BlocksStorage.DB.FilePath),
		pathManager.PathForEpoch(lastSourceEpoch-1, cfg.Storages.TxStorage.DB.FilePath),
		pathManager.PathForEpoch(lastSourceEpoch-1, cfg.LogsAndEvents.TxLogsStorage.DB.FilePath),
	} {
		db, errOpen := leveldb.NewSerialDB(path, 1, 1, 10)
		require.NoError(t, errOpen, "%s is still open after the failed CreateForMeta", path)
		require.NoError(t, db.Close())
	}
}

// The node's own storage keeps its cleanup: a failed CreateForMeta destroys the
// storers it had created, as it always did.
func TestNodeStore_FailedOpenStillDestroysTheStorersItCreated(t *testing.T) {
	t.Parallel()

	cfg := onDiskImportSourceConfig()
	dbPath := t.TempDir()
	pathManager := newSourcePathManager(t, dbPath)

	// a file where the TxLogs unit of the current epoch goes makes its open fail
	txLogsPath := pathManager.PathForEpoch(lastSourceEpoch, cfg.LogsAndEvents.TxLogsStorage.DB.FilePath)
	require.NoError(t, os.MkdirAll(filepath.Dir(txLogsPath), 0700))
	require.NoError(t, os.WriteFile(txLogsPath, []byte("not a database"), 0600))

	nodeFactory, err := NewStorageServiceFactory(cfg, pathManager, &mock.EpochStartNotifierStub{}, lastSourceEpoch)
	require.NoError(t, err)
	store, err := nodeFactory.CreateForMeta()
	require.Nil(t, store)
	require.Error(t, err)

	_, err = os.Stat(pathManager.PathForEpoch(lastSourceEpoch, cfg.Storages.BlocksStorage.DB.FilePath))
	require.ErrorIs(t, err, os.ErrNotExist, "the node's own storers are destroyed after a failed open")
}

func TestReadOnlyPersisterFactory_Create(t *testing.T) {
	t.Parallel()

	t.Run("empty path", func(t *testing.T) {
		t.Parallel()

		persister, err := NewReadOnlyPersisterFactory(config.DBConfig{Type: string(storageUnit.LvlDBSerial), MaxOpenFiles: 10}).Create("")
		require.Nil(t, persister)
		require.Error(t, err)
	})
	t.Run("unsupported type", func(t *testing.T) {
		t.Parallel()

		persister, err := NewReadOnlyPersisterFactory(config.DBConfig{Type: "unknown", MaxOpenFiles: 10}).Create(t.TempDir())
		require.Nil(t, persister)
		require.ErrorIs(t, err, storage.ErrNotSupportedDBType)
	})
	t.Run("nothing on disk gives an empty persister and creates nothing", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		path := filepath.Join(root, "Epoch_7", "BlockStorage")
		for _, dbType := range []storageUnit.DBType{storageUnit.LvlDB, storageUnit.LvlDBSerial} {
			persister, err := NewReadOnlyPersisterFactory(config.DBConfig{Type: string(dbType), MaxOpenFiles: 10}).Create(path)
			require.NoError(t, err)

			require.NoError(t, persister.Init())
			_, err = persister.Get([]byte("key"))
			require.ErrorIs(t, err, storage.ErrKeyNotFound)
			require.ErrorIs(t, persister.Has([]byte("key")), storage.ErrKeyNotFound)
			require.ErrorIs(t, persister.Put([]byte("key"), []byte("val")), storage.ErrReadOnlyPersister)
			require.ErrorIs(t, persister.Remove([]byte("key")), storage.ErrReadOnlyPersister)
			require.ErrorIs(t, persister.Destroy(), storage.ErrReadOnlyPersister)
			require.ErrorIs(t, persister.DestroyClosed(), storage.ErrReadOnlyPersister)
			persister.RangeKeys(func(_ []byte, _ []byte) bool {
				require.Fail(t, "an empty persister holds no keys")
				return false
			})
			require.NoError(t, persister.Close())
		}

		entries, err := os.ReadDir(root)
		require.NoError(t, err)
		require.Empty(t, entries, "the read-only factory created a directory")
	})
	t.Run("a database on disk is opened read-only", func(t *testing.T) {
		t.Parallel()

		path := t.TempDir()
		db, err := leveldb.NewSerialDB(path, 1, 1, 10)
		require.NoError(t, err)
		require.NoError(t, db.Put([]byte("key"), []byte("val")))
		require.NoError(t, db.Close())

		persister, err := NewReadOnlyPersisterFactory(config.DBConfig{Type: string(storageUnit.LvlDB), MaxOpenFiles: 10}).Create(path)
		require.NoError(t, err)
		require.IsType(t, &leveldb.ReadOnlyDB{}, persister)
		got, err := persister.Get([]byte("key"))
		require.NoError(t, err)
		require.Equal(t, []byte("val"), got)
		require.NoError(t, persister.Close())
	})
	t.Run("memory database for tests", func(t *testing.T) {
		t.Parallel()

		persister, err := NewReadOnlyPersisterFactory(config.DBConfig{Type: string(storageUnit.MemoryDB)}).Create("any")
		require.NoError(t, err)
		require.NotNil(t, persister)
	})
}

// An epoch of the source past the start epoch that is on disk but cannot be opened read-only, when
// the storage resolvers push the source to it, makes a lookup that misses report it: the import
// stops as failed instead of ending as complete with the epochs after it never read.
func TestImportSourceStore_UnreadableEpochPastTheStartIsReportedByMisses(t *testing.T) {
	t.Parallel()

	cfg := onDiskImportSourceConfig()
	dbPath := t.TempDir()
	writeImportSource(t, cfg, dbPath)
	pathManager := newSourcePathManager(t, dbPath)
	damagedEpoch := uint32(lastSourceEpoch - 1)
	damagedPath := pathManager.PathForEpoch(damagedEpoch, cfg.Storages.BlocksStorage.DB.FilePath)
	require.NoError(t, os.Remove(filepath.Join(damagedPath, "CURRENT")))
	before := storagetest.SnapshotDir(t, dbPath)

	sourceNotifier := notifier.NewManualEpochStartNotifier()
	sourceFactory, err := NewImportSourceStorageServiceFactory(cfg, pathManager, sourceNotifier, 0)
	require.NoError(t, err)
	store, err := sourceFactory.CreateForMeta()
	require.NoError(t, err, "the start epoch window is readable")

	for epoch := uint32(1); epoch <= lastSourceEpoch; epoch++ {
		sourceNotifier.NewEpoch(epoch)
	}

	blockUnit := store.GetStorer(retriever.BlockUnit)
	_, err = blockUnit.SearchFirst(blockKey(damagedEpoch))
	require.ErrorIs(t, err, storage.ErrImportSourceUnreadable)
	require.ErrorContains(t, err, damagedPath)
	got, err := blockUnit.SearchFirst(blockKey(lastSourceEpoch))
	require.NoError(t, err, "an epoch after the damaged one is still read")
	require.Equal(t, []byte("block"), got)
	require.NoError(t, store.CloseAll())

	storagetest.RequireDirUnchanged(t, before, dbPath, "a failed epoch open changed the import source")
}
