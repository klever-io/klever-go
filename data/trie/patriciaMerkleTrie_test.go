package trie_test

import (
	"bytes"
	"context"
	cryptoRand "crypto/rand"
	"encoding/base64"
	"fmt"
	"math"
	"math/rand"
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/crypto/hashing"
	"github.com/klever-io/klever-go/crypto/hashing/keccak"
	"github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/batch"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/trie"
	"github.com/klever-io/klever-go/network/p2p"
	"github.com/klever-io/klever-go/sharding"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/storage/storageUnit"
	"github.com/klever-io/klever-go/tools/marshal"
	"github.com/stretchr/testify/assert"
)

var emptyTrieHash = make([]byte, 32)

func emptyTrie() data.Trie {
	tr, _ := trie.NewTrie(getDefaultTrieParameters())

	return tr
}

func getDefaultTrieParameters() (data.StorageManager, marshal.Marshalizer, hashing.Hasher, uint) {
	db := mock.NewMemDbMock()
	marshalizer := &mock.ProtobufMarshalizerMock{}
	hasher := &mock.KeccakMock{}

	tempDir, _ := os.MkdirTemp("", strconv.Itoa(rand.Intn(100000)))

	cfg := config.DBConfig{
		FilePath:          tempDir,
		Type:              string(storageUnit.LvlDBSerial),
		BatchDelaySeconds: 1,
		MaxBatchSize:      1,
		MaxOpenFiles:      10,
	}
	generalCfg := config.TrieStorageManagerConfig{
		PruningBufferLen:   1000,
		SnapshotsBufferLen: 10,
		MaxSnapshots:       2,
	}

	evictionWaitingList, _ := mock.NewEvictionWaitingList(100, mock.NewMemDbMock(), marshalizer)
	trieStorageManager, _ := trie.NewTrieStorageManager(db, marshalizer, hasher, cfg, evictionWaitingList, generalCfg)
	maxTrieLevelInMemory := uint(5)

	return trieStorageManager, marshalizer, hasher, maxTrieLevelInMemory
}

func initTrieMultipleValues(nr int) (data.Trie, [][]byte) {
	tr := emptyTrie()

	var values [][]byte
	hsh := keccak.Keccak{}

	for i := 0; i < nr; i++ {
		values = append(values, hsh.Compute(fmt.Sprint(i)))
		_ = tr.Update(values[i], values[i])
	}

	return tr, values
}

func initTrie() data.Trie {
	tr := emptyTrie()
	_ = tr.Update([]byte("doe"), []byte("reindeer"))
	_ = tr.Update([]byte("dog"), []byte("puppy"))
	_ = tr.Update([]byte("ddog"), []byte("cat"))

	return tr
}

func TestNewTrieWithNilTrieStorage(t *testing.T) {
	t.Parallel()

	_, marshalizer, hasher, maxTrieLevelInMemory := getDefaultTrieParameters()
	tr, err := trie.NewTrie(nil, marshalizer, hasher, maxTrieLevelInMemory)

	assert.Nil(t, tr)
	assert.Equal(t, trie.ErrNilTrieStorage, err)
}

func TestNewTrieWithNilMarshalizer(t *testing.T) {
	t.Parallel()

	trieStorage, _, hasher, maxTrieLevelInMemory := getDefaultTrieParameters()
	tr, err := trie.NewTrie(trieStorage, nil, hasher, maxTrieLevelInMemory)

	assert.Nil(t, tr)
	assert.Equal(t, trie.ErrNilMarshalizer, err)
}

func TestNewTrieWithNilHasher(t *testing.T) {
	t.Parallel()

	trieStorage, marshalizer, _, maxTrieLevelInMemory := getDefaultTrieParameters()
	tr, err := trie.NewTrie(trieStorage, marshalizer, nil, maxTrieLevelInMemory)

	assert.Nil(t, tr)
	assert.Equal(t, trie.ErrNilHasher, err)
}

func TestNewTrieWithInvalidMaxTrieLevelInMemory(t *testing.T) {
	t.Parallel()

	trieStorage, marshalizer, hasher, _ := getDefaultTrieParameters()
	tr, err := trie.NewTrie(trieStorage, marshalizer, hasher, 0)

	assert.Nil(t, tr)
	assert.Equal(t, trie.ErrInvalidLevelValue, err)
}

func TestPatriciaMerkleTree_Get(t *testing.T) {
	t.Parallel()

	tr, val := initTrieMultipleValues(10000)

	for i := range val {
		v, _ := tr.Get(val[i])
		assert.Equal(t, val[i], v)
	}
}

func TestPatriciaMerkleTree_GetEmptyTrie(t *testing.T) {
	t.Parallel()

	tr := emptyTrie()

	val, err := tr.Get([]byte("dog"))
	assert.Nil(t, err)
	assert.Nil(t, val)
}

func TestPatriciaMerkleTree_Update(t *testing.T) {
	t.Parallel()

	tr := initTrie()

	newVal := []byte("doge")
	_ = tr.Update([]byte("dog"), newVal)

	val, _ := tr.Get([]byte("dog"))
	assert.Equal(t, newVal, val)
}

