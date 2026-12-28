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
	"github.com/klever-io/klever-go/data/block"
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
	key := fmt.Sprintf(epochPathFormat, expectedEpoch)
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
	key0 := []byte(keyEpoch0)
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

type closeFailingPersister struct {
	storage.Persister
	err error
}

func (cfp *closeFailingPersister) Close() error {
	return errors.Join(cfp.Persister.Close(), cfp.err)
}

func closeFailingSerialDBFactory(errClose error) *mock.PersisterFactoryStub {
	return &mock.PersisterFactoryStub{
		CreateCalled: func(path string) (storage.Persister, error) {
			db, err := leveldb.NewSerialDB(path, 1, 20, 10)
			if err != nil {
				return nil, err
			}

			return &closeFailingPersister{Persister: db, err: errClose}, nil
		},
	}
}

type removeFailingPersister struct {
	storage.Persister
	err error
}

func (rfp *removeFailingPersister) Remove(_ []byte) error {
	return rfp.err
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
	onGet     func()
	onRemove  func()
}

func (ctp *closeTrackingPersister) Remove(key []byte) error {
	ctp.mut.Lock()
	onRemove := ctp.onRemove
	ctp.mut.Unlock()
	if onRemove != nil {
		onRemove()
	}

	return ctp.Persister.Remove(key)
}

