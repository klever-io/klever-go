package factory

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/partitioning"
	"github.com/klever-io/klever-go/data/endProcess"
	"github.com/klever-io/klever-go/data/retriever"
	"github.com/klever-io/klever-go/data/retriever/storageResolvers"
	"github.com/klever-io/klever-go/eventNotifier/notifier"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/storage/leveldb"
	"github.com/klever-io/klever-go/storage/pathmanager"
	"github.com/klever-io/klever-go/storage/storageUnit"
	"github.com/klever-io/klever-go/storage/storagetest"
	"github.com/stretchr/testify/require"
	goleveldb "github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/util"
)

func newStorageServiceFactoryForPruning(t *testing.T, cleanOldEpochsData bool) *StorageServiceFactory {
	t.Helper()

	cfg := &config.Config{
		StoragePruning: config.StoragePruningConfig{
			Enabled:             true,
			CleanOldEpochsData:  cleanOldEpochsData,
			NumEpochsToKeep:     minimumNumberOfEpochsToKeep,
			NumActivePersisters: minimumNumberOfActivePersisters,
		},
	}

	psf, err := NewStorageServiceFactory(cfg, &mock.PathManagerStub{}, &mock.EpochStartNotifierStub{}, 0)
	require.NoError(t, err)

	return psf
}

// The pruning storers and the old-database cleaner read CleanOldEpochsData
// when they are built, so the config handed to the factory is what decides
// whether old epoch databases are ever deleted.
func TestStorageServiceFactory_CleanOldEpochsDataOffBuildsStorersThatKeepOldEpochs(t *testing.T) {
	t.Parallel()

	psf := newStorageServiceFactoryForPruning(t, false)

	args := psf.createPruningStorerArgs(config.StorageConfig{})
	require.False(t, args.CleanOldEpochsData)
	require.False(t, psf.oldDataCleanerProvider.ShouldClean())

	// With cleaning off no old-database cleaner is created, so a nil store is never touched.
	require.NoError(t, psf.initOldDatabasesCleaningIfNeeded(nil))
}

func TestStorageServiceFactory_CleanOldEpochsDataOnBuildsStorersThatClean(t *testing.T) {
	t.Parallel()

	psf := newStorageServiceFactoryForPruning(t, true)

	args := psf.createPruningStorerArgs(config.StorageConfig{})
	require.True(t, args.CleanOldEpochsData)
	require.True(t, psf.oldDataCleanerProvider.ShouldClean())
}

func importSourceConfig(cleanOldEpochsData bool) *config.Config {
	cfg := mock.GetGeneralConfig()
	cfg.StoragePruning = config.StoragePruningConfig{
		Enabled:             true,
		CleanOldEpochsData:  cleanOldEpochsData,
		NumEpochsToKeep:     3,
		NumActivePersisters: 3,
	}

	return &cfg
}

func oldestEpochOf(t *testing.T, store retriever.StorageService) uint32 {
	t.Helper()

	oldest, err := store.GetStorer(retriever.BlockUnit).GetOldestEpoch()
	require.NoError(t, err)

	return oldest
}

func TestNewImportSourceStorageServiceFactory_BuildsStorersWithCleaningOffAndLeavesTheConfigAlone(t *testing.T) {
	t.Parallel()

	cfg := importSourceConfig(true)

	psf, err := NewImportSourceStorageServiceFactory(cfg, &mock.PathManagerStub{}, &mock.EpochStartNotifierStub{}, 0)
	require.NoError(t, err)

	args := psf.createPruningStorerArgs(config.StorageConfig{})
	require.False(t, args.CleanOldEpochsData)
	require.False(t, psf.oldDataCleanerProvider.ShouldClean())
	require.True(t, cfg.StoragePruning.CleanOldEpochsData, "the node's own config keeps its pruning")
}

func TestNewImportSourceStorageServiceFactory_ValidatesTheConfigAsConfigured(t *testing.T) {
	t.Parallel()

	cfg := importSourceConfig(true)
	cfg.StoragePruning.NumEpochsToKeep = minimumNumberOfEpochsToKeep - 1

	psf, err := NewImportSourceStorageServiceFactory(cfg, &mock.PathManagerStub{}, &mock.EpochStartNotifierStub{}, 0)
	require.Nil(t, psf)
	require.Equal(t, common.ErrInvalidNumberOfEpochsToSave, err)

	psf, err = NewImportSourceStorageServiceFactory(nil, &mock.PathManagerStub{}, &mock.EpochStartNotifierStub{}, 0)
	require.Nil(t, psf)
	require.Equal(t, common.ErrNilConfig, err)
}