func TestPatriciaMerkleTree_UpdateEmptyVal(t *testing.T) {
	t.Parallel()

	tr := initTrie()
	var empty []byte

	_ = tr.Update([]byte("doe"), []byte{})

	v, _ := tr.Get([]byte("doe"))
	assert.Equal(t, empty, v)
}

func TestPatriciaMerkleTree_UpdateNotExisting(t *testing.T) {
	t.Parallel()

	tr := initTrie()

	_ = tr.Update([]byte("does"), []byte("this"))

	v, _ := tr.Get([]byte("does"))
	assert.Equal(t, []byte("this"), v)
}

func TestPatriciaMerkleTree_Delete(t *testing.T) {
	t.Parallel()

	tr := initTrie()
	var empty []byte

	_ = tr.Delete([]byte("doe"))

	v, _ := tr.Get([]byte("doe"))
	assert.Equal(t, empty, v)
}

func TestPatriciaMerkleTree_DeleteEmptyTrie(t *testing.T) {
	t.Parallel()

	tr := emptyTrie()

	err := tr.Delete([]byte("dog"))
	assert.Nil(t, err)
}

func TestPatriciaMerkleTree_Root(t *testing.T) {
	t.Parallel()

	tr := initTrie()

	root, err := tr.RootHash()
	assert.NotNil(t, root)
	assert.Nil(t, err)
}

func TestPatriciaMerkleTree_NilRoot(t *testing.T) {
	t.Parallel()

	tr := emptyTrie()

	root, err := tr.RootHash()
	assert.Nil(t, err)
	assert.Equal(t, emptyTrieHash, root)
}

func TestPatriciaMerkleTree_Consistency(t *testing.T) {
	t.Parallel()

	tr := initTrie()
	root1, _ := tr.RootHash()

	_ = tr.Update([]byte("dodge"), []byte("viper"))
	root2, _ := tr.RootHash()

	_ = tr.Delete([]byte("dodge"))
	root3, _ := tr.RootHash()

	assert.Equal(t, root1, root3)
	assert.NotEqual(t, root1, root2)
}

func TestPatriciaMerkleTrie_UpdateAndGetConcurrently(t *testing.T) {
	t.Parallel()

	tr := emptyTrie()
	nrInserts := 100
	wg := &sync.WaitGroup{}
	wg.Add(nrInserts)

	for i := 0; i < nrInserts; i++ {
		go func(index int) {
			err := tr.Update([]byte(strconv.Itoa(index)), []byte(strconv.Itoa(index)))
			assert.Nil(t, err)

			val, err := tr.Get([]byte(strconv.Itoa(index)))
			assert.Nil(t, err)
			assert.Equal(t, []byte(strconv.Itoa(index)), val)

			wg.Done()
		}(i)
	}
	wg.Wait()

	rootHash, _ := tr.RootHash()
	assert.NotEqual(t, emptyTrieHash, rootHash)

	wg.Add(nrInserts)
	for i := 0; i < nrInserts; i++ {
		go func(index int) {
			assert.Nil(t, tr.Delete([]byte(strconv.Itoa(index))))
			wg.Done()
		}(i)
	}
	wg.Wait()

	rootHash, _ = tr.RootHash()
	assert.Equal(t, emptyTrieHash, rootHash)
}

func TestPatriciaMerkleTree_Commit(t *testing.T) {
	t.Parallel()

	tr := initTrie()

	err := tr.Commit()
	assert.Nil(t, err)
}

func TestPatriciaMerkleTree_CommitCollapsesTrieOk(t *testing.T) {
	t.Parallel()

	tr := initTrie()

	_ = tr.Update([]byte("zebra"), []byte("zebra"))
	_ = tr.Update([]byte("doggo"), []byte("doggo"))
	_ = tr.Update([]byte("doggless"), []byte("doggless"))

	err := tr.Commit()
	assert.Nil(t, err)
}

func TestPatriciaMerkleTree_CommitAfterCommit(t *testing.T) {
	t.Parallel()

	tr := initTrie()

	_ = tr.Commit()
	err := tr.Commit()
	assert.Nil(t, err)
}

func TestPatriciaMerkleTree_CommitEmptyRoot(t *testing.T) {
	t.Parallel()

	tr := emptyTrie()

	err := tr.Commit()
	assert.Nil(t, err)
}

func TestPatriciaMerkleTree_GetAfterCommit(t *testing.T) {
	t.Parallel()

	tr := initTrie()

	err := tr.Commit()
	assert.Nil(t, err)

	val, err := tr.Get([]byte("dog"))
	assert.Equal(t, []byte("puppy"), val)
	assert.Nil(t, err)
}

func TestPatriciaMerkleTree_InsertAfterCommit(t *testing.T) {
	t.Parallel()

	tr1 := initTrie()
	tr2 := initTrie()

	err := tr1.Commit()
	assert.Nil(t, err)

	_ = tr1.Update([]byte("doge"), []byte("coin"))
	_ = tr2.Update([]byte("doge"), []byte("coin"))

	root1, _ := tr1.RootHash()
	root2, _ := tr2.RootHash()

	assert.Equal(t, root2, root1)
}

func TestPatriciaMerkleTree_DeleteAfterCommit(t *testing.T) {
	t.Parallel()

	tr1 := initTrie()
	tr2 := initTrie()

	err := tr1.Commit()
	assert.Nil(t, err)

	_ = tr1.Delete([]byte("dogglesworth"))
	_ = tr2.Delete([]byte("dogglesworth"))

	root1, _ := tr1.RootHash()
	root2, _ := tr2.RootHash()

	assert.Equal(t, root2, root1)
}

