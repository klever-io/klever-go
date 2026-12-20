package pruning_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/klever-io/klever-go/storage/factory"
	"github.com/klever-io/klever-go/storage/leveldb"
	"github.com/stretchr/testify/require"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/storage/memorydb"
	"github.com/klever-io/klever-go/storage/pruning"
	"github.com/klever-io/klever-go/storage/storageUnit"
	"github.com/stretchr/testify/assert"
)

func getDummyConfig() (storageUnit.CacheConfig, storageUnit.DBConfig, storageUnit.BloomConfig) {
	cacheConf := storageUnit.CacheConfig{
		Capacity: 10,
		Type:     "LRU",
		Shards:   3,
	}
	dbConf := storageUnit.DBConfig{
		FilePath:          "path/Epoch_0/Shard_1",
		Type:              "LvlDBSerial",
		BatchDelaySeconds: 500,
		MaxBatchSize:      1,
		MaxOpenFiles:      1000,
	}
	blConf := storageUnit.BloomConfig{}
	return cacheConf, dbConf, blConf
}

func getDefaultArgs() *pruning.StorerArgs {
	cacheConf, dbConf, blConf := getDummyConfig()
	persisterFactory := &mock.PersisterFactoryStub{
		CreateCalled: func(path string) (storage.Persister, error) {
			return memorydb.New(), nil
		},
	}
	return &pruning.StorerArgs{
		PruningEnabled:        true,
		Identifier:            "id",
		CleanOldEpochsData:    false,
		PathManager:           &mock.PathManagerStub{},
		CacheConf:             cacheConf,
		DbPath:                dbConf.FilePath,
		PersisterFactory:      persisterFactory,
		BloomFilterConf:       blConf,
		NumOfEpochsToKeep:     2,
		NumOfActivePersisters: 2,
		Notifier:              &mock.EpochStartNotifierStub{},
		MaxBatchSize:          10,
	}
}

func getDefaultArgsSerialDB() *pruning.StorerArgs {
	cacheConf, dbConf, blConf := getDummyConfig()
	cacheConf.Capacity = 40
	persisterFactory := &mock.PersisterFactoryStub{
		CreateCalled: func(path string) (storage.Persister, error) {
			return leveldb.NewSerialDB(path, 1, 20, 10)
		},
	}
	pathManager := &mock.PathManagerStub{PathForEpochCalled: func(epoch uint32, identifier string) string {
		return fmt.Sprintf("TestOnly-Epoch_%d/%s", epoch, identifier)
	}}
	return &pruning.StorerArgs{
		PruningEnabled:        true,
		Identifier:            "id",
		CleanOldEpochsData:    false,
		PathManager:           pathManager,
		CacheConf:             cacheConf,
		DbPath:                dbConf.FilePath,
		PersisterFactory:      persisterFactory,
		BloomFilterConf:       blConf,
		NumOfEpochsToKeep:     3,
		NumOfActivePersisters: 2,
		Notifier:              &mock.EpochStartNotifierStub{},
		MaxBatchSize:          20,
	}
}

func TestNewPruningStorer_InvalidNumberOfActivePersistersShouldErr(t *testing.T) {
	t.Parallel()

	args := getDefaultArgs()
	args.NumOfActivePersisters = 0

	ps, err := pruning.NewPruningStorer(args)

	assert.Nil(t, ps)
	assert.Equal(t, common.ErrInvalidNumberOfPersisters, err)
}

func TestNewPruningStorer_NilEpochStartHandlerShouldErr(t *testing.T) {
	t.Parallel()

	args := getDefaultArgs()
	args.Notifier = nil
	ps, err := pruning.NewPruningStorer(args)

	assert.Nil(t, ps)
	assert.Equal(t, common.ErrNilEpochStartNotifier, err)
}

func TestNewPruningStorer_NilPathManagerShouldErr(t *testing.T) {
	t.Parallel()

	args := getDefaultArgs()
	args.PathManager = nil
	ps, err := pruning.NewPruningStorer(args)

	assert.Nil(t, ps)
	assert.Equal(t, common.ErrNilPathManager, err)
}

func TestNewPruningStorer_NilPersisterFactoryShouldErr(t *testing.T) {
	t.Parallel()

	args := getDefaultArgs()
	args.PersisterFactory = nil
	ps, err := pruning.NewPruningStorer(args)

	assert.Nil(t, ps)
	assert.Equal(t, common.ErrNilPersisterFactory, err)
}

func TestNewPruningStorer_CacheSizeLowerThanBatchSizeShouldErr(t *testing.T) {
	t.Parallel()

	args := getDefaultArgs()
	args.MaxBatchSize = 11
	ps, err := pruning.NewPruningStorer(args)

	assert.Nil(t, ps)
	assert.Equal(t, storage.ErrCacheSizeIsLowerThanBatchSize, err)
}

func TestNewPruningStorer_OkValsShouldWork(t *testing.T) {
	t.Parallel()

	args := getDefaultArgs()
	ps, err := pruning.NewPruningStorer(args)

	assert.NotNil(t, ps)
	assert.Nil(t, err)
	assert.False(t, ps.IsInterfaceNil())
}

func TestNewShardedPruningStorer_OkValsShouldWork(t *testing.T) {
	t.Parallel()

	shardID := uint32(7)
	shardIDStr := fmt.Sprintf("%d", shardID)
	args := getDefaultArgs()
	args.PersisterFactory = &mock.PersisterFactoryStub{
		CreateCalled: func(path string) (storage.Persister, error) {
			if !strings.Contains(path, shardIDStr) {
				assert.Fail(t, "path not set correctly")
			}

			return memorydb.New(), nil
		},
	}
	ps, err := pruning.NewShardedPruningStorer(args, shardID)

	assert.NotNil(t, ps)
	assert.Nil(t, err)
	assert.False(t, ps.IsInterfaceNil())
}