func (ctp *closeTrackingPersister) Get(key []byte) ([]byte, error) {
	ctp.mut.Lock()
	onGet := ctp.onGet
	ctp.mut.Unlock()
	if onGet != nil {
		onGet()
	}

	return ctp.Persister.Get(key)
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

// newLevelDBStorerArgs returns the args of a storer whose epochs are LevelDB databases on disk, under
// a directory of the test: a database opened twice fails, as on a node.
func newLevelDBStorerArgs(t *testing.T, numOfActivePersisters uint32, numOfEpochsToKeep uint32) *pruning.StorerArgs {
	t.Helper()

	dir := t.TempDir()
	args := getDefaultArgsSerialDB()
	args.PathManager = &mock.PathManagerStub{PathForEpochCalled: func(epoch uint32, identifier string) string {
		return filepath.Join(dir, fmt.Sprintf(epochPathFormat, epoch), identifier)
	}}
	args.NumOfActivePersisters = numOfActivePersisters
	args.NumOfEpochsToKeep = numOfEpochsToKeep

	return args
}

// putInCurrentEpoch stores the pair in the given epoch, which must be open, and leaves it set as the
// epoch of the next Put calls
func putInCurrentEpoch(t *testing.T, ps *pruning.PruningStorer, epoch uint32, key []byte, val []byte) {
	t.Helper()

	ps.SetEpochForPutOperation(epoch)
	require.NoError(t, ps.Put(key, val))
}

// A rollback across an epoch-start block puts an epoch that was already closed back in the active
// window. Its database is opened again and used: it is readable and writable, and it is closed again
// once the window moves forward.
func TestPruningStorer_RollbackAcrossEpochStartReopensTheClosedEpoch(t *testing.T) {
	t.Parallel()

	ps, err := pruning.NewPruningStorer(newLevelDBStorerArgs(t, 2, 4))
	require.NoError(t, err)
	t.Cleanup(func() { _ = ps.Close() })

	key0, val0 := []byte(keyEpoch0), []byte(valueEpoch0)
	key1, val1 := []byte("key_ep1"), []byte("value_ep1")
	key2, val2 := []byte("key_ep2"), []byte("value_ep2")

	putInCurrentEpoch(t, ps, 0, key0, val0)
	require.NoError(t, ps.ChangeEpochSimple(1))
	putInCurrentEpoch(t, ps, 1, key1, val1)
	require.NoError(t, ps.ChangeEpochSimple(2))
	putInCurrentEpoch(t, ps, 2, key2, val2)
	require.Equal(t, []uint32{2, 1}, ps.GetActivePersistersEpochs())

	// the rollback: epoch 1 is the current one again, and epoch 0 is back in the window
	require.NoError(t, ps.ChangeEpochSimple(1))
	require.Equal(t, []uint32{1, 0}, ps.GetActivePersistersEpochs())
	ps.ClearCache()

	got, err := ps.Get(key0)
	require.NoError(t, err, "the reopened epoch is read through the active window")
	require.Equal(t, val0, got)
	got, err = ps.SearchFirst(key0)
	require.NoError(t, err)
	require.Equal(t, val0, got)
	require.NoError(t, ps.Has(key0))

	ps.ClearCache()
	got, err = ps.GetFromEpoch(key0, 0)
	require.NoError(t, err, "the reopened epoch is read by its number")
	require.Equal(t, val0, got)

	ps.ClearCache()
	got, err = ps.GetFromEpoch(key2, 2)
	require.NoError(t, err, "the epoch the rollback left is still read by its number")
	require.Equal(t, val2, got)

	keyNew, valNew := []byte("key_after_rollback"), []byte("value_after_rollback")
	require.NoError(t, ps.PutInEpoch(keyNew, valNew, 0), "the reopened epoch is written")
	ps.ClearCache()
	got, err = ps.Get(keyNew)
	require.NoError(t, err)
	require.Equal(t, valNew, got)

	// the chain moves on: epoch 0 leaves the window and is closed, so it can be opened by its number
	require.NoError(t, ps.ChangeEpochSimple(2))
	require.Equal(t, []uint32{2, 1}, ps.GetActivePersistersEpochs())
	ps.ClearCache()

	got, err = ps.GetFromEpoch(keyNew, 0)
	require.NoError(t, err, "what was written to the reopened epoch is on disk")
	require.Equal(t, valNew, got)
	got, err = ps.Get(key2)
	require.NoError(t, err)
	require.Equal(t, val2, got)
	got, err = ps.Get(key1)
	require.NoError(t, err)
	require.Equal(t, val1, got)
}

// Readers of an epoch outside the active window each open its database for one read. They take
// turns, so none of them finds the database held by another, and none of them is disturbed by a
// rollback that puts the epoch back in the window meanwhile.
func TestPruningStorer_ClosedEpochReadersTakeTurnsAndSurviveAReopen(t *testing.T) {
	t.Parallel()

	ps, err := pruning.NewPruningStorer(newLevelDBStorerArgs(t, 2, 4))
	require.NoError(t, err)
	t.Cleanup(func() { _ = ps.Close() })

	key0, val0 := []byte(keyEpoch0), []byte(valueEpoch0)
	putInCurrentEpoch(t, ps, 0, key0, val0)
	require.NoError(t, ps.ChangeEpochSimple(1))
	require.NoError(t, ps.ChangeEpochSimple(2))
	require.Equal(t, []uint32{2, 1}, ps.GetActivePersistersEpochs())

	const numReaders = 4
	const numReads = 10
	halfway := make(chan struct{})
	errs := make(chan error, numReaders*numReads)
	wg := sync.WaitGroup{}
	for reader := 0; reader < numReaders; reader++ {
		wg.Add(1)
		go func(reader int) {
			defer wg.Done()

			for read := 0; read < numReads; read++ {
				if reader == 0 && read == numReads/2 {
					close(halfway)
				}

				ps.ClearCache()
				got, errGet := ps.GetFromEpoch(key0, 0)
				if errGet != nil {
					errs <- errGet
					continue
				}
				if string(got) != string(val0) {
					errs <- fmt.Errorf("read %q, stored %q", got, val0)
				}

				errPut := ps.PutInEpoch([]byte(fmt.Sprintf("key_%d_%d", reader, read)), val0, 0)
				if errPut != nil {
					errs <- errPut
				}
			}
		}(reader)
	}

	<-halfway
	require.NoError(t, ps.ChangeEpochSimple(1), "the rollback reopens epoch 0 under the readers")

	wg.Wait()
	close(errs)
	for errRead := range errs {
		require.NoError(t, errRead)
	}
	require.Equal(t, []uint32{1, 0}, ps.GetActivePersistersEpochs())
}

// trackedPersisters hands out one close-tracking persister per path, and the same one, open again,
// when the path is opened again. Opening a path that is still open fails at once, as a LevelDB
// database does when it is not retried. Once errOpen is set, every open fails with it.
var errTrackedAlreadyOpen = errors.New("database is already open")

const (
	keyEpoch0       = "key_ep0"
	valueEpoch0     = "value_ep0"
	epochPathFormat = "Epoch_%d"
)

type trackedPersisters struct {
	mut     sync.Mutex
	byPath  map[string]*closeTrackingPersister
	errOpen error
	// errOpenByPath fails the opens of single paths
	errOpenByPath map[string]error
}

// failOpensOf makes every open of the epoch's database fail with err; nil lets it open again
func (tp *trackedPersisters) failOpensOf(epoch uint32, err error) {
	tp.mut.Lock()
	defer tp.mut.Unlock()

	if tp.errOpenByPath == nil {
		tp.errOpenByPath = make(map[string]error)
	}
	tp.errOpenByPath[fmt.Sprintf(epochPathFormat, epoch)] = err
}

func (tp *trackedPersisters) failOpens(err error) {
	tp.mut.Lock()
	tp.errOpen = err
	tp.mut.Unlock()
}

func (tp *trackedPersisters) create(path string) (storage.Persister, error) {
	tp.mut.Lock()
	defer tp.mut.Unlock()

	if tp.errOpen != nil {
		return nil, tp.errOpen
	}
	if errPath := tp.errOpenByPath[path]; errPath != nil {
		return nil, errPath
	}
	if tp.byPath == nil {
		tp.byPath = make(map[string]*closeTrackingPersister)
	}
	persister, ok := tp.byPath[path]
	if !ok {
		persister = &closeTrackingPersister{Persister: memorydb.New(), closed: true}
		tp.byPath[path] = persister
	}
	persister.mut.Lock()
	defer persister.mut.Unlock()

	if !persister.closed {
		return nil, fmt.Errorf("%w: %s", errTrackedAlreadyOpen, path)
	}
	persister.closed = false

	return persister, nil
}

// holdReads makes the next read of the epoch's database wait inside it. reading is closed when
// that read has started; release lets it, and every later read, go on.
func (tp *trackedPersisters) holdReads(t *testing.T, epoch uint32) (reading <-chan struct{}, release func()) {
	t.Helper()

	tp.mut.Lock()
	persister, ok := tp.byPath[fmt.Sprintf(epochPathFormat, epoch)]
	tp.mut.Unlock()
	require.True(t, ok, "epoch %d was never opened", epoch)

	started := make(chan struct{})
	released := make(chan struct{})
	var startOnce, releaseOnce sync.Once

	persister.mut.Lock()
	persister.onGet = func() {
		startOnce.Do(func() { close(started) })
		<-released
	}
	persister.mut.Unlock()

	return started, func() { releaseOnce.Do(func() { close(released) }) }
}

// beforeRemove runs fn at the start of every removal from the epoch's database
func (tp *trackedPersisters) beforeRemove(t *testing.T, epoch uint32, fn func()) {
	t.Helper()

	tp.mut.Lock()
	persister, ok := tp.byPath[fmt.Sprintf(epochPathFormat, epoch)]
	tp.mut.Unlock()
	require.True(t, ok, "epoch %d was never opened", epoch)

	persister.mut.Lock()
	persister.onRemove = fn
	persister.mut.Unlock()
}

func (tp *trackedPersisters) isClosed(t *testing.T, epoch uint32) bool {
	t.Helper()

	tp.mut.Lock()
	persister, ok := tp.byPath[fmt.Sprintf(epochPathFormat, epoch)]
	tp.mut.Unlock()
	require.True(t, ok, "epoch %d was never opened", epoch)

	persister.mut.Lock()
	defer persister.mut.Unlock()

	return persister.closed
}

func newTrackedStorer(t *testing.T, numOfActivePersisters uint32, numOfEpochsToKeep uint32) (*pruning.PruningStorer, *trackedPersisters) {
	t.Helper()

	tracked := &trackedPersisters{}
	args := getDefaultArgs()
	args.PathManager = &mock.PathManagerStub{PathForEpochCalled: func(epoch uint32, _ string) string {
		return fmt.Sprintf(epochPathFormat, epoch)
	}}
	args.PersisterFactory = &mock.PersisterFactoryStub{CreateCalled: tracked.create}
	args.NumOfActivePersisters = numOfActivePersisters
	args.NumOfEpochsToKeep = numOfEpochsToKeep

	ps, err := pruning.NewPruningStorer(args)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ps.Close() })

	return ps, tracked
}