func TestPatriciaMerkleTrie_Recreate(t *testing.T) {
	t.Parallel()

	tr := initTrie()
	rootHash, _ := tr.RootHash()
	_ = tr.Commit()

	newTr, err := tr.Recreate(rootHash)
	assert.Nil(t, err)
	assert.NotNil(t, newTr)

	root, _ := newTr.RootHash()
	assert.Equal(t, rootHash, root)
}

func TestPatriciaMerkleTrie_RecreateWithInvalidRootHash(t *testing.T) {
	t.Parallel()

	tr := initTrie()

	newTr, err := tr.Recreate(nil)
	assert.Nil(t, err)
	root, _ := newTr.RootHash()
	assert.Equal(t, emptyTrieHash, root)
}

func TestPatriciaMerkleTrie_RecreateFromMainDb(t *testing.T) {
	t.Parallel()

	tr := initTrie()
	require.NoError(t, tr.Commit())
	rootHash, err := tr.RootHash()
	require.NoError(t, err)

	newTr, err := tr.RecreateFromMainDb(rootHash)
	require.NoError(t, err)
	root, err := newTr.RootHash()
	require.NoError(t, err)
	assert.Equal(t, rootHash, root)

	emptyTr, err := tr.RecreateFromMainDb(nil)
	require.NoError(t, err)
	root, err = emptyTr.RootHash()
	require.NoError(t, err)
	assert.Equal(t, emptyTrieHash, root)

	_, err = tr.RecreateFromMainDb([]byte("missing root"))
	assert.ErrorIs(t, err, trie.ErrHashNotFound)

	corrupt := []byte("corrupt root")
	require.NoError(t, tr.GetStorageManager().Database().Put(corrupt, []byte("not a node")))
	_, err = tr.RecreateFromMainDb(corrupt)
	assert.NotNil(t, err)
	assert.NotErrorIs(t, err, trie.ErrHashNotFound)
}

func TestPatriciaMerkleTrie_PruneAfterCancelPruneShouldFail(t *testing.T) {
	t.Parallel()

	tr := initTrie()
	_ = tr.Commit()
	rootHash, _ := tr.RootHash()

	_ = tr.Update([]byte("dog"), []byte("value of dog"))
	_ = tr.Commit()

	storageManager := tr.GetStorageManager()
	storageManager.CancelPrune(rootHash, data.OldRoot)
	storageManager.Prune(rootHash, data.OldRoot)

	newTr, err := tr.Recreate(rootHash)
	assert.Nil(t, err)
	assert.NotNil(t, newTr)
}

func TestPatriciaMerkleTrie_Prune(t *testing.T) {
	t.Parallel()

	tr, _ := trie.NewTrie(getDefaultTrieParameters())

	_ = tr.Update([]byte("doe"), []byte("reindeer"))
	_ = tr.Update([]byte("dog"), []byte("puppy"))
	_ = tr.Update([]byte("dogglesworth"), []byte("cat"))
	_ = tr.Commit()
	rootHash, _ := tr.RootHash()

	_ = tr.Update([]byte("dog"), []byte("value of dog"))
	_ = tr.Commit()

	tr.GetStorageManager().CancelPrune(rootHash, data.NewRoot)
	tr.GetStorageManager().Prune(rootHash, data.OldRoot)
	time.Sleep(time.Second)

	expectedErr := fmt.Errorf("key: %s not found", base64.StdEncoding.EncodeToString(rootHash))
	val, err := tr.GetStorageManager().Database().Get(rootHash)
	assert.Nil(t, val)
	assert.Equal(t, expectedErr, err)
}

func TestPatriciaMerkleTrie_GetSerializedNodes(t *testing.T) {
	t.Parallel()

	tr := initTrie()
	_ = tr.Commit()
	rootHash, _ := tr.RootHash()

	maxBuffToSend := uint64(500)
	expectedNodes := 6
	serializedNodes, _, err := tr.GetSerializedNodes(rootHash, maxBuffToSend)
	assert.Nil(t, err)
	assert.Equal(t, expectedNodes, len(serializedNodes))
}

func TestPatriciaMerkleTrie_GetSerializedNodesTinyBufferShouldNotGetAllNodes(t *testing.T) {
	t.Parallel()

	tr := initTrie()
	_ = tr.Commit()
	rootHash, _ := tr.RootHash()

	maxBuffToSend := uint64(150)
	expectedNodes := 2
	serializedNodes, _, err := tr.GetSerializedNodes(rootHash, maxBuffToSend)
	assert.Nil(t, err)
	assert.Equal(t, expectedNodes, len(serializedNodes))
}