func TestNewPruningStorer_EpochFailingToInitShouldReleaseItsPersister(t *testing.T) {
	t.Parallel()

	epochPath := filepath.Join(t.TempDir(), "Epoch_0", "id")
	errInit := errors.New("init failed")
	args := getDefaultArgs()
	args.PathManager = &mock.PathManagerStub{PathForEpochCalled: func(_ uint32, _ string) string {
		return epochPath
	}}
	args.PersisterFactory = &mock.PersisterFactoryStub{
		CreateCalled: func(path string) (storage.Persister, error) {
			db, err := leveldb.NewSerialDB(path, 1, 20, 10)
			if err != nil {
				return nil, err
			}

			return &initFailingPersister{Persister: db, err: errInit}, nil
		},
	}

	ps, err := pruning.NewPruningStorer(args)
	require.ErrorIs(t, err, errInit)
	require.Nil(t, ps)

	db, err := leveldb.NewSerialDB(epochPath, 1, 20, 10)
	require.NoError(t, err)
	require.NoError(t, db.Close())
}

func TestPruningStorer_PutAndGetShouldWork(t *testing.T) {
	t.Parallel()

	args := getDefaultArgs()
	ps, _ := pruning.NewPruningStorer(args)

	testKey, testVal := []byte("key"), []byte("value")
	err := ps.Put(testKey, testVal)
	assert.Nil(t, err)

	res, err := ps.Get(testKey)
	assert.Nil(t, err)
	assert.Equal(t, testVal, res)
}

func TestPruningStorer_Put_EpochWhichWasSetDoesNotExistShouldNotFind(t *testing.T) {
	t.Parallel()

	args := getDefaultArgs()

	persistersByPath := make(map[string]storage.Persister)
	persistersByPath["Epoch_0"] = memorydb.New()
	args.PersisterFactory = &mock.PersisterFactoryStub{
		// simulate an opening of an existing database from the file path by saving activePersisters in a map based on their path
		CreateCalled: func(path string) (storage.Persister, error) {
			if _, ok := persistersByPath[path]; ok {
				return persistersByPath[path], nil
			}
			newPers := memorydb.New()
			persistersByPath[path] = newPers

			return newPers, nil
		},
	}
	ps, _ := pruning.NewPruningStorer(args)

	expectedEpoch := uint32(37)
	ps.SetEpochForPutOperation(expectedEpoch)

	testKey, testVal := []byte("key1"), []byte("val1")
	_ = ps.Put(testKey, testVal) // the persister for epoch 37 does not exist - will put in storer 0

	res, _ := ps.Get(testKey)
	assert.Equal(t, testVal, res)
}

func TestPruningStorer_Put_ShouldPutInSpecifiedEpoch(t *testing.T) {
	t.Parallel()

	args := getDefaultArgs()

	persistersByPath := make(map[string]storage.Persister)
	persistersByPath["Epoch_0"] = memorydb.New()
	expectedEpoch := uint32(37)
	key := fmt.Sprintf("Epoch_%d", expectedEpoch)
	persistersByPath[key] = memorydb.New()
	args.PersisterFactory = &mock.PersisterFactoryStub{
		// simulate an opening of an existing database from the file path by saving activePersisters in a map based on their path
		CreateCalled: func(path string) (storage.Persister, error) {
			if _, ok := persistersByPath[path]; ok {
				return persistersByPath[path], nil
			}
			newPers := memorydb.New()
			persistersByPath[path] = newPers

			return newPers, nil
		},
	}
	ps, _ := pruning.NewPruningStorer(args)
	ps.SetEpochForPutOperation(expectedEpoch)

	_ = ps.ChangeEpochSimple(expectedEpoch) // only to add the persister to the map
	_ = ps.ChangeEpochSimple(0)             // set back

	testKey, testVal := []byte("key1"), []byte("val1")
	_ = ps.Put(testKey, testVal) // the persister for epoch 37 exists - will put it there

	ps.ClearCache()

	_, err := ps.GetFromEpoch(testKey, 0)
	assert.NotNil(t, err)

	res, err := ps.GetFromEpoch(testKey, expectedEpoch)
	assert.Nil(t, err)
	assert.Equal(t, testVal, res)
}

func TestPruningStorer_PutInEpoch_ShouldPutInTheGivenEpoch(t *testing.T) {
	t.Parallel()

	args := getDefaultArgs()
	args.StartingEpoch = 1
	persistersByPath := make(map[string]storage.Persister)
	args.PersisterFactory = &mock.PersisterFactoryStub{
		CreateCalled: func(path string) (storage.Persister, error) {
			if _, ok := persistersByPath[path]; ok {
				return persistersByPath[path], nil
			}
			newPers := memorydb.New()
			persistersByPath[path] = newPers

			return newPers, nil
		},
	}
	ps, _ := pruning.NewPruningStorer(args)
	ps.SetEpochForPutOperation(1)

	testKey, testVal := []byte("key1"), []byte("val1")
	err := ps.PutInEpoch(testKey, testVal, 0)
	assert.Nil(t, err)

	ps.ClearCache()

	_, err = ps.GetFromEpoch(testKey, 1)
	assert.NotNil(t, err)

	res, err := ps.GetFromEpoch(testKey, 0)
	assert.Nil(t, err)
	assert.Equal(t, testVal, res)
}

