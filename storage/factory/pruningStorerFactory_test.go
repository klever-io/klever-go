package factory

import (
	"path/filepath"
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/data/retriever"
	"github.com/klever-io/klever-go/eventNotifier/notifier"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/storage/pathmanager"
	"github.com/klever-io/klever-go/storage/storageUnit"
	"github.com/stretchr/testify/require"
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