// When the active window was kept longer than its size, the next epoch change closes every epoch
// past the limit, not only the first one.
func TestPruningStorer_EveryEpochPastTheActiveLimitIsClosed(t *testing.T) {
	t.Parallel()

	ps, tracked := newTrackedStorer(t, 2, 6)

	// a prepare header naming epoch 0 keeps the older epochs active, as for a stuck shard; it is
	// read only when the epoch-start header is not a block
	require.NoError(t, ps.PrepareChangeEpoch(&block.Block{Header: &block.BlockHeader{Epoch: 0}}))
	require.NoError(t, ps.ChangeEpoch(&mock.HeaderHandlerStub{EpochField: 1}))
	require.NoError(t, ps.ChangeEpoch(&mock.HeaderHandlerStub{EpochField: 2}))
	require.Equal(t, []uint32{2, 1, 0}, ps.GetActivePersistersEpochs())

	// a prepare header past the window lets it shrink again
	require.NoError(t, ps.PrepareChangeEpoch(&block.Block{Header: &block.BlockHeader{Epoch: 100}}))
	require.NoError(t, ps.ChangeEpoch(&mock.HeaderHandlerStub{EpochField: 3}))
	require.Equal(t, []uint32{3, 2}, ps.GetActivePersistersEpochs())

	require.True(t, tracked.isClosed(t, 1), "epoch 1 left the window open")
	require.True(t, tracked.isClosed(t, 0), "epoch 0 left the window open")
	require.False(t, tracked.isClosed(t, 2))
	require.False(t, tracked.isClosed(t, 3))
}

// An epoch that leaves the window stays under its own number, also when the epoch that pushed it
// out skipped numbers: no other epoch number starts answering with its data.
func TestPruningStorer_ClosedEpochKeepsItsNumberWhenEpochsAreSkipped(t *testing.T) {
	t.Parallel()

	ps, tracked := newTrackedStorer(t, 2, 6)
	key0, val0 := []byte(keyEpoch0), []byte(valueEpoch0)
	require.NoError(t, ps.Put(key0, val0))

	require.NoError(t, ps.ChangeEpochSimple(1))
	require.NoError(t, ps.ChangeEpochSimple(4))
	require.Equal(t, []uint32{4, 1}, ps.GetActivePersistersEpochs())
	require.True(t, tracked.isClosed(t, 0))
	ps.ClearCache()

	got, err := ps.GetFromEpoch(key0, 0)
	require.NoError(t, err)
	require.Equal(t, val0, got)

	ps.ClearCache()
	_, err = ps.GetFromEpoch(key0, 2)
	require.Error(t, err, "epoch 2 was never created, and must not answer with the data of epoch 0")
}