func TestPruningStorer_PutInEpoch_PruningDisabledShouldPutInTheOnlyPersister(t *testing.T) {
	t.Parallel()

	args := getDefaultArgs()
	args.PruningEnabled = false
	persistersByPath := make(map[string]storage.Persister)
	args.PersisterFactory = &mock.PersisterFactoryStub{
		CreateCalled: func(path string) (storage.Persister, error) {
			if _, ok := persistersByPath[path]; ok {
				return persistersByPath[path], nil
			}
			newPers := memorydb.New()
			persistersByPath[path] = newPers

			return newPers, nil
		},
	}
	ps, _ := pruning.NewPruningStorer(args)

	epochs := []uint32{0, 1, 37}
	testVal := []byte("val1")
	for _, epoch := range epochs {
		err := ps.PutInEpoch([]byte(fmt.Sprintf("key%d", epoch)), testVal, epoch)
		assert.Nil(t, err)
	}

	ps.ClearCache()

	assert.Equal(t, 1, len(persistersByPath))
	for _, epoch := range epochs {
		res, err := ps.Get([]byte(fmt.Sprintf("key%d", epoch)))
		assert.Nil(t, err)
		assert.Equal(t, testVal, res)
	}
}

func TestPruningStorer_RemoveShouldWork(t *testing.T) {
	t.Parallel()

	args := getDefaultArgs()
	ps, _ := pruning.NewPruningStorer(args)

	testKey, testVal := []byte("key"), []byte("value")
	err := ps.Put(testKey, testVal)
	assert.Nil(t, err)

	// make sure that the key is there
	res, err := ps.Get(testKey)
	assert.Nil(t, err)
	assert.Equal(t, testVal, res)

	// now remove it
	err = ps.Remove(testKey)
	assert.Nil(t, err)

	// it should have been removed from the persister and cache
	res, err = ps.Get(testKey)
	assert.NotNil(t, err)
	assert.Nil(t, res)
}

// Remove stops at the newest epoch; RemoveFromAllActivePersisters also clears the older one.
func TestPruningStorer_RemoveFromAllActivePersistersClearsOlderEpochs(t *testing.T) {
	t.Parallel()

	args := getDefaultArgs()
	ps, _ := pruning.NewPruningStorer(args)

	testKey, testVal := []byte("key"), []byte("value")
	require.Nil(t, ps.Put(testKey, testVal))
	require.Nil(t, ps.ChangeEpochSimple(1))
	require.Equal(t, []uint32{1, 0}, ps.GetActivePersistersEpochs())

	require.Nil(t, ps.Remove(testKey))
	res, err := ps.SearchFirst(testKey)
	require.Nil(t, err, "Remove only reaches the newest epoch")
	require.Equal(t, testVal, res)

	require.Nil(t, ps.RemoveFromAllActivePersisters(testKey))
	_, err = ps.SearchFirst(testKey)
	require.ErrorIs(t, err, storage.ErrKeyNotFound)
}

// A Get racing the removal must not put the removed value back in the cache.
func TestPruningStorer_RemoveFromAllActivePersistersRacingGet(t *testing.T) {
	t.Parallel()

	args := getDefaultArgs()
	ps, _ := pruning.NewPruningStorer(args)

	for i := 0; i < 2000; i++ {
		testKey := []byte(fmt.Sprintf("key%d", i))
		require.Nil(t, ps.Put(testKey, []byte("value")))
		ps.ClearCache()

		stop := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				select {
				case <-stop:
					return
				default:
					_, _ = ps.Get(testKey)
				}
			}
		}()

		require.Nil(t, ps.RemoveFromAllActivePersisters(testKey))
		close(stop)
		<-done

		_, err := ps.Get(testKey)
		require.NotNil(t, err, "iteration %d: removed value came back from the cache", i)
	}
}

// A rollback across an epoch boundary can leave the epoch a key was written in outside the
// active window; RemoveFromEpoch still deletes it there, so it does not come back later.
func TestPruningStorer_RemoveFromEpochOutsideTheActiveWindow(t *testing.T) {
	t.Parallel()

	newStorer := func(t *testing.T, numOfActivePersisters uint32) *pruning.PruningStorer {
		// reopening a path returns the same db, as with a real one on disk
		persistersByPath := make(map[string]storage.Persister)
		args := getDefaultArgs()
		args.DbPath = "Epoch_0"
		args.PersisterFactory = &mock.PersisterFactoryStub{
			CreateCalled: func(path string) (storage.Persister, error) {
				if p, ok := persistersByPath[path]; ok {
					return p, nil
				}
				p := memorydb.New()
				persistersByPath[path] = p
				return p, nil
			},
		}
		args.NumOfActivePersisters = numOfActivePersisters
		args.NumOfEpochsToKeep = 3

		ps, err := pruning.NewPruningStorer(args)
		require.Nil(t, err)
		return ps
	}
	key, val := []byte("tx_hash"), []byte("log")

	t.Run("epoch dropped from the window by a rollback", func(t *testing.T) {
		t.Parallel()

		ps := newStorer(t, 2)
		require.Nil(t, ps.ChangeEpochSimple(1))
		ps.SetEpochForPutOperation(1)
		require.Nil(t, ps.Put(key, val))

		// rolled back to an epoch-0 epoch-start block
		require.Nil(t, ps.ChangeEpochWithExisting(0))
		require.Equal(t, []uint32{0}, ps.GetActivePersistersEpochs())

		require.Nil(t, ps.RemoveFromEpoch(key, 1))

		require.Nil(t, ps.ChangeEpochSimple(1))
		require.Equal(t, []uint32{1, 0}, ps.GetActivePersistersEpochs())
		_, err := ps.SearchFirst(key)
		require.ErrorIs(t, err, storage.ErrKeyNotFound)
	})

	t.Run("closed epoch persister", func(t *testing.T) {
		t.Parallel()

		ps := newStorer(t, 1)
		require.Nil(t, ps.Put(key, val))
		require.Nil(t, ps.ChangeEpochSimple(1))
		require.Equal(t, []uint32{1}, ps.GetActivePersistersEpochs())
		ps.ClearCache()
		stored, err := ps.GetFromEpoch(key, 0)
		require.Nil(t, err)
		require.Equal(t, val, stored)

		require.Nil(t, ps.RemoveFromEpoch(key, 0))

		_, err = ps.GetFromEpoch(key, 0)
		require.NotNil(t, err)
	})
}