func TestPatriciaMerkleTrie_GetSerializedNodesLeafBiggerThanBufferShouldStillBeServed(t *testing.T) {
	t.Parallel()

	tr := emptyTrie()
	bigValue := make([]byte, state.MaxLeafSize-uint64(1<<10))
	_, _ = cryptoRand.Read(bigValue)
	_ = tr.Update([]byte("bigLeaf"), bigValue)
	_ = tr.Commit()
	rootHash, _ := tr.RootHash()

	maxBuffToSend := uint64(1 << 18)
	require.Greater(t, state.MaxLeafSize, maxBuffToSend)

	serializedNodes, remainingSpace, err := tr.GetSerializedNodes(rootHash, maxBuffToSend)
	require.Nil(t, err)
	require.Equal(t, 1, len(serializedNodes))
	require.Greater(t, uint64(len(serializedNodes[0])), maxBuffToSend)
	require.Equal(t, uint64(0), remainingSpace)
}

func TestPatriciaMerkleTrie_GetSerializedNodesMaxStorageKeyLeafShouldFitSendLimit(t *testing.T) {
	t.Parallel()

	minSendHeadroom := 64 * 1024
	marshalizer := &mock.ProtobufMarshalizerMock{}

	tr := emptyTrie()
	tracker := state.NewTrackableDataTrie(make([]byte, 32), tr)
	key := bytes.Repeat([]byte{0xff}, common.MaxStorageKeyLength)
	require.Nil(t, tracker.SaveKeyValue(key, bytes.Repeat([]byte{0xff}, int(state.MaxLeafSize))))
	require.Nil(t, tr.Update(key, tracker.DirtyData()[string(key)]))
	require.Nil(t, tr.Commit())
	rootHash, _ := tr.RootHash()

	serializedNodes, _, err := tr.GetSerializedNodes(rootHash, uint64(1<<18))
	require.Nil(t, err)
	require.Equal(t, 1, len(serializedNodes))

	response, err := marshalizer.Marshal(&batch.Batch{Data: serializedNodes})
	require.Nil(t, err)

	require.LessOrEqual(t, len(response)+minSendHeadroom, p2p.MaxSendBuffSize)
}

func TestPatriciaMerkleTrie_GetSerializedNodesOversizedFirstNodeShouldNotWrapRemainingSpace(t *testing.T) {
	t.Parallel()

	tr := emptyTrie()
	_ = tr.Update([]byte("dog"), bytes.Repeat([]byte{0xAB}, 1024))
	_ = tr.Commit()
	rootHash, _ := tr.RootHash()

	for _, maxBuffToSend := range []uint64{1, 10, 100} {
		serializedNodes, remainingSpace, err := tr.GetSerializedNodes(rootHash, maxBuffToSend)
		require.Nil(t, err)
		require.Equal(t, 1, len(serializedNodes))
		require.Equal(t, uint64(0), remainingSpace)
	}
}

func TestPatriciaMerkleTrie_GetSerializedNodesExactFitBufferShouldLeaveNoRemainingSpace(t *testing.T) {
	t.Parallel()

	tr := initTrie()
	_ = tr.Commit()
	rootHash, _ := tr.RootHash()

	allNodes, _, err := tr.GetSerializedNodes(rootHash, math.MaxUint64)
	require.Nil(t, err)
	require.Greater(t, len(allNodes), 1)

	exactBuffSize := uint64(0)
	for _, node := range allNodes {
		exactBuffSize += uint64(len(node))
	}

	serializedNodes, remainingSpace, err := tr.GetSerializedNodes(rootHash, exactBuffSize)
	require.Nil(t, err)
	require.Equal(t, len(allNodes), len(serializedNodes))
	require.Equal(t, uint64(0), remainingSpace)
}

func TestPatriciaMerkleTrie_GetSerializedNodesGetFromSnapshot(t *testing.T) {
	t.Parallel()

	tr := initTrie()
	_ = tr.Commit()
	rootHash, _ := tr.RootHash()

	dirtyHashes, _ := tr.GetDirtyHashes()
	tr.SetNewHashes(dirtyHashes)
	storageManager := tr.GetStorageManager()

	storageManager.TakeSnapshot(rootHash)
	time.Sleep(time.Second)
	storageManager.Prune(rootHash, data.NewRoot)

	maxBuffToSend := uint64(500)
	expectedNodes := 6
	serializedNodes, _, err := tr.GetSerializedNodes(rootHash, maxBuffToSend)
	assert.Nil(t, err)
	assert.Equal(t, expectedNodes, len(serializedNodes))
}

func TestPatriciaMerkleTrie_String(t *testing.T) {
	t.Parallel()

	tr := initTrie()
	str := tr.String()
	assert.NotEqual(t, 0, len(str))

	tr = emptyTrie()
	str = tr.String()
	assert.Equal(t, "*** EMPTY TRIE ***\n", str)
}

func TestPatriciaMerkleTrie_ClosePersister(t *testing.T) {
	t.Parallel()

	tempDir, _ := os.MkdirTemp("", strconv.Itoa(rand.Intn(100000)))
	arg := storageUnit.ArgDB{
		DBType:            storageUnit.LvlDBSerial,
		Path:              tempDir,
		BatchDelaySeconds: 1,
		MaxBatchSize:      1,
		MaxOpenFiles:      10,
	}
	db, _ := storageUnit.NewDB(arg)
	marshalizer := &mock.ProtobufMarshalizerMock{}
	hasher := &mock.KeccakMock{}

	trieStorageManager, _ := trie.NewTrieStorageManager(
		db,
		marshalizer,
		hasher,
		config.DBConfig{},
		&mock.EvictionWaitingList{},
		config.TrieStorageManagerConfig{},
	)
	maxTrieLevelInMemory := uint(5)
	tr, _ := trie.NewTrie(trieStorageManager, marshalizer, hasher, maxTrieLevelInMemory)

	err := tr.ClosePersister()
	assert.Nil(t, err)

	key, err := trieStorageManager.Database().Get([]byte("key"))
	assert.Nil(t, key)
	assert.Equal(t, storage.ErrSerialDBIsClosed, err)
}

