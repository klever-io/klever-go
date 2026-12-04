package bootstrap

import (
	"path/filepath"
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/eventNotifier/notifier"
	"github.com/klever-io/klever-go/factory"
	"github.com/klever-io/klever-go/storage"
	storageFactory "github.com/klever-io/klever-go/storage/factory"
	"github.com/klever-io/klever-go/storage/leveldb"
	"github.com/klever-io/klever-go/storage/pathmanager"
	"github.com/klever-io/klever-go/storage/storageUnit"
	"github.com/klever-io/klever-go/storage/storagetest"
	"github.com/stretchr/testify/require"
)

func importSourcePathManager(t *testing.T, importDBWorkingDir string, chainID string) storage.PathManagerHandler {
	t.Helper()

	dbPath := filepath.Join(importDBWorkingDir, factory.DefaultDBPath, chainID)
	pathManager, err := pathmanager.NewPathManager(
		filepath.Join(dbPath, factory.DefaultEpochString+"_"+core.PathEpochPlaceholder, core.PathIdentifierPlaceholder),
		filepath.Join(dbPath, factory.DefaultStaticDbString, core.PathIdentifierPlaceholder),
		dbPath,
	)
	require.NoError(t, err)

	return pathManager
}

// When the storage resolvers cannot be built after the import source was
// opened, the bootstrapper closes the source: its LevelDB handles and locks are
// released and nothing in it changes.
func TestStorageEpochStartBootstrap_CreateStorageResolversClosesTheImportSourceOnFailure(t *testing.T) {
	t.Parallel()

	const importStartEpoch = 2

	args := createMockStorageEpochStartBootstrapArgs()
	args.GeneralConfig = mock.GetGeneralConfig()
	args.GeneralConfig.StoragePruning = config.StoragePruningConfig{
		Enabled:             true,
		CleanOldEpochsData:  false,
		NumEpochsToKeep:     importStartEpoch + 1,
		NumActivePersisters: importStartEpoch + 1,
	}
	for _, storageConfig := range []*config.StorageConfig{
		&args.GeneralConfig.Storages.TxStorage,
		&args.GeneralConfig.Storages.BlocksStorage,
		&args.GeneralConfig.Storages.BootstrapStorage,
		&args.GeneralConfig.Storages.HdrNonceHashStorage,
		&args.GeneralConfig.Storages.HeartbeatStorage,
		&args.GeneralConfig.Storages.StatusMetricsStorage,
		&args.GeneralConfig.LogsAndEvents.TxLogsStorage,
	} {
		storageConfig.DB.Type = string(storageUnit.LvlDBSerial)
	}
	importDBWorkingDir := t.TempDir()
	args.ImportDbConfig = config.ImportDbConfig{
		IsImportDBMode:       true,
		ImportDBWorkingDir:   importDBWorkingDir,
		ImportDBStartInEpoch: importStartEpoch,
	}
	chainID := args.GenesisNodesConfig.GetChainID()
	pathManager := importSourcePathManager(t, importDBWorkingDir, chainID)

	// the import source, written the way the node writes it: Epoch_0..Epoch_2
	nodeFactory, err := storageFactory.NewStorageServiceFactory(&args.GeneralConfig, pathManager, notifier.NewManualEpochStartNotifier(), importStartEpoch)
	require.NoError(t, err)
	nodeStore, err := nodeFactory.CreateForMeta()
	require.NoError(t, err)
	require.NoError(t, nodeStore.CloseAll())
	before := storagetest.SnapshotDir(t, importDBWorkingDir)

	sesb, err := NewStorageEpochStartBootstrap(args)
	require.NoError(t, err)
	// the resolvers container refuses a nil messenger, after the source is opened
	sesb.messenger = nil

	err = sesb.createStorageResolvers()
	require.ErrorIs(t, err, common.ErrNilMessenger)
	require.Nil(t, sesb.store)

	storagetest.RequireDirUnchanged(t, before, importDBWorkingDir, "a failed bootstrap changed the import source")

	// a database still held open could not be opened read-write
	for _, path := range []string{
		pathManager.PathForStatic(args.GeneralConfig.Storages.HdrNonceHashStorage.DB.FilePath),
		pathManager.PathForEpoch(importStartEpoch, args.GeneralConfig.Storages.BlocksStorage.DB.FilePath),
		pathManager.PathForEpoch(importStartEpoch-1, args.GeneralConfig.LogsAndEvents.TxLogsStorage.DB.FilePath),
	} {
		db, errOpen := leveldb.NewSerialDB(path, 1, 1, 10)
		require.NoError(t, errOpen, "%s is still open after the failed bootstrap", path)
		require.NoError(t, db.Close())
	}
}