func TestPruningStorer_DestroyUnitShouldWork(t *testing.T) {
	t.Parallel()

	args := getDefaultArgs()
	args.NumOfEpochsToKeep = 3
	ps, _ := pruning.NewPruningStorer(args)

	// simulate the passing of 2 epochs in order to have more persisters.
	// we will store 3 epochs with 2 active. all 3 should be removed
	_ = ps.ChangeEpochSimple(1)
	_ = ps.ChangeEpochSimple(2)

	err := ps.DestroyUnit()
	assert.Nil(t, err)
}

func TestNewPruningStorer_Has_OnePersisterShouldWork(t *testing.T) {
	t.Parallel()

	args := getDefaultArgs()
	ps, _ := pruning.NewPruningStorer(args)

	testKey, testVal := []byte("key"), []byte("value")
	err := ps.Put(testKey, testVal)
	assert.Nil(t, err)

	err = ps.Has(testKey)
	assert.Nil(t, err)

	wrongKey := []byte("wrong_key")
	err = ps.Has(wrongKey)
	assert.NotNil(t, err)
}

func TestNewPruningStorer_Has_MultiplePersistersShouldWork(t *testing.T) {
	t.Parallel()

	persistersByPath := make(map[string]storage.Persister)
	persistersByPath["Epoch_0"] = memorydb.New()
	args := getDefaultArgs()
	args.DbPath = "Epoch_0"
	args.PersisterFactory = &mock.PersisterFactoryStub{
		// simulate an opening of an existing database from the file path by saving activePersisters in a map based on their path
		CreateCalled: func(path string) (storage.Persister, error) {
			if _, ok := persistersByPath[path]; ok {
				return persistersByPath[path], nil
			}
			newPers := memorydb.New()
			persistersByPath[path] = newPers

			return newPers, nil
		},
	}
	args.NumOfActivePersisters = 1
	args.CleanOldEpochsData = true
	args.NumOfEpochsToKeep = 2
	ps, _ := pruning.NewPruningStorer(args)

	testKey, testVal := []byte("key"), []byte("value")
	err := ps.Put(testKey, testVal)
	assert.Nil(t, err)

	ps.ClearCache()
	err = ps.Has(testKey)
	assert.Nil(t, err)

	_ = ps.ChangeEpochSimple(1)
	ps.ClearCache()

	// data should still be available in the closed persister
	err = ps.HasInEpoch(testKey, 0)
	assert.Nil(t, err)

	// data should not be available when calling in another epoch
	err = ps.HasInEpoch(testKey, 1)
	assert.NotNil(t, err)

	// after one more epoch change, the persister which holds the data should be removed and the key should not be available
	_ = ps.ChangeEpochSimple(2)
	ps.ClearCache()

	err = ps.HasInEpoch(testKey, 0)
	assert.NotNil(t, err)
}

func TestNewPruningStorer_OldDataHasToBeRemoved(t *testing.T) {
	t.Parallel()

	args := getDefaultArgs()
	ps, _ := pruning.NewPruningStorer(args)

	// add a key and then make 2 epoch changes so the data won't be available anymore
	testKey, _ := json.Marshal([]byte("key"))
	testVal := []byte("value")
	err := ps.Put(testKey, testVal)
	assert.Nil(t, err)

	ps.ClearCache()

	// first check that data is available
	res, err := ps.Get(testKey)
	assert.Nil(t, err)
	assert.Equal(t, testVal, res)

	// now change the epoch once
	err = ps.ChangeEpochSimple(1)
	assert.Nil(t, err)

	ps.ClearCache()

	// check if data is still available
	res, err = ps.Get(testKey)
	assert.Nil(t, err)
	assert.Equal(t, testVal, res)

	// now change the epoch again
	err = ps.ChangeEpochSimple(2)
	assert.Nil(t, err)

	ps.ClearCache()

	// data shouldn't be available anymore
	res, err = ps.Get(testKey)
	assert.Nil(t, res)
	assert.NotNil(t, err)
	assert.True(t, strings.Contains(err.Error(), "not found"))
}