func TestPatriciaMerkleTree_reduceBranchNodeReturnsOldHashesCorrectly(t *testing.T) {
	t.Parallel()

	key1 := []byte("ABC")
	key2 := []byte("ABD")
	val1 := []byte("val1")
	val2 := []byte("val2")

	tr := emptyTrie()
	_ = tr.Update(key1, val1)
	_ = tr.Update(key2, val2)
	_ = tr.Commit()

	_ = tr.Update(key1, nil)
	_ = tr.Update(key1, val1)

	oldHashes := tr.ResetOldHashes()
	newHashes, _ := tr.GetDirtyHashes()

	assert.Equal(t, len(oldHashes), len(newHashes))
}

func TestPatriciaMerkleTrie_GetSerializedNodesFromSnapshotShouldNotCommitToMainDB(t *testing.T) {
	//t.Parallel()

	tr := initTrie()
	newHashes, _ := tr.GetDirtyHashes()
	tr.SetNewHashes(newHashes)
	_ = tr.Commit()
	storageManager := tr.GetStorageManager()

	rootHash, _ := tr.RootHash()
	storageManager.TakeSnapshot(rootHash)
	time.Sleep(time.Second)

	storageManager.Prune(rootHash, data.NewRoot)

	val, err := storageManager.Database().Get(rootHash)
	assert.NotNil(t, err)
	assert.Nil(t, val)

	nodes, _, _ := tr.GetSerializedNodes(rootHash, 2000)
	assert.NotEqual(t, 0, len(nodes))

	val, err = storageManager.Database().Get(rootHash)
	assert.NotNil(t, err)
	assert.Nil(t, val)
}

func TestPatriciaMerkleTrie_GetSerializedNodesShouldCheckFirstInSnapshotsDB(t *testing.T) {
	t.Parallel()

	marshalizer := &mock.ProtobufMarshalizerMock{}
	hasher := &mock.KeccakMock{}

	getDbCalled := false
	getSnapshotCalled := false

	trieStorageManager := &mock.StorageManagerStub{
		GetDbThatContainsHashCalled: func(bytes []byte) data.DBWriteCacher {
			getDbCalled = true
			return nil
		},
		DatabaseCalled: func() data.DBWriteCacher {
			getSnapshotCalled = true
			return mock.NewMemDbMock()
		},
	}
	maxTrieLevelInMemory := uint(5)

	tr, _ := trie.NewTrie(trieStorageManager, marshalizer, hasher, maxTrieLevelInMemory)

	rootHash := []byte("rootHash")
	_, _, _ = tr.GetSerializedNodes(rootHash, 2000)

	assert.False(t, getDbCalled)
	assert.True(t, getSnapshotCalled)
}

func TestPatriciaMerkleTrie_GetAllHashesSetsHashes(t *testing.T) {
	t.Parallel()

	tr := initTrie()

	hashes, err := tr.GetAllHashes()
	assert.Nil(t, err)
	assert.Equal(t, 6, len(hashes))
}

func TestPatriciaMerkleTrie_GetAllHashesEmtyTrie(t *testing.T) {
	t.Parallel()

	tr := emptyTrie()

	hashes, err := tr.GetAllHashes()
	assert.Nil(t, err)
	assert.Equal(t, 0, len(hashes))
}

func TestPatriciaMerkleTrie_GetAllLeavesOnChannelEmptyTrie(t *testing.T) {
	t.Parallel()

	tr := emptyTrie()

	leavesChannels, err := tr.GetAllLeavesOnChannel([]byte{}, context.Background())
	assert.Nil(t, err)
	assert.NotNil(t, leavesChannels)

	_, ok := <-leavesChannels.LeavesChan
	assert.False(t, ok)
	assert.Nil(t, leavesChannels.Err())
}

func TestPatriciaMerkleTrie_GetAllLeavesOnChannel(t *testing.T) {
	t.Parallel()

	tr := initTrie()
	leaves := map[string][]byte{
		"doe":  []byte("reindeer"),
		"dog":  []byte("puppy"),
		"ddog": []byte("cat"),
	}
	_ = tr.Commit()
	rootHash, _ := tr.RootHash()

	leavesChannels, err := tr.GetAllLeavesOnChannel(rootHash, context.Background())
	assert.Nil(t, err)
	assert.NotNil(t, leavesChannels)

	recovered := make(map[string][]byte)
	for leaf := range leavesChannels.LeavesChan {
		recovered[string(leaf.Key())] = leaf.Value()
	}
	assert.Equal(t, leaves, recovered)
	assert.Nil(t, leavesChannels.Err())
}