// A read that fails in a persister is reported by the miss it causes, so a database that cannot be
// read does not look like a key that was never stored. A key that is only missing reads as before.
func TestPruningStorer_FailedReadIsReportedAsTheCauseOfAMiss(t *testing.T) {
	t.Parallel()

	key := []byte("key")
	errRead := errors.New("input/output error")

	t.Run("failed read", func(t *testing.T) {
		t.Parallel()

		args := getDefaultArgs()
		args.PersisterFactory = &mock.PersisterFactoryStub{
			CreateCalled: func(path string) (storage.Persister, error) {
				return &failingGetPersister{Persister: memorydb.New(), errGet: errRead}, nil
			},
		}
		ps, err := pruning.NewPruningStorer(args)
		require.NoError(t, err)

		_, err = ps.Get(key)
		require.ErrorIs(t, err, errRead)
		require.ErrorContains(t, err, fmt.Sprintf("key %x not found in id", key))
		_, err = ps.SearchFirst(key)
		require.ErrorIs(t, err, errRead)
		require.ErrorIs(t, err, storage.ErrKeyNotFound)
		_, err = ps.GetFromEpoch(key, 0)
		require.ErrorIs(t, err, errRead)
	})

	t.Run("missing key", func(t *testing.T) {
		t.Parallel()

		// a database on disk, which reports a missing key as storage.ErrKeyNotFound
		ps, err := pruning.NewPruningStorer(newLevelDBStorerArgs(t, 2, 4))
		require.NoError(t, err)
		t.Cleanup(func() { _ = ps.Close() })

		_, err = ps.Get(key)
		require.EqualError(t, err, fmt.Sprintf("key %x not found in id", key))
		_, err = ps.GetFromEpoch(key, 0)
		require.EqualError(t, err, fmt.Sprintf("key %x not found in id", key))
		_, err = ps.SearchFirst(key)
		require.ErrorIs(t, err, storage.ErrKeyNotFound)
		require.NotContains(t, err.Error(), ": key not found", "a plain miss names no cause")
	})
}

// A rollback leaves the epoch the chain was in open outside the active window. Closing the storer
// closes it too, so nothing it buffered is lost and its database is not left held.
func TestPruningStorer_CloseClosesTheEpochARollbackLeftOpen(t *testing.T) {
	t.Parallel()

	ps, tracked := newTrackedStorer(t, 2, 6)
	require.NoError(t, ps.ChangeEpochSimple(1))
	require.NoError(t, ps.ChangeEpochSimple(2))
	require.NoError(t, ps.ChangeEpochSimple(1))
	require.Equal(t, []uint32{1, 0}, ps.GetActivePersistersEpochs())
	require.False(t, tracked.isClosed(t, 2))

	require.NoError(t, ps.Close())

	for epoch := uint32(0); epoch <= 2; epoch++ {
		require.True(t, tracked.isClosed(t, epoch), "epoch %d is open after Close", epoch)
	}
}

// When older epochs are kept active for a stuck shard, an epoch that was already closed is opened
// again and read through the active window.
func TestPruningStorer_ExtendingTheActiveWindowReopensTheClosedEpoch(t *testing.T) {
	t.Parallel()

	ps, err := pruning.NewPruningStorer(newLevelDBStorerArgs(t, 2, 6))
	require.NoError(t, err)
	t.Cleanup(func() { _ = ps.Close() })

	key0, val0 := []byte(keyEpoch0), []byte(valueEpoch0)
	putInCurrentEpoch(t, ps, 0, key0, val0)
	require.NoError(t, ps.ChangeEpochSimple(1))
	require.NoError(t, ps.ChangeEpochSimple(2))
	require.Equal(t, []uint32{2, 1}, ps.GetActivePersistersEpochs())

	// the prepare header names epoch 0 as the oldest one to keep; it is read only when the
	// epoch-start header is not a block
	require.NoError(t, ps.PrepareChangeEpoch(&block.Block{Header: &block.BlockHeader{Epoch: 0}}))
	require.NoError(t, ps.ChangeEpoch(&mock.HeaderHandlerStub{EpochField: 3}))
	require.Equal(t, []uint32{3, 2, 1, 0}, ps.GetActivePersistersEpochs())
	ps.ClearCache()

	// SearchFirst walks every active epoch; Get stops at the configured number of them
	got, err := ps.SearchFirst(key0)
	require.NoError(t, err, "the reopened epoch is read through the active window")
	require.Equal(t, val0, got)
	require.NoError(t, ps.Has(key0))
	ps.ClearCache()
	got, err = ps.GetFromEpoch(key0, 0)
	require.NoError(t, err)
	require.Equal(t, val0, got)
}

func TestPruningStorer_EpochWithAFailedCloseIsReadByOpeningItAgain(t *testing.T) {
	t.Parallel()

	errClose := errors.New("close failed")
	args := newLevelDBStorerArgs(t, 1, 6)
	args.PersisterFactory = closeFailingSerialDBFactory(errClose)
	ps, err := pruning.NewPruningStorer(args)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ps.Close() })

	key0, val0 := []byte(keyEpoch0), []byte(valueEpoch0)
	putInCurrentEpoch(t, ps, 0, key0, val0)
	require.ErrorIs(t, ps.ChangeEpochSimple(1), errClose)
	require.Equal(t, []uint32{1}, ps.GetActivePersistersEpochs())
	ps.ClearCache()

	got, err := ps.GetFromEpoch(key0, 0)
	require.NoError(t, err)
	require.Equal(t, val0, got)
}