func TestNewPruningStorer_GetDataFromClosedPersister(t *testing.T) {
	t.Parallel()

	persistersByPath := make(map[string]storage.Persister)
	persistersByPath["Epoch_0"] = memorydb.New()
	args := getDefaultArgs()
	args.DbPath = "Epoch_0"
	args.PersisterFactory = &mock.PersisterFactoryStub{
		// simulate an opening of an existing database from the file path by saving activePersisters in a map based on their path
		CreateCalled: func(path string) (storage.Persister, error) {
			if _, ok := persistersByPath[path]; ok {
				return persistersByPath[path], nil
			}
			newPers := memorydb.New()
			persistersByPath[path] = newPers

			return newPers, nil
		},
	}
	args.NumOfActivePersisters = 1
	ps, _ := pruning.NewPruningStorer(args)

	// add a key and then make 2 epoch changes so the data won't be available anymore
	testKey, _ := json.Marshal([]byte("key"))
	testVal := []byte("value")
	err := ps.Put(testKey, testVal)
	assert.Nil(t, err)

	ps.ClearCache()

	// first check that data is available
	res, err := ps.Get(testKey)
	assert.Nil(t, err)
	assert.Equal(t, testVal, res)

	// now change the epoch so the first persister will be closed as only one persister is active at a moment.
	err = ps.ChangeEpochSimple(1)
	assert.Nil(t, err)

	ps.ClearCache()

	// check if data is still available after searching in closed activePersisters
	res, err = ps.GetFromEpoch(testKey, 0)
	assert.Nil(t, err)
	assert.Equal(t, testVal, res)
}

func TestNewPruningStorer_GetBulkFromEpoch(t *testing.T) {
	t.Parallel()

	persistersByPath := make(map[string]storage.Persister)
	persistersByPath["Epoch_0"] = memorydb.New()
	args := getDefaultArgs()
	args.DbPath = "Epoch_0"
	args.PersisterFactory = &mock.PersisterFactoryStub{
		// simulate an opening of an existing database from the file path by saving activePersisters in a map based on their path
		CreateCalled: func(path string) (storage.Persister, error) {
			if _, ok := persistersByPath[path]; ok {
				return persistersByPath[path], nil
			}
			newPers := memorydb.New()
			persistersByPath[path] = newPers

			return newPers, nil
		},
	}
	args.NumOfActivePersisters = 1
	ps, _ := pruning.NewPruningStorer(args)

	// add a key and then make 2 epoch changes so the data won't be available anymore
	testKey1, testKey2 := []byte("key1"), []byte("key2")
	testVal1, testVal2 := []byte("value1"), []byte("value2")
	err := ps.Put(testKey1, testVal1)
	assert.Nil(t, err)
	err = ps.Put(testKey2, testVal2)
	assert.Nil(t, err)

	ps.ClearCache()

	// now change the epoch so the first persister will be closed as only one persister is active at a moment.
	err = ps.ChangeEpochSimple(1)
	assert.Nil(t, err)

	ps.ClearCache()

	// check if data is still available after searching in closed activePersisters
	res, err := ps.GetBulkFromEpoch([][]byte{testKey1, testKey2}, 0)
	assert.Nil(t, err)
	assert.Equal(t, testVal1, res[string(testKey1)])
	assert.Equal(t, testVal2, res[string(testKey2)])
}

func TestNewPruningStorer_ChangeEpochDbsShouldNotBeDeletedIfPruningIsDisabled(t *testing.T) {
	t.Parallel()

	persistersByPath := make(map[string]storage.Persister)
	args := getDefaultArgs()
	args.DbPath = "Epoch_0"
	args.PruningEnabled = false
	args.PersisterFactory = &mock.PersisterFactoryStub{
		// simulate an opening of an existing database from the file path by saving activePersisters in a map based on their path
		CreateCalled: func(path string) (storage.Persister, error) {
			if _, ok := persistersByPath[path]; ok {
				return persistersByPath[path], nil
			}
			newPers := memorydb.New()
			persistersByPath[path] = newPers

			return newPers, nil
		},
	}
	args.NumOfActivePersisters = 1
	ps, _ := pruning.NewPruningStorer(args)

	// change the epoch multiple times
	_ = ps.ChangeEpochSimple(1)
	_ = ps.ChangeEpochSimple(2)
	_ = ps.ChangeEpochSimple(3)

	assert.Equal(t, 1, len(persistersByPath))
}

func TestNewPruningStorer_ChangeEpochConcurrentPut(t *testing.T) {
	t.Parallel()

	args := getDefaultArgsSerialDB()
	args.DbPath = "TestOnly-Epoch_0"
	args.PruningEnabled = true
	ps, err := pruning.NewPruningStorer(args)
	require.Nil(t, err)
	ps.SetEpochForPutOperation(0)
	ctx, cancel := context.WithCancel(context.Background())

	defer func() {
		dr := factory.NewDirectoryReader()
		directories, err := dr.ListDirectoriesAsString(".")
		assert.NoError(t, err)
		for _, dir := range directories {
			if strings.HasPrefix(dir, "TestOnly-") {
				err = os.RemoveAll(dir)
				assert.NoError(t, err)
			}
		}
	}()

	go func(ctx context.Context) {
		cnt := 0
		for {
			select {
			case <-ctx.Done():
				return
			default:
				err1 := ps.Put([]byte("key"+strconv.Itoa(cnt)), []byte("val"+strconv.Itoa(cnt)))
				require.Nil(t, err1)
				cnt++
				time.Sleep(time.Millisecond)
			}
		}
	}(ctx)

	go func(ctx context.Context) {
		cnt := uint32(1)
		for {
			select {
			case <-ctx.Done():
				fmt.Println("destroy called")
				_ = ps.DestroyUnit()
				return
			default:
				err2 := ps.ChangeEpochSimple(cnt)
				ps.SetEpochForPutOperation(cnt)
				require.Nil(t, err2)
				cnt++
				time.Sleep(time.Millisecond)
			}
		}
	}(ctx)

	time.Sleep(time.Second * 4)
	cancel()
	time.Sleep(time.Second * 2)
}

