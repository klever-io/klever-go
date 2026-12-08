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

// The storage resolvers push the import source past the current epoch
// (newStorageResolver and the header resolver). The store newStorageResolver
// opens must never prune the source on those pushes, whatever the node's
// StoragePruning says.
func TestCreateImportSourceStore_EpochPushesNeverMoveTheOldestEpoch(t *testing.T) {
	t.Parallel()

	const currentEpoch = 5

	cfg := mock.GetGeneralConfig()
	cfg.StoragePruning = config.StoragePruningConfig{
		Enabled:             true,
		CleanOldEpochsData:  true,
		NumEpochsToKeep:     3,
		NumActivePersisters: 3,
	}

	manualEpochStartNotifier := notifier.NewManualEpochStartNotifier()
	store, err := createImportSourceStore(&cfg, t.TempDir(), "420420", manualEpochStartNotifier, currentEpoch)
	require.NoError(t, err)
	defer func() { _ = store.CloseAll() }()

	oldestKept := uint32(currentEpoch - 3 + 1)
	oldest, err := store.GetStorer(retriever.BlockUnit).GetOldestEpoch()
	require.NoError(t, err)
	require.Equal(t, oldestKept, oldest)

	for epoch := uint32(currentEpoch + 1); epoch <= currentEpoch+3; epoch++ {
		manualEpochStartNotifier.NewEpoch(epoch)
	}

	oldest, err = store.GetStorer(retriever.BlockUnit).GetOldestEpoch()
	require.NoError(t, err)
	require.Equal(t, oldestKept, oldest, "the import source is never pruned")
	require.True(t, cfg.StoragePruning.CleanOldEpochsData, "the node's own config keeps its pruning")
}

// The source is validated as the node's own config would be: a config the
// node rejects at startup is not accepted for the import source either.
func TestCreateImportSourceStore_RejectsAConfigTheNodeWouldReject(t *testing.T) {
	t.Parallel()

	cfg := mock.GetGeneralConfig()
	cfg.StoragePruning = config.StoragePruningConfig{
		Enabled:             true,
		CleanOldEpochsData:  true,
		NumEpochsToKeep:     1,
		NumActivePersisters: 1,
	}

	store, err := createImportSourceStore(&cfg, t.TempDir(), "420420", notifier.NewManualEpochStartNotifier(), 5)
	require.Nil(t, store)
	require.Equal(t, common.ErrInvalidNumberOfEpochsToSave, err)
}