// The nodes coordinator promotes jailed validators in sharding.CompareTrieLeafOrder
// order, which must stay equal to the order this walk has always produced
func TestPatriciaMerkleTrie_GetAllLeavesOnChannelFollowsTrieLeafOrder(t *testing.T) {
	t.Parallel()

	rnd := rand.New(rand.NewSource(1))
	tr := emptyTrie()
	keys := make([][]byte, 0, 300)
	for i := 0; i < 300; i++ {
		key := make([]byte, 96)
		if i%7 == 0 {
			key = make([]byte, 1+rnd.Intn(96))
		}
		_, _ = rnd.Read(key)
		if i%5 == 0 && i > 0 {
			// share a suffix with the previous key to force extension nodes, as the
			// trie path starts at the last byte
			prev := keys[i-1]
			n := min(len(key), len(prev)) / 2
			copy(key[len(key)-n:], prev[len(prev)-n:])
		}
		keys = append(keys, key)
	}
	// keys that end with a whole other key, so one trie path continues past the
	// other's terminator
	keys = append(keys, []byte{0x34}, []byte{0x00, 0x34}, []byte{0xff, 0x00, 0x34}, []byte{0x12, 0x34})
	for _, key := range keys {
		require.Nil(t, tr.Update(key, []byte("v")))
	}
	require.Nil(t, tr.Commit())
	rootHash, err := tr.RootHash()
	require.Nil(t, err)

	leavesChannels, err := tr.GetAllLeavesOnChannel(rootHash, context.Background())
	require.Nil(t, err)
	walked := make([][]byte, 0, len(keys))
	for leaf := range leavesChannels.LeavesChan {
		walked = append(walked, leaf.Key())
	}
	require.Nil(t, leavesChannels.Err())

	slices.SortFunc(keys, sharding.CompareTrieLeafOrder)
	keys = slices.CompactFunc(keys, bytes.Equal)
	require.Equal(t, keys, walked)
}

func TestPatriciaMerkleTrie_GetAllLeavesOnChannelReportsMidScanError(t *testing.T) {
	t.Parallel()

	tr := initTrie()
	_ = tr.Commit()
	rootHash, _ := tr.RootHash()

	// Drop a non-root node from the DB, as partial state or disk corruption would. The walk then
	// fails while resolving that child - after GetAllLeavesOnChannel has already returned nil error.
	hashes, err := tr.GetAllHashes()
	require.Nil(t, err)
	require.Greater(t, len(hashes), 1)

	db := tr.GetStorageManager().Database()
	for _, hash := range hashes {
		if !bytes.Equal(hash, rootHash) {
			require.Nil(t, db.Remove(hash))
			break
		}
	}

	leavesChannels, err := tr.GetAllLeavesOnChannel(rootHash, context.Background())
	require.Nil(t, err)

	numLeaves := 0
	for range leavesChannels.LeavesChan {
		numLeaves++
	}

	// The truncated walk must not look like a complete one, on this or any later call.
	errIteration := leavesChannels.Err()
	require.Error(t, errIteration)
	require.Equal(t, errIteration, leavesChannels.Err())
	assert.Less(t, numLeaves, 3)
}

func TestPatriciaMerkleTrie_GetAllLeavesOnChannelReportsCancelledContext(t *testing.T) {
	t.Parallel()

	tr := initTrie()
	_ = tr.Commit()
	rootHash, _ := tr.RootHash()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	leavesChannels, err := tr.GetAllLeavesOnChannel(rootHash, ctx)
	require.Nil(t, err)

	for range leavesChannels.LeavesChan {
	}

	require.ErrorIs(t, leavesChannels.Err(), data.ErrContextClosing)
}

func TestPatriciaMerkleTrie_GetAllLeavesOnChannelReleasesProducerOnAbandonedIteration(t *testing.T) {
	t.Parallel()

	// More leaves than the iteration buffer holds, so the producer blocks once the consumer stops.
	tr := emptyTrie()
	for i := 0; i < 500; i++ {
		_ = tr.Update([]byte(fmt.Sprintf("key%d", i)), []byte("value"))
	}
	_ = tr.Commit()
	rootHash, _ := tr.RootHash()

	ctx, cancel := context.WithCancel(context.Background())
	leavesChannels, err := tr.GetAllLeavesOnChannel(rootHash, ctx)
	require.Nil(t, err)

	// Nothing is read, so the producer fills the buffer and then blocks handing over the next leaf.
	require.Eventually(t, func() bool {
		return len(leavesChannels.LeavesChan) == cap(leavesChannels.LeavesChan)
	}, time.Second, time.Millisecond)
	time.Sleep(10 * time.Millisecond)

	cancel()

	errIteration := make(chan error, 1)
	go func() {
		errIteration <- leavesChannels.Err()
	}()

	select {
	case errWalk := <-errIteration:
		require.ErrorIs(t, errWalk, data.ErrContextClosing)
	case <-time.After(time.Second):
		require.Fail(t, "the iteration was left blocked on a full leaves channel")
	}
}

func TestPatriciaMerkleTree_Prove(t *testing.T) {
	t.Parallel()

	tr := initTrie()

	proof, err := tr.GetProof([]byte("dog"))
	assert.Nil(t, err)
	ok, _ := tr.VerifyProof([]byte("dog"), proof)
	assert.True(t, ok)
}