func TestPruningStorer_OldEpochIsDestroyedWhenClosingAnEpochFails(t *testing.T) {
	t.Parallel()

	errClose := errors.New("close failed")
	args := newLevelDBStorerArgs(t, 1, 2)
	args.CleanOldEpochsData = true
	args.PersisterFactory = closeFailingSerialDBFactory(errClose)
	ps, err := pruning.NewPruningStorer(args)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ps.Close() })

	putInCurrentEpoch(t, ps, 0, []byte(keyEpoch0), []byte(valueEpoch0))
	require.ErrorIs(t, ps.ChangeEpochSimple(1), errClose)
	epoch0Path := args.PathManager.PathForEpoch(0, args.Identifier)
	_, err = os.Stat(epoch0Path)
	require.NoError(t, err)

	require.ErrorIs(t, ps.ChangeEpochSimple(2), errClose)
	require.Equal(t, []uint32{2}, ps.GetActivePersistersEpochs())
	_, err = os.Stat(epoch0Path)
	require.True(t, os.IsNotExist(err))
}

func TestPruningStorer_WriteToAClosedEpochFailsOnlyWhenItsBatchIsNotWritten(t *testing.T) {
	t.Parallel()

	errClose := errors.New("close failed")
	newStorerWithClosedEpoch := func(t *testing.T, err error) *pruning.PruningStorer {
		args := newLevelDBStorerArgs(t, 1, 6)
		args.PersisterFactory = closeFailingSerialDBFactory(err)
		ps, errNew := pruning.NewPruningStorer(args)
		require.NoError(t, errNew)
		t.Cleanup(func() { _ = ps.Close() })

		putInCurrentEpoch(t, ps, 0, []byte(keyEpoch0), []byte(valueEpoch0))
		require.ErrorIs(t, ps.ChangeEpochSimple(1), errClose)
		require.Equal(t, []uint32{1}, ps.GetActivePersistersEpochs())

		return ps
	}
	key, val := []byte("key"), []byte("value")

	t.Run("the batch is written and the close fails", func(t *testing.T) {
		t.Parallel()

		ps := newStorerWithClosedEpoch(t, errClose)
		require.NoError(t, ps.PutInEpoch(key, val, 0))
		require.NoError(t, ps.RemoveFromEpoch([]byte(keyEpoch0), 0))

		ps.ClearCache()
		got, err := ps.GetFromEpoch(key, 0)
		require.NoError(t, err)
		require.Equal(t, val, got)
		_, err = ps.GetFromEpoch([]byte(keyEpoch0), 0)
		require.Error(t, err)
	})

	t.Run("the batch is not written", func(t *testing.T) {
		t.Parallel()

		ps := newStorerWithClosedEpoch(t, fmt.Errorf("%w: %w", storage.ErrBatchNotWritten, errClose))
		require.ErrorIs(t, ps.PutInEpoch(key, val, 0), errClose)
		_, err := ps.Get(key)
		require.Error(t, err)
		require.ErrorIs(t, ps.RemoveFromEpoch([]byte(keyEpoch0), 0), errClose)
	})
}

func TestPruningStorer_RemoveRefusedByTheNewestEpochIsReported(t *testing.T) {
	t.Parallel()

	errRemove := errors.New("remove refused")
	args := getDefaultArgs()
	args.PathManager = &mock.PathManagerStub{PathForEpochCalled: func(epoch uint32, identifier string) string {
		return filepath.Join(fmt.Sprintf(epochPathFormat, epoch), identifier)
	}}
	newestEpochPath := args.PathManager.PathForEpoch(1, args.Identifier)
	args.PersisterFactory = &mock.PersisterFactoryStub{
		CreateCalled: func(path string) (storage.Persister, error) {
			if path == newestEpochPath {
				return &removeFailingPersister{Persister: memorydb.New(), err: errRemove}, nil
			}

			return memorydb.New(), nil
		},
	}
	ps, err := pruning.NewPruningStorer(args)
	require.NoError(t, err)
	require.NoError(t, ps.ChangeEpochSimple(1))
	require.Equal(t, []uint32{1, 0}, ps.GetActivePersistersEpochs())

	key, val := []byte("key"), []byte("value")
	putInCurrentEpoch(t, ps, 1, key, val)

	require.ErrorIs(t, ps.Remove(key), errRemove)
	ps.ClearCache()
	got, err := ps.Get(key)
	require.NoError(t, err)
	require.Equal(t, val, got)
}