// Pushing the manual notifier past the current epoch is what the storage
// resolvers do to the import source. With the node's factory and cleaning on
// the oldest kept epoch moves (the older ones are destroyed); with the import
// source factory it stays put.
func TestNewImportSourceStorageServiceFactory_EpochPushesNeverMoveTheOldestEpoch(t *testing.T) {
	t.Parallel()

	const currentEpoch = 5

	cfg := importSourceConfig(true)

	nodeNotifier := notifier.NewManualEpochStartNotifier()
	nodeFactory, err := NewStorageServiceFactory(cfg, &mock.PathManagerStub{}, nodeNotifier, currentEpoch)
	require.NoError(t, err)
	nodeStore, err := nodeFactory.CreateForMeta()
	require.NoError(t, err)
	defer func() { _ = nodeStore.CloseAll() }()

	sourceNotifier := notifier.NewManualEpochStartNotifier()
	sourceFactory, err := NewImportSourceStorageServiceFactory(cfg, &mock.PathManagerStub{}, sourceNotifier, currentEpoch)
	require.NoError(t, err)
	sourceStore, err := sourceFactory.CreateForMeta()
	require.NoError(t, err)
	defer func() { _ = sourceStore.CloseAll() }()

	oldestKept := uint32(currentEpoch - 3 + 1)
	require.Equal(t, oldestKept, oldestEpochOf(t, nodeStore))
	require.Equal(t, oldestKept, oldestEpochOf(t, sourceStore))

	for epoch := uint32(currentEpoch + 1); epoch <= currentEpoch+3; epoch++ {
		nodeNotifier.NewEpoch(epoch)
		sourceNotifier.NewEpoch(epoch)
	}

	require.Greater(t, oldestEpochOf(t, nodeStore), oldestKept, "the node's own storers prune as configured")
	require.Equal(t, oldestKept, oldestEpochOf(t, sourceStore), "the import source is never pruned")
}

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

	// TxLogs is the last pruning unit CreateForMeta opens: damage the second epoch it opens, so it
	// fails part-way with its newest epoch already open
	txLogsPath := pathManager.PathForEpoch(lastSourceEpoch-1, cfg.LogsAndEvents.TxLogsStorage.DB.FilePath)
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
		pathManager.PathForEpoch(lastSourceEpoch, cfg.LogsAndEvents.TxLogsStorage.DB.FilePath),
	} {
		db, errOpen := leveldb.NewSerialDB(path, 1, 1, 10)
		require.NoError(t, errOpen, "%s is still open after the failed CreateForMeta", path)
		require.NoError(t, db.Close())
	}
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
	require.ErrorContains(t, err, "read-only open of")
	got, err := blockUnit.SearchFirst(blockKey(lastSourceEpoch))
	require.NoError(t, err, "an epoch after the damaged one is still read")
	require.Equal(t, []byte("block"), got)
	require.NoError(t, store.CloseAll())

	storagetest.RequireDirUnchanged(t, before, dbPath, "a failed epoch open changed the import source")
}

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
	dbPath := t.TempDir()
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