func TestPatriciaMerkleTree_ProveCollapsedTrie(t *testing.T) {
	t.Parallel()

	tr := initTrie()
	_ = tr.Commit()

	proof, err := tr.GetProof([]byte("dog"))
	assert.Nil(t, err)
	ok, _ := tr.VerifyProof([]byte("dog"), proof)
	assert.True(t, ok)
}

func TestPatriciaMerkleTree_ProveOnEmptyTrie(t *testing.T) {
	t.Parallel()

	tr := emptyTrie()

	proof, err := tr.GetProof([]byte("dog"))
	assert.Nil(t, proof)
	assert.Equal(t, trie.ErrNilNode, err)
}

func TestPatriciaMerkleTree_VerifyProof(t *testing.T) {
	t.Parallel()

	tr, val := initTrieMultipleValues(50)

	for i := range val {
		proof, _ := tr.GetProof(val[i])

		ok, err := tr.VerifyProof(val[i], proof)
		assert.Nil(t, err)
		assert.True(t, ok)

		ok, err = tr.VerifyProof([]byte("dog"+strconv.Itoa(i)), proof)
		assert.Nil(t, err)
		assert.False(t, ok)
	}
}

func TestPatriciaMerkleTrie_VerifyProofBranchNodeWantHashShouldWork(t *testing.T) {
	t.Parallel()

	tr := emptyTrie()

	_ = tr.Update([]byte("dog"), []byte("cat"))
	_ = tr.Update([]byte("zebra"), []byte("horse"))

	proof, _ := tr.GetProof([]byte("dog"))
	ok, err := tr.VerifyProof([]byte("dog"), proof)
	assert.True(t, ok)
	assert.Nil(t, err)
}

func TestPatriciaMerkleTrie_VerifyProofExtensionNodeWantHashShouldWork(t *testing.T) {
	t.Parallel()

	tr := emptyTrie()

	_ = tr.Update([]byte("dog"), []byte("cat"))
	_ = tr.Update([]byte("doe"), []byte("reindeer"))

	proof, _ := tr.GetProof([]byte("dog"))
	ok, err := tr.VerifyProof([]byte("dog"), proof)
	assert.True(t, ok)
	assert.Nil(t, err)
}

func TestPatriciaMerkleTree_VerifyProofNilProofs(t *testing.T) {
	t.Parallel()

	tr := initTrie()

	ok, err := tr.VerifyProof([]byte("dog"), nil)
	assert.False(t, ok)
	assert.Nil(t, err)
}

func TestPatriciaMerkleTree_VerifyProofEmptyProofs(t *testing.T) {
	t.Parallel()

	tr := initTrie()

	ok, err := tr.VerifyProof([]byte("dog"), [][]byte{})
	assert.False(t, ok)
	assert.Nil(t, err)
}

func TestPatriciaMerkleTrie_VerifyProofFromDifferentTrieShouldNotWork(t *testing.T) {
	t.Parallel()

	tr1 := emptyTrie()
	tr2 := emptyTrie()

	_ = tr1.Update([]byte("doe"), []byte("reindeer"))
	_ = tr1.Update([]byte("dog"), []byte("puppy"))
	_ = tr1.Update([]byte("dogglesworth"), []byte("cat"))

	_ = tr2.Update([]byte("doe"), []byte("reindeer"))
	_ = tr2.Update([]byte("dog"), []byte("puppy"))
	_ = tr2.Update([]byte("dogglesworth"), []byte("caterpillar"))

	proof, _ := tr2.GetProof([]byte("dogglesworth"))
	ok, _ := tr1.VerifyProof([]byte("dogglesworth"), proof)
	assert.False(t, ok)
}

func TestPatriciaMerkleTrie_GetAndVerifyProof(t *testing.T) {
	t.Parallel()

	tr := emptyTrie()

	nrLeaves := 10000
	values := make([][]byte, nrLeaves)
	numRuns := 5000

	for i := 0; i < nrLeaves; i++ {
		buff := make([]byte, 32)
		_, _ = cryptoRand.Read(buff)

		values[i] = buff
		_ = tr.Update(values[i], values[i])
	}

	for i := 0; i < numRuns; i++ {
		randNum := rand.Intn(nrLeaves)
		proof, err := tr.GetProof(values[randNum])
		if err != nil {
			dumpTrieContents(tr, values)
			fmt.Printf("error getting proof for %v, err = %s", values[randNum], err.Error())
		}
		require.Nil(t, err)
		require.NotEqual(t, 0, len(proof))

		ok, err := tr.VerifyProof(values[randNum], proof)
		if err != nil {
			dumpTrieContents(tr, values)
			fmt.Printf("error verifying proof for %v, proof = %v, err = %s", values[randNum], proof, err.Error())
		}
		require.Nil(t, err)
		require.True(t, ok)
	}
}

func dumpTrieContents(tr data.Trie, values [][]byte) {
	fmt.Println(tr.String())
	for _, val := range values {
		fmt.Println(val)
	}
}

func BenchmarkPatriciaMerkleTree_Insert(b *testing.B) {
	tr := emptyTrie()
	hsh := keccak.Keccak{}

	nrValuesInTrie := 1000000
	nrValuesNotInTrie := 9000000
	values := make([][]byte, nrValuesNotInTrie)

	for i := 0; i < nrValuesInTrie; i++ {
		val := hsh.Compute(strconv.Itoa(i))
		_ = tr.Update(val, val)
	}
	for i := 0; i < nrValuesNotInTrie; i++ {
		values[i] = hsh.Compute(strconv.Itoa(i + nrValuesInTrie))
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = tr.Update(values[i%nrValuesNotInTrie], values[i%nrValuesNotInTrie])
	}
}

