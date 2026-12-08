package factory_test

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/data/endProcess"
	"github.com/klever-io/klever-go/data/retriever"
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

// importSourcePathManager lays the import source out as createPathManager does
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

// writeImportSource builds the database an import-db run reads from the way a
// node writes it: Epoch_0..Epoch_lastEpoch for every pruning unit, the static
// units, and one block per epoch. It is closed when this returns.
func writeImportSource(t *testing.T, cfg config.Config, importDBWorkingDir string, chainID string, lastEpoch uint32) {
	t.Helper()

	cfg.StoragePruning.CleanOldEpochsData = false
	cfg.StoragePruning.NumEpochsToKeep = uint64(lastEpoch) + 1
	cfg.StoragePruning.NumActivePersisters = uint64(lastEpoch) + 1

	nodeFactory, err := storageFactory.NewStorageServiceFactory(
		&cfg,
		importSourcePathManager(t, importDBWorkingDir, chainID),
		notifier.NewManualEpochStartNotifier(),
		lastEpoch,
	)
	require.NoError(t, err)
	store, err := nodeFactory.CreateForMeta()
	require.NoError(t, err)

	blockUnit := store.GetStorer(retriever.BlockUnit)
	for epoch := uint32(0); epoch <= lastEpoch; epoch++ {
		require.NoError(t, blockUnit.PutInEpoch([]byte("block-"+strconv.Itoa(int(epoch))), []byte("block"), epoch))
	}
	require.NoError(t, store.CloseAll())

	for epoch := 0; epoch <= int(lastEpoch); epoch++ {
		_, err = os.Stat(sourceEpochDir(importDBWorkingDir, chainID, epoch))
		require.NoError(t, err, "the source holds epoch %d", epoch)
	}
}

type fixedEpochHandler struct {
	epoch uint32
}

func (feh *fixedEpochHandler) Epoch() uint32 {
	return feh.epoch
}

func (feh *fixedEpochHandler) IsInterfaceNil() bool {
	return feh == nil
}

// An import-db run imported from epoch 0 of a source holding Epoch_0..Epoch_4:
// newStorageResolver pushes the source one epoch past the current one, and the
// header resolver pushes it two epochs past the epoch it is at on every
// request, over epochs the source has and past the last one. The source is
// read and nothing in it changes, byte for byte: no Epoch_* directory appears
// and no LevelDB file is created or rewritten.
func TestNewStorageResolver_LeavesTheImportSourceUnchanged(t *testing.T) {
	const lastSourceEpoch = 4

	importDBWorkingDir := t.TempDir()
	cfg := importDBConfig(t, importDBWorkingDir, 3)
	coreData := getCoreComponents()
	chainID := string(coreData.ChainID)
	writeImportSource(t, cfg, importDBWorkingDir, chainID, lastSourceEpoch)
	before := storagetest.SnapshotDir(t, importDBWorkingDir)

	resolversFactory, store, err := factory.NewStorageResolverWithStoreForTest(
		coreData,
		getNetworkComponents(),
		&cfg,
		0,
		make(chan endProcess.ArgEndProcess, 1),
	)
	require.NoError(t, err)
	container, err := resolversFactory.Create()
	require.NoError(t, err)
	resolver, err := container.Get(common.BlocksTopic)
	require.NoError(t, err)
	headerResolver, ok := resolver.(retriever.HeaderResolver)
	require.True(t, ok)

	// epoch 2 pushes epochs 3 and 4, which the source has; epoch 5 pushes 6 and 7, which it does not
	for _, epoch := range []uint32{2, 5} {
		require.NoError(t, headerResolver.SetEpochHandler(&fixedEpochHandler{epoch: epoch}))
		require.Error(t, headerResolver.RequestDataFromHash([]byte("missing header"), epoch))
	}

	// closed first, so anything written only when the source closes is caught too
	require.NoError(t, store.CloseAll())
	storagetest.RequireDirUnchanged(t, before, importDBWorkingDir, "the import-db run changed the import source")
	for epoch := lastSourceEpoch + 1; epoch <= lastSourceEpoch+3; epoch++ {
		_, err = os.Stat(sourceEpochDir(importDBWorkingDir, chainID, epoch))
		require.ErrorIs(t, err, os.ErrNotExist, "epoch %d was created inside the import source", epoch)
	}
	require.True(t, cfg.StoragePruning.CleanOldEpochsData, "the node's own config keeps its pruning")
}

// When the resolvers cannot be built after the import source was opened, the
// source is closed: no LevelDB handle or lock stays open until the process exits.
func TestNewStorageResolver_ClosesTheImportSourceWhenTheResolversFail(t *testing.T) {
	const lastSourceEpoch = 4

	importDBWorkingDir := t.TempDir()
	cfg := importDBConfig(t, importDBWorkingDir, 3)
	coreData := getCoreComponents()
	chainID := string(coreData.ChainID)
	writeImportSource(t, cfg, importDBWorkingDir, chainID, lastSourceEpoch)
	before := storagetest.SnapshotDir(t, importDBWorkingDir)

	// the data packer the resolvers need cannot be built without a marshalizer
	coreData.InternalMarshalizer = nil
	resolversFactory, err := factory.NewStorageResolverForTest(
		coreData,
		getNetworkComponents(),
		&cfg,
		lastSourceEpoch,
		make(chan endProcess.ArgEndProcess, 1),
	)
	require.Nil(t, resolversFactory)
	require.Error(t, err)

	storagetest.RequireDirUnchanged(t, before, importDBWorkingDir, "a failed import-db start changed the import source")

	// a database still held open could not be opened read-write
	pathManager := importSourcePathManager(t, importDBWorkingDir, chainID)
	for _, path := range []string{
		pathManager.PathForStatic(cfg.Storages.HdrNonceHashStorage.DB.FilePath),
		pathManager.PathForEpoch(lastSourceEpoch, cfg.Storages.BlocksStorage.DB.FilePath),
		pathManager.PathForEpoch(lastSourceEpoch-1, cfg.LogsAndEvents.TxLogsStorage.DB.FilePath),
	} {
		db, errOpen := leveldb.NewSerialDB(path, 1, 1, 10)
		require.NoError(t, errOpen, "%s is still open after the failed start", path)
		require.NoError(t, db.Close())
	}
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