// A rollback that cannot open the epoch it puts back in the window fails, and leaves the active
// window as it was. An import source that cannot be read is then reported by every later miss. The
// failed attempt leaves the epoch closed, so the same rollback succeeds once the epoch opens again.
func TestPruningStorer_RollbackFailsWhenTheClosedEpochCannotBeReopened(t *testing.T) {
	t.Parallel()

	ps, tracked := newTrackedStorer(t, 2, 6)
	key0, val0 := []byte(keyEpoch0), []byte(valueEpoch0)
	putInCurrentEpoch(t, ps, 0, key0, val0)
	require.NoError(t, ps.ChangeEpochSimple(1))
	require.NoError(t, ps.ChangeEpochSimple(2))
	require.Equal(t, []uint32{2, 1}, ps.GetActivePersistersEpochs())

	errOpen := fmt.Errorf("%w: Epoch_0: damaged", storage.ErrImportSourceUnreadable)
	tracked.failOpens(errOpen)

	err := ps.ChangeEpochSimple(1)
	require.ErrorIs(t, err, errOpen)
	require.Equal(t, []uint32{2, 1}, ps.GetActivePersistersEpochs())
	require.True(t, tracked.isClosed(t, 0))

	_, err = ps.SearchFirst([]byte("missing"))
	require.ErrorIs(t, err, storage.ErrKeyNotFound)
	require.ErrorIs(t, err, storage.ErrImportSourceUnreadable)

	tracked.failOpens(nil)
	require.NoError(t, ps.ChangeEpochSimple(1))
	require.Equal(t, []uint32{1, 0}, ps.GetActivePersistersEpochs())
	require.False(t, tracked.isClosed(t, 0))
	ps.ClearCache()

	got, err := ps.Get(key0)
	require.NoError(t, err, "the epoch whose reopen failed is read once it opens")
	require.Equal(t, val0, got)
}

// A closed epoch that cannot be opened for one read fails that read alone: the next read of the
// same epoch opens it, and so does a rollback that puts it back in the active window.
func TestPruningStorer_FailedOpenOfAClosedEpochDoesNotHoldIt(t *testing.T) {
	t.Parallel()

	ps, tracked := newTrackedStorer(t, 1, 6)
	key0, val0 := []byte(keyEpoch0), []byte(valueEpoch0)
	putInCurrentEpoch(t, ps, 0, key0, val0)
	require.NoError(t, ps.ChangeEpochSimple(1))
	require.True(t, tracked.isClosed(t, 0))
	ps.ClearCache()

	errOpen := errors.New("too many open files")
	tracked.failOpens(errOpen)
	_, err := ps.GetFromEpoch(key0, 0)
	require.ErrorIs(t, err, errOpen)
	require.ErrorIs(t, ps.PutInEpoch([]byte("key"), []byte("value"), 0), errOpen)

	tracked.failOpens(nil)
	done := make(chan struct{})
	go func() {
		defer close(done)

		got, errGet := ps.GetFromEpoch(key0, 0)
		assert.NoError(t, errGet)
		assert.Equal(t, val0, got)
		assert.NoError(t, ps.RemoveFromEpoch([]byte("absent"), 0))
		assert.NoError(t, ps.ChangeEpochSimple(0))
	}()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		require.Fail(t, "the epoch is still held by the open that failed")
	}
	require.Equal(t, []uint32{0}, ps.GetActivePersistersEpochs())
}

// When persisters fail a read in different ways, an import source that cannot be read is the cause
// the miss reports, whichever persister is read first: the import stops on it.
func TestPruningStorer_UnreadableSourceIsTheCauseKeptAmongFailedReads(t *testing.T) {
	t.Parallel()

	errPlain := errors.New("closed")
	errUnreadable := fmt.Errorf("%w: Epoch_0/id: file missing", storage.ErrImportSourceUnreadable)

	for _, tc := range []struct {
		name          string
		errNewest     error
		errOlder      error
		causeReported error
	}{
		{name: "unreadable in the older epoch", errNewest: errPlain, errOlder: errUnreadable, causeReported: errUnreadable},
		{name: "unreadable in the newest epoch", errNewest: errUnreadable, errOlder: errPlain, causeReported: errUnreadable},
		{name: "plain failures: the first one read", errNewest: errPlain, errOlder: errors.New("other"), causeReported: errPlain},
	} {
		args := getDefaultArgs()
		args.NumOfActivePersisters = 2
		args.NumOfEpochsToKeep = 4
		args.PathManager = &mock.PathManagerStub{PathForEpochCalled: func(epoch uint32, _ string) string {
			return fmt.Sprintf(epochPathFormat, epoch)
		}}
		args.PersisterFactory = &mock.PersisterFactoryStub{
			CreateCalled: func(path string) (storage.Persister, error) {
				errGet := tc.errOlder
				if path == "Epoch_1" {
					errGet = tc.errNewest
				}
				return &failingGetPersister{Persister: memorydb.New(), errGet: errGet}, nil
			},
		}
		ps, err := pruning.NewPruningStorer(args)
		require.NoError(t, err)
		require.NoError(t, ps.ChangeEpochSimple(1))
		require.Equal(t, []uint32{1, 0}, ps.GetActivePersistersEpochs(), tc.name)

		_, errGet := ps.Get([]byte("key"))
		_, errSearch := ps.SearchFirst([]byte("key"))
		for _, errLookup := range []error{errGet, errSearch} {
			require.ErrorIs(t, errLookup, tc.causeReported, tc.name)
			require.Equal(t,
				errors.Is(tc.causeReported, storage.ErrImportSourceUnreadable),
				errors.Is(errLookup, storage.ErrImportSourceUnreadable),
				"%s: %v", tc.name, errLookup,
			)
		}
	}
}