func TestPruningStorer_SearchFirst(t *testing.T) {
	t.Parallel()

	persistersByPath := make(map[string]storage.Persister)
	persistersByPath["Epoch_0"] = memorydb.New()
	args := getDefaultArgs()
	args.DbPath = "Epoch_0"
	args.PersisterFactory = &mock.PersisterFactoryStub{
		// simulate an opening of an existing database from the file path by saving activePersisters in a map based on their path
		CreateCalled: func(path string) (storage.Persister, error) {
			if _, ok := persistersByPath[path]; ok {
				return persistersByPath[path], nil
			}
			newPers := memorydb.New()
			persistersByPath[path] = newPers

			return newPers, nil
		},
	}
	args.NumOfActivePersisters = 3
	args.NumOfEpochsToKeep = 4

	ps, _ := pruning.NewPruningStorer(args)

	// add a key and then make 2 epoch changes so the data won't be available anymore
	testKey, _ := json.Marshal([]byte("key"))
	testVal := []byte("value")
	err := ps.Put(testKey, testVal)
	assert.Nil(t, err)

	ps.ClearCache()

	// check the SearchFirst method works for only one active persister
	res, _ := ps.SearchFirst(testKey)
	assert.Equal(t, testVal, res)

	// now skip 1 epoch and data should still be available
	_ = ps.ChangeEpochSimple(1)
	ps.ClearCache()
	res, _ = ps.SearchFirst(testKey)
	assert.Equal(t, testVal, res)

	// skip one more epoch and data should still be available
	_ = ps.ChangeEpochSimple(2)
	ps.ClearCache()
	res, _ = ps.SearchFirst(testKey)
	assert.Equal(t, testVal, res)

	// when we skip one more epoch, the number of active persisters is exceeded and data shouldn't be available anymore
	_ = ps.ChangeEpochSimple(3)
	ps.ClearCache()
	res, err = ps.SearchFirst(testKey)
	assert.Nil(t, res)
	assert.True(t, errors.Is(err, storage.ErrKeyNotFound))
}

func TestPruningStorer_ChangeEpochWithExisting(t *testing.T) {
	t.Parallel()

	persistersByPath := make(map[string]storage.Persister)
	persistersByPath["Epoch_0/Shard_0/id"] = memorydb.New()
	args := getDefaultArgs()
	args.DbPath = "Epoch_0"
	args.PersisterFactory = &mock.PersisterFactoryStub{
		// simulate an opening of an existing database from the file path by saving activePersisters in a map based on their path
		CreateCalled: func(path string) (storage.Persister, error) {
			if _, ok := persistersByPath[path]; ok {
				return persistersByPath[path], nil
			}
			newPers := memorydb.New()
			persistersByPath[path] = newPers

			return newPers, nil
		},
	}
	args.NumOfActivePersisters = 2
	args.NumOfEpochsToKeep = 3

	ps, _ := pruning.NewPruningStorer(args)
	key0 := []byte("key_ep0")
	val0 := []byte("value_key_ep0")
	key1 := []byte("key_ep1")
	val1 := []byte("value_key_ep1")
	key2 := []byte("key_ep2")
	val2 := []byte("value_key_ep2")

	err := ps.Put(key0, val0)
	require.Nil(t, err)

	_ = ps.ChangeEpochSimple(1)
	ps.ClearCache()
	err = ps.Put(key1, val1)
	require.Nil(t, err)

	_ = ps.ChangeEpochSimple(2)
	ps.ClearCache()
	err = ps.Put(key2, val2)
	require.Nil(t, err)

	err = ps.ChangeEpochSimple(1)
	require.Nil(t, err)
	ps.ClearCache()

	err = ps.ChangeEpochSimple(1)
	require.Nil(t, err)
	ps.ClearCache()
	restauredVal0, err := ps.Get(key0)
	require.Nil(t, err)
	require.Equal(t, val0, restauredVal0)

	restauredVal1, err := ps.Get(key1)
	require.Nil(t, err)
	require.Equal(t, val1, restauredVal1)

	err = ps.ChangeEpochSimple(2)
	require.Nil(t, err)
	ps.ClearCache()
	restauredVal2, err := ps.Get(key2)
	require.Nil(t, err)
	require.Equal(t, val2, restauredVal2)
}

func TestRegex(t *testing.T) {
	t.Parallel()

	expectedRes := "db/Epoch_7/Shard_2"
	replacementEpoch := "Epoch_7"

	var testPaths []string
	testPaths = append(testPaths, "db/Epoch_22282493984354/Shard_2")
	testPaths = append(testPaths, "db/Epoch_0/Shard_2")
	testPaths = append(testPaths, "db/Epoch_02/Shard_2")
	testPaths = append(testPaths, "db/Epoch_99999999999999999999999999999999999999999999/Shard_2")

	rg := regexp.MustCompile(`Epoch_\d+`)

	for _, path := range testPaths {
		assert.Equal(t, expectedRes, rg.ReplaceAllString(path, replacementEpoch))
	}
}

func TestDirectories(t *testing.T) {
	pathToCreate := "user-directory/go/src/workspace/db/Epoch_2/Shard_27"
	pathParameter := pathToCreate + "/MiniBlock"
	// should become user-directory/go/src/workspace/db

	err := os.MkdirAll(pathToCreate, os.ModePerm)
	assert.Nil(t, err)

	pruning.RemoveDirectoryIfEmpty(pathParameter)

	if _, err = os.Stat(pathParameter); !os.IsNotExist(err) {
		assert.Fail(t, "directory should have been removed")
	}

	_ = os.RemoveAll("user-directory")
}

