package factory

import (
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/data/retriever"
	"github.com/klever-io/klever-go/eventNotifier/notifier"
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
