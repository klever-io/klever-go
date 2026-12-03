package factory_test

import (
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/data/endProcess"
	"github.com/klever-io/klever-go/factory"
	"github.com/stretchr/testify/require"
)

func importDBConfig(t *testing.T, numEpochsToKeep uint64) config.Config {
	t.Helper()

	cfg := getConfig()
	cfg.ImportDbConfig = config.ImportDbConfig{
		IsImportDBMode:     true,
		ImportDBWorkingDir: t.TempDir(),
	}
	cfg.StoragePruning = config.StoragePruningConfig{
		Enabled:             true,
		CleanOldEpochsData:  true,
		NumEpochsToKeep:     numEpochsToKeep,
		NumActivePersisters: numEpochsToKeep,
	}

	return cfg
}

func TestNewStorageResolver_OpensTheImportSourceAndBuildsTheResolvers(t *testing.T) {
	cfg := importDBConfig(t, 3)

	resolversFactory, err := factory.NewStorageResolverForTest(
		getCoreComponents(),
		getNetworkComponents(),
		&cfg,
		5,
		make(chan endProcess.ArgEndProcess, 1),
	)
	require.NoError(t, err)
	require.NotNil(t, resolversFactory)
	require.True(t, cfg.StoragePruning.CleanOldEpochsData, "the node's own config keeps its pruning")
}

func TestNewStorageResolver_RejectsAConfigTheNodeWouldReject(t *testing.T) {
	cfg := importDBConfig(t, 1)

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