// destroyCounter counts the DestroyClosed calls made on the persisters it wraps.
type destroyCounter struct {
	mut   sync.Mutex
	count int
}

func (dc *destroyCounter) destroyed() int {
	dc.mut.Lock()
	defer dc.mut.Unlock()

	return dc.count
}

type countingPersister struct {
	storage.Persister
	counter *destroyCounter
}

func (cp *countingPersister) DestroyClosed() error {
	cp.counter.mut.Lock()
	cp.counter.count++
	cp.counter.mut.Unlock()

	return cp.Persister.DestroyClosed()
}

type initFailingPersister struct {
	storage.Persister
	err error
}

func (ip *initFailingPersister) Init() error {
	return ip.err
}

// newImportSourceStorerArgs mirrors the pruning storers import-db opens over the
// import source: numOfActivePersisters forced equal to numOfEpochsToKeep, opened
// at an epoch that already has older epochs on disk.
func newImportSourceStorerArgs(cleanOldEpochsData bool, counter *destroyCounter) *pruning.StorerArgs {
	args := getDefaultArgs()
	args.CleanOldEpochsData = cleanOldEpochsData
	args.StartingEpoch = 5
	args.NumOfEpochsToKeep = 3
	args.NumOfActivePersisters = 3
	args.PersisterFactory = &mock.PersisterFactoryStub{
		CreateCalled: func(path string) (storage.Persister, error) {
			return &countingPersister{Persister: memorydb.New(), counter: counter}, nil
		},
	}

	return args
}

func TestPruningStorer_ChangeEpochPastTheCurrentOneDestroysOldEpochsWhenCleaningIsOn(t *testing.T) {
	t.Parallel()

	counter := &destroyCounter{}
	ps, err := pruning.NewPruningStorer(newImportSourceStorerArgs(true, counter))
	require.NoError(t, err)

	// epochs 3..5 are open; each epoch pushed past the current one destroys the oldest kept epoch
	require.NoError(t, ps.ChangeEpochSimple(6))
	require.Equal(t, 1, counter.destroyed(), "epoch 3 is destroyed when epoch 6 opens")

	require.NoError(t, ps.ChangeEpochSimple(7))
	require.Equal(t, 2, counter.destroyed(), "epoch 4 is destroyed when epoch 7 opens")
}

func TestPruningStorer_ChangeEpochPastTheCurrentOneDestroysNothingWhenCleaningIsOff(t *testing.T) {
	t.Parallel()

	counter := &destroyCounter{}
	ps, err := pruning.NewPruningStorer(newImportSourceStorerArgs(false, counter))
	require.NoError(t, err)

	require.NoError(t, ps.ChangeEpochSimple(6))
	require.NoError(t, ps.ChangeEpochSimple(7))

	require.Zero(t, counter.destroyed(), "with cleaning off, no epoch of the import source may be destroyed")
}

// closeTrackingPersister records whether it was closed or destroyed.
type closeTrackingPersister struct {
	storage.Persister
	mut       sync.Mutex
	closed    bool
	destroyed bool
}

func (ctp *closeTrackingPersister) Close() error {
	ctp.mut.Lock()
	ctp.closed = true
	ctp.mut.Unlock()

	return ctp.Persister.Close()
}

func (ctp *closeTrackingPersister) Destroy() error {
	ctp.mut.Lock()
	ctp.destroyed = true
	ctp.mut.Unlock()

	return ctp.Persister.Destroy()
}

func (ctp *closeTrackingPersister) DestroyClosed() error {
	ctp.mut.Lock()
	ctp.destroyed = true
	ctp.mut.Unlock()

	return ctp.Persister.DestroyClosed()
}

// When an older epoch fails to open, the epochs a storer had already opened
// are closed, not left open and not destroyed: a storer that is never built
// holds no database open, and over the import source every epoch stays on disk.
func TestPruningStorer_FailedEpochOpenClosesTheEpochsAlreadyOpened(t *testing.T) {
	t.Parallel()

	errOpen := errors.New("damaged epoch")
	opened := make([]*closeTrackingPersister, 0)

	args := getDefaultArgs()
	args.StartingEpoch = 5
	args.NumOfEpochsToKeep = 3
	args.NumOfActivePersisters = 3
	args.PersisterFactory = &mock.PersisterFactoryStub{
		CreateCalled: func(path string) (storage.Persister, error) {
			// epochs open from the newest down: 5 and 4 open, 3 fails
			if len(opened) == 2 {
				return nil, errOpen
			}
			persister := &closeTrackingPersister{Persister: memorydb.New()}
			opened = append(opened, persister)

			return persister, nil
		},
	}

	ps, err := pruning.NewPruningStorer(args)
	require.Nil(t, ps)
	require.ErrorIs(t, err, errOpen)

	require.Len(t, opened, 2)
	for _, persister := range opened {
		require.True(t, persister.closed, "an epoch opened before the failure is left open")
		require.False(t, persister.destroyed, "an epoch opened before the failure is destroyed")
	}
}