// When the chain moves on after a rollback, the epoch the rollback reopened leaves the active
// window again and is closed again.
func TestPruningStorer_EpochReopenedByARollbackIsClosedWhenTheChainMovesOn(t *testing.T) {
	t.Parallel()

	ps, tracked := newTrackedStorer(t, 2, 6)
	require.NoError(t, ps.ChangeEpochSimple(1))
	require.NoError(t, ps.ChangeEpochSimple(2))
	require.Equal(t, []uint32{2, 1}, ps.GetActivePersistersEpochs())
	require.True(t, tracked.isClosed(t, 0))

	require.NoError(t, ps.ChangeEpochSimple(1))
	require.Equal(t, []uint32{1, 0}, ps.GetActivePersistersEpochs())
	require.False(t, tracked.isClosed(t, 0), "the rollback reopens epoch 0")

	require.NoError(t, ps.ChangeEpochSimple(2))
	require.Equal(t, []uint32{2, 1}, ps.GetActivePersistersEpochs())
	require.True(t, tracked.isClosed(t, 0), "epoch 0 left the window open")
	require.False(t, tracked.isClosed(t, 1))
	require.False(t, tracked.isClosed(t, 2))
}

// A rollback that reopens a closed epoch waits for the reader that has it open at that moment.
// The databases here refuse a second open at once, so a reopen that did not wait would fail.
func TestPruningStorer_ReopenWaitsForTheReaderThatHasTheClosedEpochOpen(t *testing.T) {
	t.Parallel()

	ps, tracked := newTrackedStorer(t, 2, 6)
	key0, val0 := []byte(keyEpoch0), []byte(valueEpoch0)
	putInCurrentEpoch(t, ps, 0, key0, val0)
	require.NoError(t, ps.ChangeEpochSimple(1))
	require.NoError(t, ps.ChangeEpochSimple(2))
	require.True(t, tracked.isClosed(t, 0))
	ps.ClearCache()

	reading, release := tracked.holdReads(t, 0)
	defer release()

	readDone := make(chan error, 1)
	go func() {
		got, errGet := ps.GetFromEpoch(key0, 0)
		if errGet == nil && string(got) != string(val0) {
			errGet = fmt.Errorf("read %q, stored %q", got, val0)
		}
		readDone <- errGet
	}()
	<-reading
	require.False(t, tracked.isClosed(t, 0), "the reader has epoch 0 open")

	rollbackDone := make(chan error, 1)
	go func() {
		rollbackDone <- ps.ChangeEpochSimple(1)
	}()

	select {
	case errRollback := <-rollbackDone:
		require.Fail(t, "the rollback did not wait for the reader", "it returned: %v", errRollback)
	case <-time.After(200 * time.Millisecond):
	}

	release()
	require.NoError(t, <-readDone)
	require.NoError(t, <-rollbackDone)
	require.Equal(t, []uint32{1, 0}, ps.GetActivePersistersEpochs())
	require.False(t, tracked.isClosed(t, 0))
}

// A rollback that reopens one epoch and then fails on the next closes the one it reopened: the
// active window was not changed, so that epoch would stay open outside it.
func TestPruningStorer_FailedRollbackClosesTheEpochsItReopened(t *testing.T) {
	t.Parallel()

	ps, tracked := newTrackedStorer(t, 3, 8)
	key1, val1 := []byte("key_ep1"), []byte("value_ep1")
	for epoch := uint32(1); epoch <= 4; epoch++ {
		require.NoError(t, ps.ChangeEpochSimple(epoch))
		if epoch == 1 {
			putInCurrentEpoch(t, ps, 1, key1, val1)
		}
	}
	require.Equal(t, []uint32{4, 3, 2}, ps.GetActivePersistersEpochs())
	require.True(t, tracked.isClosed(t, 1))
	require.True(t, tracked.isClosed(t, 0))

	errOpen := errors.New("too many open files")
	tracked.failOpensOf(0, errOpen)
	require.ErrorIs(t, ps.ChangeEpochSimple(2), errOpen)
	require.Equal(t, []uint32{4, 3, 2}, ps.GetActivePersistersEpochs())
	require.True(t, tracked.isClosed(t, 1), "epoch 1 was reopened and left open outside the window")
	require.True(t, tracked.isClosed(t, 0))

	tracked.failOpensOf(0, nil)
	require.NoError(t, ps.ChangeEpochSimple(2))
	require.Equal(t, []uint32{2, 1, 0}, ps.GetActivePersistersEpochs())
	require.False(t, tracked.isClosed(t, 1))
	require.False(t, tracked.isClosed(t, 0))
	ps.ClearCache()

	got, err := ps.GetFromEpoch(key1, 1)
	require.NoError(t, err, "the epoch the failed rollback closed again is read once it is reopened")
	require.Equal(t, val1, got)
}

