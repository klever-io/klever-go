package factory_test

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/data/endProcess"
	"github.com/klever-io/klever-go/factory"
	"github.com/klever-io/klever-go/storage/storageUnit"
	"github.com/stretchr/testify/require"
)

// importDBConfig returns the node's test config set up for an import-db run
// over importDBWorkingDir, with the storers the import source is built from
// on disk (LevelDB), old-epoch cleaning on and numEpochsToKeep epochs kept.
func importDBConfig(t *testing.T, importDBWorkingDir string, numEpochsToKeep uint64) config.Config {
	t.Helper()

	cfg := getConfig()
	cfg.ImportDbConfig = config.ImportDbConfig{
		IsImportDBMode:     true,
		ImportDBWorkingDir: importDBWorkingDir,
	}
	cfg.StoragePruning = config.StoragePruningConfig{
		Enabled:             true,
		CleanOldEpochsData:  true,
		NumEpochsToKeep:     numEpochsToKeep,
		NumActivePersisters: numEpochsToKeep,
	}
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

func sourceEpochDir(importDBWorkingDir string, chainID string, epoch int) string {
	return filepath.Join(importDBWorkingDir, factory.DefaultDBPath, chainID, factory.DefaultEpochString+"_"+strconv.Itoa(epoch))
}

// newStorageResolver opens the import source at currentEpoch and pushes the
// manual notifier one epoch past it once the resolvers are wired. With the
// node's own storage factory and cleaning on that push would destroy the
// oldest loaded epoch of the source; the import-source factory keeps it.
func TestNewStorageResolver_OpensTheImportSourceWithoutPruningIt(t *testing.T) {
	const currentEpoch = 5

	importDBWorkingDir := t.TempDir()
	cfg := importDBConfig(t, importDBWorkingDir, 3)

	coreData := getCoreComponents()
	resolversFactory, err := factory.NewStorageResolverForTest(
		coreData,
		getNetworkComponents(),
		&cfg,
		currentEpoch,
		make(chan endProcess.ArgEndProcess, 1),
	)
	require.NoError(t, err)
	require.NotNil(t, resolversFactory)

	_, err = os.Stat(sourceEpochDir(importDBWorkingDir, string(coreData.ChainID), currentEpoch+1))
	require.NoError(t, err, "the push past the current epoch reached the source storers")
	_, err = os.Stat(sourceEpochDir(importDBWorkingDir, string(coreData.ChainID), currentEpoch-3+1))
	require.NoError(t, err, "the oldest loaded epoch of the import source is still on disk")
	require.True(t, cfg.StoragePruning.CleanOldEpochsData, "the node's own config keeps its pruning")
}

func TestNewStorageResolver_RejectsAConfigTheNodeWouldReject(t *testing.T) {
	cfg := importDBConfig(t, t.TempDir(), 1)

	resolversFactory, err := factory.NewStorageResolverForTest(
		getCoreComponents(),
		getNetworkComponents(),
		&cfg,
		5,
		make(chan endProcess.ArgEndProcess, 1),
	)
	require.Nil(t, resolversFactory)
	require.Equal(t, common.ErrInvalidNumberOfEpochsToSave, err)
}