// When the bloom filter cannot be built after the epochs were opened, they are
// closed, with pruning on (epochs kept by epoch) and off (one persister).
func TestPruningStorer_FailedBloomFilterClosesTheEpochsAlreadyOpened(t *testing.T) {
	t.Parallel()

	for _, pruningEnabled := range []bool{true, false} {
		opened := make([]*closeTrackingPersister, 0)

		args := getDefaultArgs()
		args.PruningEnabled = pruningEnabled
		args.StartingEpoch = 5
		args.NumOfEpochsToKeep = 3
		args.NumOfActivePersisters = 2
		args.BloomFilterConf = storageUnit.BloomConfig{Size: 2048, HashFunc: []storageUnit.HasherType{"not a hasher"}}
		args.PersisterFactory = &mock.PersisterFactoryStub{
			CreateCalled: func(path string) (storage.Persister, error) {
				persister := &closeTrackingPersister{Persister: memorydb.New()}
				opened = append(opened, persister)

				return persister, nil
			},
		}

		ps, err := pruning.NewPruningStorer(args)
		require.Nil(t, ps)
		require.Error(t, err)

		require.NotEmpty(t, opened)
		for _, persister := range opened {
			require.True(t, persister.closed, "pruning enabled %v: an epoch opened before the failure is left open", pruningEnabled)
			require.False(t, persister.destroyed, "pruning enabled %v: an epoch opened before the failure is destroyed", pruningEnabled)
		}
	}
}

// newStorerFailingLaterOpens returns a storer whose epoch opens fail with errOpen once it is built
func newStorerFailingLaterOpens(t *testing.T, errOpen error) *pruning.PruningStorer {
	t.Helper()

	failOpens := false
	args := getDefaultArgs()
	args.PersisterFactory = &mock.PersisterFactoryStub{
		CreateCalled: func(path string) (storage.Persister, error) {
			if failOpens {
				return nil, errOpen
			}

			return memorydb.New(), nil
		},
	}

	ps, err := pruning.NewPruningStorer(args)
	require.NoError(t, err)
	failOpens = true

	return ps
}

// An import source epoch that is on disk but cannot be opened when the epoch changes is reported by
// every later miss, so the import stops as failed instead of looking like the end of the data.
func TestPruningStorer_UnreadableImportSourceEpochIsReportedByMisses(t *testing.T) {
	t.Parallel()

	errUnreadable := fmt.Errorf("%w: Epoch_1/id: damaged", storage.ErrImportSourceUnreadable)
	ps := newStorerFailingLaterOpens(t, errUnreadable)
	require.NoError(t, ps.Put([]byte("present"), []byte("value")))

	require.ErrorIs(t, ps.ChangeEpochSimple(1), storage.ErrImportSourceUnreadable)

	_, err := ps.SearchFirst([]byte("missing"))
	require.ErrorIs(t, err, storage.ErrKeyNotFound)
	require.ErrorIs(t, err, storage.ErrImportSourceUnreadable)
	_, err = ps.Get([]byte("missing"))
	require.ErrorIs(t, err, storage.ErrImportSourceUnreadable)

	got, err := ps.SearchFirst([]byte("present"))
	require.NoError(t, err, "a key that is found is still returned")
	require.Equal(t, []byte("value"), got)
	require.NoError(t, ps.Close())
}

// Any other failure to open an epoch keeps a miss a plain key-not-found.
func TestPruningStorer_OtherEpochOpenFailureLeavesMissesUnchanged(t *testing.T) {
	t.Parallel()

	ps := newStorerFailingLaterOpens(t, errors.New("disk full"))
	require.Error(t, ps.ChangeEpochSimple(1))

	_, err := ps.SearchFirst([]byte("missing"))
	require.ErrorIs(t, err, storage.ErrKeyNotFound)
	require.NotErrorIs(t, err, storage.ErrImportSourceUnreadable)
	_, err = ps.Get([]byte("missing"))
	require.NotErrorIs(t, err, storage.ErrImportSourceUnreadable)
	require.NoError(t, ps.Close())
}

// A read that fails on an open import source database is reported by a miss in every persister,
// so the import stops as failed; a plain error from a persister is not.
func TestPruningStorer_FailedSourceReadIsReportedByMisses(t *testing.T) {
	t.Parallel()

	errRead := fmt.Errorf("%w: Epoch_0/id: file missing", storage.ErrImportSourceUnreadable)
	for _, tc := range []struct {
		name       string
		errGet     error
		unreadable bool
	}{
		{name: "failed source read", errGet: errRead, unreadable: true},
		{name: "other error", errGet: errors.New("closed")},
	} {
		args := getDefaultArgs()
		args.PersisterFactory = &mock.PersisterFactoryStub{
			CreateCalled: func(path string) (storage.Persister, error) {
				return &failingGetPersister{Persister: memorydb.New(), errGet: tc.errGet}, nil
			},
		}
		ps, err := pruning.NewPruningStorer(args)
		require.NoError(t, err)

		_, errSearch := ps.SearchFirst([]byte("key"))
		require.ErrorIs(t, errSearch, storage.ErrKeyNotFound, tc.name)
		_, errGet := ps.Get([]byte("key"))
		_, errFromEpoch := ps.GetFromEpoch([]byte("key"), 0)
		for _, errLookup := range []error{errSearch, errGet, errFromEpoch} {
			require.Equal(t, tc.unreadable, errors.Is(errLookup, storage.ErrImportSourceUnreadable), "%s: %v", tc.name, errLookup)
		}
		require.NoError(t, ps.Close())
	}
}

// failingGetPersister fails every Get with errGet.
type failingGetPersister struct {
	storage.Persister
	errGet error
}

func (fgp *failingGetPersister) Get(_ []byte) ([]byte, error) {
	return nil, fgp.errGet
}
