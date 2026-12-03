package bootstrap

import (
	"errors"
	"testing"
	"time"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/data/endProcess"
	dataRetriever "github.com/klever-io/klever-go/data/retriever"
	"github.com/klever-io/klever-go/eventNotifier/notifier"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/tools/check"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func createMockStorageEpochStartBootstrapArgs() ArgsStorageEpochStartBootstrap {
	return ArgsStorageEpochStartBootstrap{
		ArgsEpochStartBootstrap:    createMockEpochStartBootstrapArgs(),
		ImportDbConfig:             config.ImportDbConfig{},
		ChanGracefullyClose:        make(chan endProcess.ArgEndProcess, 1),
		TimeToWaitForRequestedData: time.Second,
	}
}

func TestNewStorageEpochStartBootstrap_InvalidArgumentsShouldErr(t *testing.T) {
	t.Parallel()

	args := createMockStorageEpochStartBootstrapArgs()
	args.Hasher = nil
	sesb, err := NewStorageEpochStartBootstrap(args)
	assert.True(t, check.IfNil(sesb))
	assert.True(t, errors.Is(err, common.ErrNilHasher))

	args = createMockStorageEpochStartBootstrapArgs()
	args.ChanGracefullyClose = nil
	sesb, err = NewStorageEpochStartBootstrap(args)
	assert.True(t, check.IfNil(sesb))
	assert.True(t, errors.Is(err, common.ErrNilGracefullyCloseChannel))
}

func TestNewStorageEpochStartBootstrap_ShouldWork(t *testing.T) {
	t.Parallel()

	args := createMockStorageEpochStartBootstrapArgs()
	sesb, err := NewStorageEpochStartBootstrap(args)
	assert.False(t, check.IfNil(sesb))
	assert.Nil(t, err)
}

func TestStorageEpochStartBootstrap_BootstrapStartInEpochNotEnabled(t *testing.T) {
	args := createMockStorageEpochStartBootstrapArgs()

	err := errors.New("localErr")
	args.LatestStorageDataProvider = &mock.LatestStorageDataProviderStub{
		GetCalled: func() (storage.LatestDataFromStorage, error) {
			return storage.LatestDataFromStorage{}, err
		},
	}
	sesb, _ := NewStorageEpochStartBootstrap(args)

	params, err := sesb.Bootstrap()
	assert.Nil(t, err)
	assert.Equal(t, uint32(0), params.Epoch)
}

func TestStorageEpochStartBootstrap_BootstrapFromGenesis(t *testing.T) {
	slotsPerEpoch := uint64(100)
	slotInterval := uint64(60000)
	args := createMockStorageEpochStartBootstrapArgs()
	args.GenesisNodesConfig = &mock.NodesSetupStub{
		GetSlotIntervalCalled: func() uint64 {
			return slotInterval
		},
		GetSlotsPerEpochCalled: func() uint64 {
			return slotsPerEpoch
		},
	}
	args.GeneralConfig = mock.GetGeneralConfig()
	sesb, _ := NewStorageEpochStartBootstrap(args)

	params, err := sesb.Bootstrap()
	assert.Nil(t, err)
	assert.Equal(t, uint32(0), params.Epoch)
}

// The store the import-db bootstrapper opens over the import source must never
// prune it when the manual notifier is pushed past the import start epoch,
// whatever the node's StoragePruning says.
func TestStorageEpochStartBootstrap_CreateStoreForStorageResolversNeverPrunesTheImportSource(t *testing.T) {
	t.Parallel()

	const importStartEpoch = 5

	args := createMockStorageEpochStartBootstrapArgs()
	args.GeneralConfig = mock.GetGeneralConfig()
	args.GeneralConfig.StoragePruning = config.StoragePruningConfig{
		Enabled:             true,
		CleanOldEpochsData:  true,
		NumEpochsToKeep:     3,
		NumActivePersisters: 3,
	}
	args.ImportDbConfig = config.ImportDbConfig{
		IsImportDBMode:       true,
		ImportDBWorkingDir:   t.TempDir(),
		ImportDBStartInEpoch: importStartEpoch,
	}
	sesb, err := NewStorageEpochStartBootstrap(args)
	require.NoError(t, err)

	mesn := notifier.NewManualEpochStartNotifier()
	store, err := sesb.createStoreForStorageResolvers(mesn)
	require.NoError(t, err)
	defer func() { _ = store.CloseAll() }()

	oldestKept := uint32(importStartEpoch - 3 + 1)
	oldest, err := store.GetStorer(dataRetriever.BlockUnit).GetOldestEpoch()
	require.NoError(t, err)
	require.Equal(t, oldestKept, oldest)

	for epoch := uint32(importStartEpoch + 1); epoch <= importStartEpoch+3; epoch++ {
		mesn.NewEpoch(epoch)
	}

	oldest, err = store.GetStorer(dataRetriever.BlockUnit).GetOldestEpoch()
	require.NoError(t, err)
	require.Equal(t, oldestKept, oldest, "the import source is never pruned")
}

func TestStorageEpochStartBootstrap_CreateStoreForStorageResolversRejectsAConfigTheNodeWouldReject(t *testing.T) {
	t.Parallel()

	args := createMockStorageEpochStartBootstrapArgs()
	args.GeneralConfig = mock.GetGeneralConfig()
	args.GeneralConfig.StoragePruning = config.StoragePruningConfig{
		Enabled:             true,
		CleanOldEpochsData:  true,
		NumEpochsToKeep:     1,
		NumActivePersisters: 1,
	}
	args.ImportDbConfig = config.ImportDbConfig{
		IsImportDBMode:       true,
		ImportDBWorkingDir:   t.TempDir(),
		ImportDBStartInEpoch: 5,
	}
	sesb, err := NewStorageEpochStartBootstrap(args)
	require.NoError(t, err)

	store, err := sesb.createStoreForStorageResolvers(notifier.NewManualEpochStartNotifier())
	require.Nil(t, store)
	require.Equal(t, common.ErrInvalidNumberOfEpochsToSave, err)
}