// Extending the active window for a stuck shard reopens the older epochs one by one. When one of
// them fails, the ones already reopened are closed, and the next extension leaves no gap.
func TestPruningStorer_FailedExtensionClosesTheEpochsItReopened(t *testing.T) {
	t.Parallel()

	ps, tracked := newTrackedStorer(t, 1, 8)
	require.NoError(t, ps.ChangeEpochSimple(1))
	require.NoError(t, ps.ChangeEpochSimple(2))
	require.Equal(t, []uint32{2}, ps.GetActivePersistersEpochs())

	// a prepare header naming epoch 0 asks for every epoch back to it to stay active
	require.NoError(t, ps.PrepareChangeEpoch(&block.Block{Header: &block.BlockHeader{Epoch: 0}}))
	tracked.failOpensOf(0, errors.New("too many open files"))
	require.NoError(t, ps.ChangeEpoch(&mock.HeaderHandlerStub{EpochField: 3}))
	require.Equal(t, []uint32{3}, ps.GetActivePersistersEpochs(), "the window was not extended")
	require.True(t, tracked.isClosed(t, 1), "epoch 1 was reopened and left open outside the window")
	require.True(t, tracked.isClosed(t, 0))

	tracked.failOpensOf(0, nil)
	require.NoError(t, ps.ChangeEpoch(&mock.HeaderHandlerStub{EpochField: 4}))
	require.Equal(t, []uint32{4, 3, 2, 1, 0}, ps.GetActivePersistersEpochs())
	for epoch := uint32(0); epoch <= 4; epoch++ {
		require.False(t, tracked.isClosed(t, epoch), "epoch %d", epoch)
	}
}

// Removing a key from a closed epoch waits for the reader that has that epoch open, and the rest
// of the storer keeps working meanwhile.
func TestPruningStorer_RemoveFromAClosedEpochDoesNotHoldTheStorer(t *testing.T) {
	t.Parallel()

	ps, tracked := newTrackedStorer(t, 2, 6)
	key0, val0 := []byte(keyEpoch0), []byte(valueEpoch0)
	putInCurrentEpoch(t, ps, 0, key0, val0)
	require.NoError(t, ps.ChangeEpochSimple(1))
	require.NoError(t, ps.ChangeEpochSimple(2))
	require.True(t, tracked.isClosed(t, 0))
	ps.SetEpochForPutOperation(2)
	ps.ClearCache()

	reading, release := tracked.holdReads(t, 0)
	defer release()

	readDone := make(chan error, 1)
	go func() {
		_, errGet := ps.GetBulkFromEpoch([][]byte{key0}, 0)
		readDone <- errGet
	}()
	<-reading

	removeDone := make(chan error, 1)
	go func() {
		removeDone <- ps.RemoveFromEpoch(key0, 0)
	}()

	// the removal waits for the reader; writes and reads of the active epochs do not wait for it.
	// They run a few times, so that some of them start after the removal is waiting.
	usersDone := make(chan error, 1)
	go func() {
		var errUse error
		for i := 0; i < 20 && errUse == nil; i++ {
			keyNew, valNew := []byte(fmt.Sprintf("key_ep2_%d", i)), []byte("value_ep2")
			errUse = ps.Put(keyNew, valNew)
			if errUse == nil {
				_, errUse = ps.Get(keyNew)
			}
			time.Sleep(10 * time.Millisecond)
		}
		usersDone <- errUse
	}()
	select {
	case errUse := <-usersDone:
		require.NoError(t, errUse)
	case <-time.After(10 * time.Second):
		require.Fail(t, "the storer is held while a removal waits for a closed epoch")
	}
	select {
	case errRemove := <-removeDone:
		require.Fail(t, "the removal did not wait for the reader", "it returned: %v", errRemove)
	default:
	}

	release()
	require.NoError(t, <-readDone)
	require.NoError(t, <-removeDone)
	ps.ClearCache()

	_, err := ps.GetFromEpoch(key0, 0)
	require.Error(t, err, "the key is gone from the closed epoch")
}

// RemoveFromEpoch releases the storer while it removes from a closed epoch. A value that reaches
// the cache in that time, as from a Get after the epoch became active again, does not outlive
// the removal.
func TestPruningStorer_RemoveFromAClosedEpochClearsWhatWasCachedMeanwhile(t *testing.T) {
	t.Parallel()

	ps, tracked := newTrackedStorer(t, 2, 6)
	key0, val0 := []byte(keyEpoch0), []byte(valueEpoch0)
	putInCurrentEpoch(t, ps, 0, key0, val0)
	require.NoError(t, ps.ChangeEpochSimple(1))
	require.NoError(t, ps.ChangeEpochSimple(2))
	require.True(t, tracked.isClosed(t, 0))
	ps.ClearCache()

	// the value is cached after the storer was released and before the epoch loses the key
	tracked.beforeRemove(t, 0, func() { ps.PutInCache(key0, val0) })

	require.NoError(t, ps.RemoveFromEpoch(key0, 0))

	_, err := ps.Get(key0)
	require.Error(t, err, "the removed value is not served from the cache")
}