// A source epoch whose table file is missing opens, since a read-only open does not check the tables
// the manifest names. The header lookup that needs the table then ends the import as failed, not as
// complete, and the source stays as it was.
func TestImportSourceStore_FailedReadAfterOpenEndsTheImportAsFailed(t *testing.T) {
	t.Parallel()

	cfg := onDiskImportSourceConfig()
	dbPath := t.TempDir()
	writeImportSource(t, cfg, dbPath)
	pathManager := newSourcePathManager(t, dbPath)
	damagedEpoch := uint32(lastSourceEpoch - 2)
	damagedPath := pathManager.PathForEpoch(damagedEpoch, cfg.Storages.BlocksStorage.DB.FilePath)
	compacted, err := goleveldb.OpenFile(damagedPath, nil)
	require.NoError(t, err)
	require.NoError(t, compacted.CompactRange(util.Range{}))
	require.NoError(t, compacted.Close())
	tables, err := filepath.Glob(filepath.Join(damagedPath, "*.ldb"))
	require.NoError(t, err)
	require.NotEmpty(t, tables)
	for _, table := range tables {
		require.NoError(t, os.Remove(table))
	}
	before := storagetest.SnapshotDir(t, dbPath)

	sourceNotifier := notifier.NewManualEpochStartNotifier()
	sourceFactory, err := NewImportSourceStorageServiceFactory(cfg, pathManager, sourceNotifier, damagedEpoch)
	require.NoError(t, err)
	store, err := sourceFactory.CreateForMeta()
	require.NoError(t, err, "a missing table is not seen by the read-only open")

	marshalizer := &mock.MarshalizerMock{}
	dataPacker, err := partitioning.NewSimpleDataPacker(marshalizer)
	require.NoError(t, err)
	chanClose := make(chan endProcess.ArgEndProcess, 1)
	hdrResolver, err := storageResolvers.NewHeaderResolver(storageResolvers.ArgHeaderResolver{
		Messenger:                &mock.MessageHandlerStub{},
		NonceConverter:           &mock.Uint64ByteSliceConverterMock{},
		HdrStorage:               store.GetStorer(retriever.BlockUnit),
		HeadersNoncesStorage:     store.GetStorer(retriever.HdrNonceHashDataUnit),
		TxStorage:                store.GetStorer(retriever.TransactionUnit),
		Marshalizer:              marshalizer,
		ManualEpochStartNotifier: sourceNotifier,
		ChanGracefullyClose:      chanClose,
		DataPacker:               dataPacker,
	})
	require.NoError(t, err)

	err = hdrResolver.RequestDataFromHash(blockKey(damagedEpoch), damagedEpoch)
	require.ErrorIs(t, err, storage.ErrImportSourceUnreadable)
	select {
	case argClose := <-chanClose:
		require.Equal(t, core.ImportFailed, argClose.Reason)
		require.Contains(t, argClose.Description, damagedPath)
		require.Contains(t, argClose.Description, "failed after it opened", "the operator is told the read failed, not the open")
		require.NotContains(t, argClose.Description, "open of")
	case <-time.After(5 * time.Second):
		require.Fail(t, "the import was not ended")
	}
	require.NoError(t, store.CloseAll())

	storagetest.RequireDirUnchanged(t, before, dbPath, "a failed read changed the import source")
}

func onDiskStorageConfig(filePath string) config.StorageConfig {
	return config.StorageConfig{
		Cache: config.CacheConfig{Name: filePath, Type: string(storageUnit.LRUCache), Capacity: 100, Shards: 1},
		DB: config.DBConfig{
			FilePath:          filePath,
			Type:              string(storageUnit.LvlDBSerial),
			BatchDelaySeconds: 2,
			MaxBatchSize:      100,
			MaxOpenFiles:      10,
		},
	}
}

func onDiskMetaStorageConfig(lookupExtensions bool) *config.Config {
	cfg := mock.GetGeneralConfig()
	cfg.StoragePruning = config.StoragePruningConfig{
		Enabled:             true,
		NumEpochsToKeep:     minimumNumberOfEpochsToKeep,
		NumActivePersisters: minimumNumberOfActivePersisters,
	}
	cfg.Storages.BlocksStorage = onDiskStorageConfig("Blocks")
	cfg.DbLookupExtensions = config.DbLookupExtensionsConfig{
		Enabled:                  lookupExtensions,
		BlocksMetadataStorage:    onDiskStorageConfig("BlocksMetadata"),
		BlockHashByTxHashStorage: onDiskStorageConfig("BlockHashByTxHash"),
		EpochByHashStorage:       onDiskStorageConfig("EpochByHash"),
	}

	return &cfg
}

func createOnDiskMetaStore(t *testing.T, dbPath string, cfg *config.Config) (retriever.StorageService, error) {
	t.Helper()

	pathManager, err := pathmanager.NewPathManager(
		filepath.Join(dbPath, "Epoch_"+core.PathEpochPlaceholder, core.PathIdentifierPlaceholder),
		filepath.Join(dbPath, "Static", core.PathIdentifierPlaceholder),
		dbPath,
	)
	require.NoError(t, err)

	psf, err := NewStorageServiceFactory(cfg, pathManager, &mock.EpochStartNotifierStub{}, 0)
	require.NoError(t, err)

	return psf.CreateForMeta()
}