func BenchmarkPatriciaMerkleTree_InsertCollapsedTrie(b *testing.B) {
	tr := emptyTrie()
	hsh := keccak.Keccak{}

	nrValuesInTrie := 1000000
	nrValuesNotInTrie := 9000000
	values := make([][]byte, nrValuesNotInTrie)

	for i := 0; i < nrValuesInTrie; i++ {
		val := hsh.Compute(strconv.Itoa(i))
		_ = tr.Update(val, val)
	}
	for i := 0; i < nrValuesNotInTrie; i++ {
		values[i] = hsh.Compute(strconv.Itoa(i + nrValuesInTrie))
	}
	_ = tr.Commit()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = tr.Update(values[i%nrValuesNotInTrie], values[i%nrValuesNotInTrie])
	}
}

func BenchmarkPatriciaMerkleTree_Delete(b *testing.B) {
	tr := emptyTrie()
	hsh := keccak.Keccak{}

	nrValuesInTrie := 3000000
	values := make([][]byte, nrValuesInTrie)

	for i := 0; i < nrValuesInTrie; i++ {
		values[i] = hsh.Compute(strconv.Itoa(i))
		_ = tr.Update(values[i], values[i])
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = tr.Delete(values[i%nrValuesInTrie])
	}
}

func BenchmarkPatriciaMerkleTree_DeleteCollapsedTrie(b *testing.B) {
	tr := emptyTrie()
	hsh := keccak.Keccak{}

	nrValuesInTrie := 1000000
	values := make([][]byte, nrValuesInTrie)

	for i := 0; i < nrValuesInTrie; i++ {
		values[i] = hsh.Compute(strconv.Itoa(i))
		_ = tr.Update(values[i], values[i])
	}

	_ = tr.Commit()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = tr.Delete(values[i%nrValuesInTrie])
	}
}

func BenchmarkPatriciaMerkleTree_Get(b *testing.B) {
	tr := emptyTrie()
	hsh := keccak.Keccak{}

	nrValuesInTrie := 3000000
	values := make([][]byte, nrValuesInTrie)

	for i := 0; i < nrValuesInTrie; i++ {
		values[i] = hsh.Compute(strconv.Itoa(i))
		_ = tr.Update(values[i], values[i])
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = tr.Get(values[i%nrValuesInTrie])
	}
}

func BenchmarkPatriciaMerkleTree_GetCollapsedTrie(b *testing.B) {
	tr := emptyTrie()
	hsh := keccak.Keccak{}

	nrValuesInTrie := 1000000
	values := make([][]byte, nrValuesInTrie)

	for i := 0; i < nrValuesInTrie; i++ {
		values[i] = hsh.Compute(strconv.Itoa(i))
		_ = tr.Update(values[i], values[i])
	}
	_ = tr.Commit()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = tr.Get(values[i%nrValuesInTrie])
	}
}

func BenchmarkPatriciaMerkleTree_Commit(b *testing.B) {
	nrValuesInTrie := 1000000
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		hsh := keccak.Keccak{}
		tr := emptyTrie()
		for j := 0; j < nrValuesInTrie; j++ {
			hash := hsh.Compute(strconv.Itoa(j))
			_ = tr.Update(hash, hash)
		}
		b.StartTimer()

		_ = tr.Commit()
	}
}

func BenchmarkPatriciaMerkleTrie_RootHashAfterChanging30000Nodes(b *testing.B) {
	tr := emptyTrie()
	hsh := keccak.Keccak{}

	nrValuesInTrie := 2000000
	values := make([][]byte, nrValuesInTrie)
	nrOfValuesToModify := 30000

	for i := 0; i < nrValuesInTrie; i++ {
		key := hsh.Compute(strconv.Itoa(i))
		value := append(key, []byte(strconv.Itoa(i))...)

		_ = tr.Update(key, value)
		values[i] = key
	}
	_ = tr.Commit()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		for j := 0; j < nrOfValuesToModify; j++ {
			_ = tr.Update(values[j], values[j])
		}
		b.StartTimer()
		_, _ = tr.RootHash()
	}
}

func BenchmarkPatriciaMerkleTrie_RootHashAfterChanging30000NodesInBatchesOf200(b *testing.B) {
	tr := emptyTrie()
	hsh := keccak.Keccak{}

	nrValuesInTrie := 2000000
	values := make([][]byte, nrValuesInTrie)
	nrOfValuesToModify := 30000
	nrOfValuesToCommit := 200

	for i := 0; i < nrValuesInTrie; i++ {
		key := hsh.Compute(strconv.Itoa(i))
		value := append(key, []byte(strconv.Itoa(i))...)

		_ = tr.Update(key, value)
		values[i] = key
	}
	_ = tr.Commit()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for j := 0; j < nrOfValuesToModify; j++ {
			b.StopTimer()
			_ = tr.Update(values[j], values[j])
			if j%nrOfValuesToCommit == 0 {
				b.StartTimer()
				_, _ = tr.RootHash()
			}
		}
	}
}