func TestStorageServiceFactory_LookupExtensionsKeepTheBlockStorerUnderBlockUnit(t *testing.T) {
	t.Parallel()

	dbPath := t.TempDir()
	cfg := onDiskMetaStorageConfig(true)

	store, err := createOnDiskMetaStore(t, dbPath, cfg)
	require.NoError(t, err)

	blockStorer := store.GetStorer(retriever.BlockUnit)
	blocksMetadataStorer := store.GetStorer(retriever.BlocksMetadataUnit)
	require.NotNil(t, blockStorer)
	require.NotNil(t, blocksMetadataStorer)
	require.NotSame(t, blockStorer, blocksMetadataStorer)

	require.NoError(t, blockStorer.Put([]byte("blockHash"), []byte("block")))
	_, err = blocksMetadataStorer.Get([]byte("blockHash"))
	require.Error(t, err, "the block is not written to the blocks-metadata storer")
	require.NoError(t, store.CloseAll())

	cfg.DbLookupExtensions.Enabled = false
	store, err = createOnDiskMetaStore(t, dbPath, cfg)
	require.NoError(t, err)
	defer func() { _ = store.CloseAll() }()

	block, err := store.GetStorer(retriever.BlockUnit).Get([]byte("blockHash"))
	require.NoError(t, err)
	require.Equal(t, []byte("block"), block)
}

func TestStorageServiceFactory_CloseAllClosesTheBlockAndBlocksMetadataStorers(t *testing.T) {
	t.Parallel()

	dbPath := t.TempDir()
	cfg := onDiskMetaStorageConfig(true)

	store, err := createOnDiskMetaStore(t, dbPath, cfg)
	require.NoError(t, err)
	require.NoError(t, store.CloseAll())

	store, err = createOnDiskMetaStore(t, dbPath, cfg)
	require.NoError(t, err, "a storer left open keeps its database locked")
	require.NoError(t, store.CloseAll())
}

func TestStorageServiceFactory_FailedCreateForMetaKeepsTheStoredData(t *testing.T) {
	t.Parallel()

	dbPath := t.TempDir()
	cfg := onDiskMetaStorageConfig(false)
	cfg.Storages.HdrNonceHashStorage = onDiskStorageConfig("HdrNonceHash")

	store, err := createOnDiskMetaStore(t, dbPath, cfg)
	require.NoError(t, err)
	require.NoError(t, store.GetStorer(retriever.BlockUnit).Put([]byte("blockHash"), []byte("block")))
	require.NoError(t, store.GetStorer(retriever.HdrNonceHashDataUnit).Put([]byte("nonce"), []byte("blockHash")))
	require.NoError(t, store.CloseAll())

	cfg.DbLookupExtensions.Enabled = true
	cfg.DbLookupExtensions.BlocksMetadataStorage.DB = config.DBConfig{}
	failedStore, err := createOnDiskMetaStore(t, dbPath, cfg)
	require.ErrorIs(t, err, storage.ErrNotSupportedDBType)
	require.Nil(t, failedStore)

	cfg.DbLookupExtensions.Enabled = false
	store, err = createOnDiskMetaStore(t, dbPath, cfg)
	require.NoError(t, err, "the storers opened by the failed create are closed")
	defer func() { _ = store.CloseAll() }()

	block, err := store.GetStorer(retriever.BlockUnit).Get([]byte("blockHash"))
	require.NoError(t, err)
	require.Equal(t, []byte("block"), block)

	hash, err := store.GetStorer(retriever.HdrNonceHashDataUnit).Get([]byte("nonce"))
	require.NoError(t, err)
	require.Equal(t, []byte("blockHash"), hash)
}

func TestStorageServiceFactory_ReleaseStorersAfterFailureClosesEveryStorerWithoutDestroying(t *testing.T) {
	t.Parallel()

	closed := make([]string, 0)
	newStorer := func(name string, closeErr error) *mock.StorerStub {
		return &mock.StorerStub{
			CloseCalled: func() error {
				closed = append(closed, name)
				return closeErr
			},
			DestroyUnitCalled: func() error {
				require.Fail(t, "storer destroyed", name)
				return nil
			},
		}
	}

	storers := []storage.Storer{
		newStorer("first", errors.New("close failed")),
		newStorer("second", nil),
	}
	(&StorageServiceFactory{}).releaseStorersAfterFailure(storers)

	require.Equal(t, []string{"first", "second"}, closed)
}

func TestShippedConfig_OpensTheMetaStoreWithLookupExtensions(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"../../config/node/config.yaml", "../../integrationTest/config/config.yaml"} {
		cfg, err := config.LoadFromPath(path)
		require.NoError(t, err, path)
		cfg.DbLookupExtensions.Enabled = true

		store, err := createOnDiskMetaStore(t, t.TempDir(), &cfg)
		require.NoError(t, err, path)
		require.NotNil(t, store.GetStorer(retriever.BlocksMetadataUnit), path)
		require.NoError(t, store.CloseAll(), path)
	}
}
