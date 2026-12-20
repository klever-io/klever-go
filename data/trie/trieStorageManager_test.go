package trie

import (
	"errors"
	"os"
	"path"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/storage/memorydb"
	"github.com/klever-io/klever-go/storage/storageUnit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const pruningDelay = time.Second / 2
const snapshotDelay = time.Second

func TestNewTrieStorageManagerNilDb(t *testing.T) {
	t.Parallel()

	ts, err := NewTrieStorageManager(nil, &mock.MarshalizerMock{}, &mock.HasherMock{}, config.DBConfig{}, &mock.EvictionWaitingList{}, config.TrieStorageManagerConfig{})
	assert.Nil(t, ts)
	assert.Equal(t, ErrNilDatabase, err)
}

func TestNewTrieStorageManagerNilMarshalizer(t *testing.T) {
	t.Parallel()

	ts, err := NewTrieStorageManager(mock.NewMemDbMock(), nil, &mock.HasherMock{}, config.DBConfig{}, &mock.EvictionWaitingList{}, config.TrieStorageManagerConfig{})
	assert.Nil(t, ts)
	assert.Equal(t, ErrNilMarshalizer, err)
}

func TestNewTrieStorageManagerNilHasher(t *testing.T) {
	t.Parallel()

	ts, err := NewTrieStorageManager(mock.NewMemDbMock(), &mock.MarshalizerMock{}, nil, config.DBConfig{}, &mock.EvictionWaitingList{}, config.TrieStorageManagerConfig{})
	assert.Nil(t, ts)
	assert.Equal(t, ErrNilHasher, err)
}

func TestNewTrieStorageManagerNilEwlAndPruningEnabled(t *testing.T) {
	t.Parallel()

	ts, err := NewTrieStorageManager(mock.NewMemDbMock(), &mock.MarshalizerMock{}, &mock.HasherMock{}, config.DBConfig{}, nil, config.TrieStorageManagerConfig{})
	assert.Nil(t, ts)
	assert.Equal(t, ErrNilEvictionWaitingList, err)
}

func TestNewTrieStorageManagerOkVals(t *testing.T) {
	t.Parallel()

	ts, err := NewTrieStorageManager(mock.NewMemDbMock(), &mock.MarshalizerMock{}, &mock.HasherMock{}, config.DBConfig{}, &mock.EvictionWaitingList{}, config.TrieStorageManagerConfig{})
	assert.Nil(t, err)
	assert.NotNil(t, ts)
}

func TestNewTrieStorageManagerWithExistingSnapshot(t *testing.T) {
	//t.Parallel()

	tempDir, _ := os.MkdirTemp("", "leveldb_temp")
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

	db := mock.NewMemDbMock()
	msh, hsh := getTestMarshalizerAndHasher()
	size := uint(100)
	evictionWaitList, _ := mock.NewEvictionWaitingList(size, mock.NewMemDbMock(), msh)
	trieStorage, _ := NewTrieStorageManager(db, msh, hsh, cfg, evictionWaitList, generalCfg)
	maxTrieLevelInMemory := uint(5)
	tr, _ := NewTrie(trieStorage, msh, hsh, maxTrieLevelInMemory)

	_ = tr.Update([]byte("doe"), []byte("reindeer"))
	_ = tr.Update([]byte("dog"), []byte("puppy"))
	_ = tr.Update([]byte("dogglesworth"), []byte("cat"))
	_ = tr.Commit()
	rootHash, _ := tr.RootHash()
	trieStorage.TakeSnapshot(rootHash)
	time.Sleep(snapshotDelay)

	trieStorage.storageOperationMutex.Lock()
	_ = trieStorage.snapshots[0].Close()
	trieStorage.storageOperationMutex.Unlock()

	newTrieStorage, _ := NewTrieStorageManager(memorydb.New(), msh, hsh, cfg, evictionWaitList, generalCfg)
	snapshot := newTrieStorage.GetSnapshotThatContainsHash(rootHash)
	assert.NotNil(t, snapshot)
	assert.Equal(t, 1, newTrieStorage.snapshotId)
}

func TestNewTrieStorageManagerLoadsSnapshotsInOrder(t *testing.T) {
	//t.Parallel()

	tempDir, _ := os.MkdirTemp("", "leveldb_temp")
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

	db := mock.NewMemDbMock()
	msh, hsh := getTestMarshalizerAndHasher()
	size := uint(100)
	evictionWaitList, _ := mock.NewEvictionWaitingList(size, mock.NewMemDbMock(), msh)
	trieStorage, _ := NewTrieStorageManager(db, msh, hsh, cfg, evictionWaitList, generalCfg)
	maxTrieLevelInMemory := uint(5)
	tr, _ := NewTrie(trieStorage, msh, hsh, maxTrieLevelInMemory)

	_ = tr.Update([]byte("doe"), []byte("reindeer"))
	_ = tr.Update([]byte("dog"), []byte("puppy"))
	_ = tr.Update([]byte("dogglesworth"), []byte("cat"))
	_ = tr.Commit()
	rootHash, _ := tr.RootHash()
	trieStorage.TakeSnapshot(rootHash)
	time.Sleep(snapshotDelay)

	numSnapshots := 10
	for i := 0; i < numSnapshots; i++ {
		_ = tr.Update([]byte(strconv.Itoa(i)), []byte(strconv.Itoa(i)))
		_ = tr.Commit()
		rootHash, _ = tr.RootHash()
		trieStorage.TakeSnapshot(rootHash)
		time.Sleep(snapshotDelay)
	}

	trieStorage.storageOperationMutex.Lock()

	val, err := trieStorage.snapshots[0].Get(rootHash)
	assert.NotNil(t, err)
	assert.Nil(t, val)
	val, err = trieStorage.snapshots[1].Get(rootHash)
	assert.NotNil(t, val)
	assert.Nil(t, err)

	_ = trieStorage.snapshots[0].Close()
	_ = trieStorage.snapshots[1].Close()
	trieStorage.storageOperationMutex.Unlock()

	newTrieStorage, _ := NewTrieStorageManager(memorydb.New(), msh, hsh, cfg, evictionWaitList, generalCfg)

	newTrieStorage.storageOperationMutex.Lock()
	val, err = newTrieStorage.snapshots[0].Get(rootHash)
	assert.NotNil(t, err)
	assert.Nil(t, val)
	val, err = newTrieStorage.snapshots[1].Get(rootHash)
	assert.NotNil(t, val)
	assert.Nil(t, err)

	assert.Equal(t, 11, newTrieStorage.snapshotId)
	newTrieStorage.storageOperationMutex.Unlock()

}

func TestTrieDatabasePruning(t *testing.T) {
	t.Parallel()

	generalCfg := config.TrieStorageManagerConfig{
		PruningBufferLen:   1000,
		SnapshotsBufferLen: 10,
		MaxSnapshots:       2,
	}
	db := mock.NewMemDbMock()
	msh, hsh := getTestMarshalizerAndHasher()
	size := uint(1)
	evictionWaitList, _ := mock.NewEvictionWaitingList(size, mock.NewMemDbMock(), msh)
	trieStorage, _ := NewTrieStorageManager(db, msh, hsh, config.DBConfig{}, evictionWaitList, generalCfg)

	tr := &patriciaMerkleTrie{
		trieStorage: trieStorage,
		oldHashes:   make([][]byte, 0),
		oldRoot:     make([]byte, 0),
		marshalizer: msh,
		hasher:      hsh,
	}

	_ = tr.Update([]byte("doe"), []byte("reindeer"))
	_ = tr.Update([]byte("dog"), []byte("puppy"))
	_ = tr.Update([]byte("ddog"), []byte("cat"))
	_ = tr.Commit()

	key := []byte{7, 6, 15, 6, 4, 6, 16}
	oldHashes := make([][]byte, 0, 4)
	n := tr.root
	rootHash, _ := tr.RootHash()
	oldHashes = append(oldHashes, rootHash)

	for i := 0; i < 3; i++ {
		n, key, _ = n.getNext(key, db)
		oldHashes = append(oldHashes, n.getHash())
	}

	_ = tr.Update([]byte("dog"), []byte("doee"))
	_ = tr.Commit()

	trieStorage.CancelPrune(rootHash, data.NewRoot)
	trieStorage.Prune(rootHash, data.OldRoot)
	time.Sleep(pruningDelay)

	for i := range oldHashes {
		encNode, err := trieStorage.Database().Get(oldHashes[i])
		assert.Nil(t, encNode)
		assert.NotNil(t, err)
	}
}

func TestRecreateTrieFromSnapshotDb(t *testing.T) {
	//t.Parallel()

	tr := initTrie()
	_ = tr.Commit()
	storageManager := tr.GetStorageManager()
	rootHash, _ := tr.RootHash()
	storageManager.TakeSnapshot(rootHash)
	time.Sleep(snapshotDelay)

	_ = tr.Update([]byte("doge"), []byte("doge"))
	_ = tr.Commit()

	storageManager.CancelPrune(rootHash, data.NewRoot)
	storageManager.Prune(rootHash, data.OldRoot)
	time.Sleep(pruningDelay)

	val, err := storageManager.Database().Get(rootHash)
	assert.Nil(t, val)
	assert.NotNil(t, err)

	newTrie, err := tr.Recreate(rootHash)
	assert.Nil(t, err)
	assert.NotNil(t, newTrie)
}

func TestRecreateFromMainDbIgnoresSnapshotDb(t *testing.T) {
	//t.Parallel()

	tr := initTrie()
	require.NoError(t, tr.Commit())
	storageManager := tr.GetStorageManager()
	tsm, ok := storageManager.(*trieStorageManager)
	require.True(t, ok)
	rootHash, err := tr.RootHash()
	require.NoError(t, err)

	storageManager.TakeSnapshot(rootHash)
	require.Eventually(t, func() bool {
		db := storageManager.GetSnapshotThatContainsHash(rootHash)
		if db == nil {
			return false
		}
		db.DecreaseNumReferences()

		tsm.storageOperationMutex.Lock()
		defer tsm.storageOperationMutex.Unlock()
		return tsm.pruningBlockingOps == 0
	}, 5*time.Second, 10*time.Millisecond)

	require.NoError(t, tr.Update([]byte("doge"), []byte("doge")))
	require.NoError(t, tr.Commit())

	// Pruning is not blocked, so Prune removes the old root synchronously.
	storageManager.CancelPrune(rootHash, data.NewRoot)
	storageManager.Prune(rootHash, data.OldRoot)

	_, err = storageManager.Database().Get(rootHash)
	require.NotNil(t, err)

	_, err = tr.RecreateFromMainDb(rootHash)
	assert.ErrorIs(t, err, ErrHashNotFound)

	// The snapshot is never copied back into the main DB.
	_, err = storageManager.Database().Get(rootHash)
	assert.NotNil(t, err)
}

func TestEachSnapshotCreatesOwnDatabase(t *testing.T) {
	t.Parallel()

	testVals := []struct {
		key   []byte
		value []byte
	}{
		{[]byte("doe"), []byte("reindeer")},
		{[]byte("dog"), []byte("puppy")},
		{[]byte("dogglesworth"), []byte("cat")},
	}

	tr, trieStorage, _ := newEmptyTrie()

	for _, testVal := range testVals {
		_ = tr.Update(testVal.key, testVal.value)
		_ = tr.Commit()
		trieStorage.TakeSnapshot(tr.root.getHash())
		time.Sleep(snapshotDelay)

		trieStorage.storageOperationMutex.Lock()
		snapshotId := strconv.Itoa(trieStorage.snapshotId - 1)
		snapshotPath := path.Join(trieStorage.snapshotDbCfg.FilePath, snapshotId)
		trieStorage.storageOperationMutex.Unlock()
		f, _ := os.Stat(snapshotPath)
		assert.True(t, f.IsDir())
	}

	trieStorage.storageOperationMutex.Lock()
	assert.Equal(t, len(testVals), trieStorage.snapshotId)
	trieStorage.storageOperationMutex.Unlock()
}

func TestDeleteOldSnapshots(t *testing.T) {
	testVals := []struct {
		key   []byte
		value []byte
	}{
		{[]byte("doe"), []byte("reindeer")},
		{[]byte("dog"), []byte("puppy")},
		{[]byte("dogglesworth"), []byte("cat")},
		{[]byte("horse"), []byte("mustang")},
	}

	tr, trieStorage, _ := newEmptyTrie()

	for _, testVal := range testVals {
		_ = tr.Update(testVal.key, testVal.value)
		_ = tr.Commit()
		trieStorage.TakeSnapshot(tr.root.getHash())
	}
	time.Sleep(snapshotDelay)

	snapshots, _ := os.ReadDir(trieStorage.snapshotDbCfg.FilePath)
	assert.Equal(t, 2, len(snapshots))
	assert.Equal(t, "2", snapshots[0].Name())
	assert.Equal(t, "3", snapshots[1].Name())
}

func TestPruningIsDoneAfterSnapshotIsFinished(t *testing.T) {
	t.Parallel()

	tr, trieStorage, _ := newEmptyTrie()
	_ = tr.Update([]byte("doe"), []byte("reindeer"))
	_ = tr.Update([]byte("dog"), []byte("puppy"))
	_ = tr.Update([]byte("dogglesworth"), []byte("cat"))

	_ = tr.Commit()
	rootHash := tr.root.getHash()
	trieStorage.CancelPrune(rootHash, data.NewRoot)

	trieStorage.TakeSnapshot(rootHash)
	time.Sleep(snapshotDelay)
	trieStorage.Prune(rootHash, data.NewRoot)
	time.Sleep(pruningDelay)

	val, err := trieStorage.snapshots[0].Get(rootHash)
	assert.NotNil(t, val)
	assert.Nil(t, err)
}

func TestTrieCheckpoint(t *testing.T) {
	t.Parallel()

	generalCfg := config.TrieStorageManagerConfig{
		PruningBufferLen:   1000,
		SnapshotsBufferLen: 10,
		MaxSnapshots:       2,
	}

	tr, trieStorage, _ := newEmptyTrie()
	_ = tr.Update([]byte("doe"), []byte("reindeer"))
	_ = tr.Update([]byte("dog"), []byte("puppy"))
	_ = tr.Update([]byte("dogglesworth"), []byte("cat"))

	_ = tr.Commit()
	trieStorage.TakeSnapshot(tr.root.getHash())
	time.Sleep(snapshotDelay)

	_ = tr.Update([]byte("doge"), []byte("reindeer"))
	_ = tr.Commit()

	val, err := tr.Get([]byte("doge"))
	assert.Nil(t, err)
	assert.Equal(t, []byte("reindeer"), val)

	snapshotTrieStorage, _ := NewTrieStorageManager(trieStorage.snapshots[0], tr.marshalizer, tr.hasher, config.DBConfig{}, &mock.EvictionWaitingList{}, generalCfg)
	collapsedRoot, _ := tr.root.getCollapsed()
	snapshotTrie := &patriciaMerkleTrie{
		root:        collapsedRoot,
		trieStorage: snapshotTrieStorage,
		marshalizer: tr.marshalizer,
		hasher:      tr.hasher,
	}

	val, err = snapshotTrie.Get([]byte("doge"))
	assert.NotNil(t, err)
	assert.Nil(t, val)

	trieStorage.SetCheckpoint(tr.root.getHash())
	time.Sleep(snapshotDelay)

	val, err = snapshotTrie.Get([]byte("doge"))
	assert.Nil(t, err)
	assert.Equal(t, []byte("reindeer"), val)
}

func TestTrieCheckpointWithNoSnapshotCreatesSnapshot(t *testing.T) {
	t.Parallel()

	tr, trieStorage, _ := newEmptyTrie()
	_ = tr.Update([]byte("doe"), []byte("reindeer"))
	_ = tr.Update([]byte("dog"), []byte("puppy"))
	_ = tr.Update([]byte("dogglesworth"), []byte("cat"))

	assert.Equal(t, 0, len(trieStorage.snapshots))

	_ = tr.Commit()
	trieStorage.SetCheckpoint(tr.root.getHash())
	time.Sleep(snapshotDelay)

	trieStorage.storageOperationMutex.Lock()
	assert.Equal(t, 1, len(trieStorage.snapshots))
	trieStorage.storageOperationMutex.Unlock()
}

func TestTrieSnapshottingAndCheckpointConcurrently(t *testing.T) {
	t.Parallel()

	tr, trieStorage, _ := newEmptyTrie()
	_ = tr.Update([]byte("doe"), []byte("reindeer"))
	_ = tr.Update([]byte("dog"), []byte("puppy"))
	_ = tr.Update([]byte("dogglesworth"), []byte("cat"))
	_ = tr.Commit()

	trieStorage.TakeSnapshot(tr.root.getHash())
	time.Sleep(snapshotDelay)

	numSnapshots := 5
	numCheckpoints := 5
	totalNumSnapshot := numSnapshots + 1

	var snapshotWg sync.WaitGroup
	var checkpointWg sync.WaitGroup
	mut := sync.Mutex{}
	snapshotWg.Add(numSnapshots)
	checkpointWg.Add(numCheckpoints)

	for i := 0; i < numSnapshots; i++ {
		go func(j int) {
			mut.Lock()
			_ = tr.Update([]byte(strconv.Itoa(j)), []byte(strconv.Itoa(j)))
			_ = tr.Commit()
			rootHash, _ := tr.RootHash()
			trieStorage.TakeSnapshot(rootHash)
			mut.Unlock()
			snapshotWg.Done()
		}(i)
	}

	for i := 0; i < numCheckpoints; i++ {
		go func(j int) {
			mut.Lock()
			_ = tr.Update([]byte(strconv.Itoa(j+numSnapshots)), []byte(strconv.Itoa(j+numSnapshots)))
			_ = tr.Commit()
			rootHash, _ := tr.RootHash()
			trieStorage.SetCheckpoint(rootHash)
			mut.Unlock()
			checkpointWg.Done()
		}(i)
	}

	snapshotWg.Wait()
	checkpointWg.Wait()
	time.Sleep(snapshotDelay * 6)

	trieStorage.storageOperationMutex.Lock()
	assert.Equal(t, totalNumSnapshot, trieStorage.snapshotId)

	lastSnapshot := len(trieStorage.snapshots) - 1
	val, err := trieStorage.snapshots[lastSnapshot].Get(tr.root.getHash())
	trieStorage.storageOperationMutex.Unlock()
	assert.NotNil(t, val)
	assert.Nil(t, err)
}

func TestTriePruneAndCancelPruneWhileSnapshotInProgressAddsToPruningBuffer(t *testing.T) {
	t.Parallel()

	tr, trieStorage, _ := newEmptyTrie()
	_ = tr.Update([]byte("doe"), []byte("reindeer"))
	_ = tr.Update([]byte("dog"), []byte("puppy"))
	_ = tr.Update([]byte("dogglesworth"), []byte("cat"))
	_ = tr.Commit()
	oldRootHash, _ := tr.RootHash()

	_ = tr.Update([]byte("dogglesworth"), []byte("catnip"))
	_ = tr.Commit()
	newRootHash, _ := tr.RootHash()

	trieStorage.EnterPruningBufferingMode()
	trieStorage.Prune(oldRootHash, data.OldRoot)
	trieStorage.CancelPrune(newRootHash, data.NewRoot)
	trieStorage.ExitPruningBufferingMode()

	assert.Equal(t, 2, trieStorage.pruningBuffer.len())
}

func TestTriePruneOnRollbackWhileSnapshotInProgressCancelsPrune(t *testing.T) {
	t.Parallel()

	tr, trieStorage, _ := newEmptyTrie()
	_ = tr.Update([]byte("doe"), []byte("reindeer"))
	_ = tr.Update([]byte("dog"), []byte("puppy"))
	_ = tr.Update([]byte("dogglesworth"), []byte("cat"))
	_ = tr.Commit()
	oldRootHash, _ := tr.RootHash()

	_ = tr.Update([]byte("dogglesworth"), []byte("catnip"))
	_ = tr.Commit()
	newRootHash, _ := tr.RootHash()

	trieStorage.EnterPruningBufferingMode()
	trieStorage.CancelPrune(oldRootHash, data.OldRoot)
	trieStorage.Prune(newRootHash, data.NewRoot)
	trieStorage.ExitPruningBufferingMode()

	assert.Equal(t, 1, trieStorage.pruningBuffer.len())
}

func TestTriePruneAfterSnapshotIsDonePrunesBufferedHashes(t *testing.T) {
	t.Parallel()

	tr, trieStorage, _ := newEmptyTrie()
	_ = tr.Update([]byte("doe"), []byte("reindeer"))
	_ = tr.Update([]byte("dog"), []byte("puppy"))
	_ = tr.Update([]byte("dogglesworth"), []byte("cat"))
	newHashes, _ := tr.GetDirtyHashes()
	tr.SetNewHashes(newHashes)
	_ = tr.Commit()
	oldRootHash, _ := tr.RootHash()

	_ = tr.Update([]byte("dogglesworth"), []byte("catnip"))
	newHashes, _ = tr.GetDirtyHashes()
	tr.SetNewHashes(newHashes)
	_ = tr.Commit()
	newRootHash, _ := tr.RootHash()

	trieStorage.EnterPruningBufferingMode()
	trieStorage.Prune(oldRootHash, data.OldRoot)
	trieStorage.CancelPrune(newRootHash, data.NewRoot)
	trieStorage.ExitPruningBufferingMode()

	trieStorage.Prune(oldRootHash, data.NewRoot)

	assert.Equal(t, 0, trieStorage.pruningBuffer.len())
}

func TestTrieCancelPruneAndPruningBufferNotEmptyAddsToPruningBuffer(t *testing.T) {
	t.Parallel()

	tr, trieStorage, _ := newEmptyTrie()
	_ = tr.Update([]byte("doe"), []byte("reindeer"))
	_ = tr.Update([]byte("dog"), []byte("puppy"))
	_ = tr.Update([]byte("dogglesworth"), []byte("cat"))
	_ = tr.Commit()
	oldRootHash, _ := tr.RootHash()

	_ = tr.Update([]byte("dogglesworth"), []byte("catnip"))
	_ = tr.Commit()
	newRootHash, _ := tr.RootHash()

	trieStorage.EnterPruningBufferingMode()
	trieStorage.Prune(oldRootHash, data.OldRoot)
	trieStorage.CancelPrune(newRootHash, data.NewRoot)
	trieStorage.ExitPruningBufferingMode()

	trieStorage.CancelPrune(oldRootHash, data.NewRoot)

	assert.Equal(t, 3, trieStorage.pruningBuffer.len())
}

func TestTriePruneAndCancelPruneAddedToBufferInOrder(t *testing.T) {
	t.Parallel()

	tr, trieStorage, _ := newEmptyTrie()
	_ = tr.Update([]byte("doe"), []byte("reindeer"))
	_ = tr.Update([]byte("dog"), []byte("puppy"))
	_ = tr.Update([]byte("dogglesworth"), []byte("cat"))
	_ = tr.Commit()
	oldRootHash, _ := tr.RootHash()

	_ = tr.Update([]byte("dogglesworth"), []byte("catnip"))
	_ = tr.Commit()
	newRootHash, _ := tr.RootHash()

	trieStorage.EnterPruningBufferingMode()
	trieStorage.Prune(oldRootHash, data.OldRoot)
	trieStorage.CancelPrune(newRootHash, data.NewRoot)
	trieStorage.ExitPruningBufferingMode()

	trieStorage.CancelPrune(oldRootHash, data.NewRoot)

	bufferedHashes := trieStorage.pruningBuffer.removeAll()

	expectedHash := append(oldRootHash, byte(data.OldRoot))
	assert.Equal(t, append(expectedHash, byte(prune)), bufferedHashes[0])

	expectedHash = append(newRootHash, byte(data.NewRoot))
	assert.Equal(t, append(expectedHash, byte(cancelPrune)), bufferedHashes[1])

	expectedHash = append(oldRootHash, byte(data.NewRoot))
	assert.Equal(t, append(expectedHash, byte(cancelPrune)), bufferedHashes[2])
}

func TestIsPresentInLastSnapshotDbDoesNotPanicIfNoSnapshot(t *testing.T) {
	t.Parallel()

	_, trieStorage, _ := newEmptyTrie()
	assert.False(t, trieStorage.isPresentInLastSnapshotDb([]byte("rootHash")))
}

func TestIsPresentInLastSnapshotDb(t *testing.T) {
	//t.Parallel()

	tr, trieStorage, _ := newEmptyTrie()
	_ = tr.Update([]byte("doe"), []byte("reindeer"))

	_ = tr.Commit()
	rootHash1, _ := tr.RootHash()
	trieStorage.TakeSnapshot(rootHash1)
	time.Sleep(snapshotDelay)

	_ = tr.Update([]byte("dog"), []byte("puppy"))

	_ = tr.Commit()
	rootHash2, _ := tr.RootHash()
	trieStorage.TakeSnapshot(rootHash2)
	time.Sleep(snapshotDelay)

	trieStorage.storageOperationMutex.Lock()
	val, err := trieStorage.snapshots[0].Get(rootHash2)
	assert.Nil(t, val)
	assert.NotNil(t, err)

	val, err = trieStorage.snapshots[1].Get(rootHash2)
	assert.Nil(t, err)
	assert.NotNil(t, val)
	trieStorage.storageOperationMutex.Unlock()

	assert.True(t, trieStorage.isPresentInLastSnapshotDb(rootHash2))
}

func TestTrieSnapshotChecksOnlyLastSnapshotDbForTheHash(t *testing.T) {
	t.Parallel()

	tr, trieStorage, _ := newEmptyTrie()
	_ = tr.Update([]byte("doe"), []byte("reindeer"))

	_ = tr.Commit()
	rootHash1, _ := tr.RootHash()
	trieStorage.TakeSnapshot(rootHash1)
	time.Sleep(snapshotDelay)

	_ = tr.Update([]byte("dog"), []byte("puppy"))

	_ = tr.Commit()
	rootHash2, _ := tr.RootHash()
	trieStorage.TakeSnapshot(rootHash2)
	time.Sleep(snapshotDelay)

	trieStorage.storageOperationMutex.Lock()
	val, err := trieStorage.snapshots[0].Get(rootHash1)
	assert.Nil(t, err)
	assert.NotNil(t, val)

	val, err = trieStorage.snapshots[1].Get(rootHash1)
	assert.Nil(t, val)
	assert.NotNil(t, err)
	trieStorage.storageOperationMutex.Unlock()

	assert.False(t, trieStorage.isPresentInLastSnapshotDb(rootHash1))
}

func TestShouldNotRemoveSnapshotDbIfItIsStillInUse(t *testing.T) {
	t.Parallel()

	tr, trieStorage, _ := newEmptyTrie()
	_ = tr.Update([]byte("doe"), []byte("reindeer"))

	_ = tr.Commit()
	rootHash1, _ := tr.RootHash()
	trieStorage.TakeSnapshot(rootHash1)
	time.Sleep(snapshotDelay)

	_ = tr.Update([]byte("dog"), []byte("puppy"))

	_ = tr.Commit()
	rootHash2, _ := tr.RootHash()
	trieStorage.TakeSnapshot(rootHash2)
	time.Sleep(snapshotDelay)

	db := trieStorage.GetSnapshotThatContainsHash(rootHash1)

	_ = tr.Update([]byte("dog"), []byte("pup"))

	_ = tr.Commit()
	rootHash3, _ := tr.RootHash()
	trieStorage.TakeSnapshot(rootHash3)
	time.Sleep(snapshotDelay)

	val, err := db.Get(rootHash1)
	assert.Nil(t, err)
	assert.NotNil(t, val)

	db.DecreaseNumReferences()

	val, err = db.Get(rootHash1)
	assert.Nil(t, val)
	assert.NotNil(t, err)
}

func TestTrieCancelPruneOnFullPruningBufferKeepsQueuedPruneFromDeleting(t *testing.T) {
	t.Parallel()

	run := func(cancel bool) (*trieStorageManager, []byte) {
		tr, trieStorage, _ := newEmptyTrie()
		require.Nil(t, tr.Update([]byte("doe"), []byte("reindeer")))
		require.Nil(t, tr.Update([]byte("dog"), []byte("puppy")))
		require.Nil(t, tr.Commit())
		oldRootHash, _ := tr.RootHash()
		require.Nil(t, tr.Update([]byte("dog"), []byte("doee")))
		require.Nil(t, tr.Commit())
		trieStorage.CancelPrune(oldRootHash, data.NewRoot)

		trieStorage.pruningBuffer = newPruningBuffer(1)
		trieStorage.EnterPruningBufferingMode()
		trieStorage.Prune(oldRootHash, data.OldRoot)
		if cancel {
			trieStorage.CancelPrune(oldRootHash, data.OldRoot)
		}
		trieStorage.ExitPruningBufferingMode()
		trieStorage.Prune([]byte("flush"), data.OldRoot)

		return trieStorage, oldRootHash
	}

	trieStorage, oldRootHash := run(false)
	_, err := trieStorage.Database().Get(oldRootHash)
	require.NotNil(t, err, "control: the queued prune deletes the old root")

	trieStorage, oldRootHash = run(true)
	_, err = trieStorage.Database().Get(oldRootHash)
	assert.Nil(t, err)
	assert.Equal(t, 0, trieStorage.pruningBuffer.len())
}

func TestTrieCancelPruneIsAdmittedByPruningBufferFilledByAnotherRoot(t *testing.T) {
	t.Parallel()

	tr, trieStorage, _ := newEmptyTrie()
	require.Nil(t, tr.Update([]byte("doe"), []byte("reindeer")))
	require.Nil(t, tr.Update([]byte("dog"), []byte("puppy")))
	require.Nil(t, tr.Commit())
	oldRootHash, err := tr.RootHash()
	require.Nil(t, err)
	require.Nil(t, tr.Update([]byte("dog"), []byte("doee")))
	require.Nil(t, tr.Commit())
	trieStorage.CancelPrune(oldRootHash, data.NewRoot)

	trieStorage.pruningBuffer = newPruningBuffer(1)
	trieStorage.EnterPruningBufferingMode()
	trieStorage.Prune([]byte("other"), data.OldRoot)
	trieStorage.CancelPrune(oldRootHash, data.OldRoot)
	assert.Equal(t, 2, trieStorage.pruningBuffer.len())
	trieStorage.ExitPruningBufferingMode()

	// the first prune drains the buffer, so the cancel is applied before the old root is pruned
	trieStorage.Prune([]byte("flush"), data.OldRoot)
	trieStorage.Prune(oldRootHash, data.OldRoot)

	_, err = trieStorage.Database().Get(oldRootHash)
	assert.Nil(t, err)
	assert.Equal(t, 0, trieStorage.pruningBuffer.len())
}

// takeSnapshotAndWait asks for a snapshot (or a checkpoint) of the trie's current root and waits
// until the storage manager has gone through it.
func takeSnapshotAndWait(t *testing.T, tr *patriciaMerkleTrie, trieStorage *trieStorageManager, newDb bool) []byte {
	t.Helper()

	require.NoError(t, tr.Commit())
	rootHash, err := tr.RootHash()
	require.NoError(t, err)

	if newDb {
		trieStorage.TakeSnapshot(rootHash)
	} else {
		trieStorage.SetCheckpoint(rootHash)
	}
	require.Eventually(t, func() bool {
		trieStorage.storageOperationMutex.Lock()
		defer trieStorage.storageOperationMutex.Unlock()

		return trieStorage.pruningBlockingOps == 0
	}, 10*time.Second, 10*time.Millisecond, "the snapshot was not processed")

	return rootHash
}

// snapshotDirs returns the names of the snapshot directories on disk, in order.
func snapshotDirs(t *testing.T, trieStorage *trieStorageManager) []string {
	t.Helper()

	entries, err := os.ReadDir(trieStorage.snapshotDbCfg.FilePath)
	if err != nil {
		return []string{"unreadable: " + err.Error()}
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}

	return names
}

func requireSnapshotDirs(t *testing.T, trieStorage *trieStorageManager, expected ...string) {
	t.Helper()

	// a removed snapshot's directory is deleted in the background
	deadline := time.Now().Add(10 * time.Second)
	for {
		found := snapshotDirs(t, trieStorage)
		if assert.ObjectsAreEqual(expected, found) {
			return
		}
		if time.Now().After(deadline) {
			require.Equal(t, expected, found, "snapshot directories")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func closeSnapshots(trieStorage *trieStorageManager) {
	trieStorage.storageOperationMutex.Lock()
	defer trieStorage.storageOperationMutex.Unlock()

	for _, snapshot := range trieStorage.snapshots {
		_ = snapshot.Close()
	}
}

// A directory that already has the next snapshot's name is skipped, which leaves a gap in the ids
// of the snapshots in use. The snapshot that is rotated out is still the oldest one, and its own
// directory is the one deleted: the newer snapshots keep theirs and stay readable.
func TestSnapshotRotationRemovesTheOldestSnapshotWhenAnIdIsSkipped(t *testing.T) {
	t.Parallel()

	tr, trieStorage, _ := newEmptyTrie()
	t.Cleanup(func() {
		closeSnapshots(trieStorage)
		_ = os.RemoveAll(trieStorage.snapshotDbCfg.FilePath)
	})

	_ = tr.Update([]byte("doe"), []byte("reindeer"))
	rootHash0 := takeSnapshotAndWait(t, tr, trieStorage, true)
	_ = tr.Update([]byte("dog"), []byte("puppy"))
	rootHash1 := takeSnapshotAndWait(t, tr, trieStorage, true)
	requireSnapshotDirs(t, trieStorage, "0", "1")

	// something else owns the directory the next snapshot would take
	foreignDir := path.Join(trieStorage.snapshotDbCfg.FilePath, "2")
	require.NoError(t, os.Mkdir(foreignDir, os.ModePerm))

	_ = tr.Update([]byte("dogglesworth"), []byte("cat"))
	rootHash3 := takeSnapshotAndWait(t, tr, trieStorage, true)

	requireSnapshotDirs(t, trieStorage, "1", "2", "3")

	trieStorage.storageOperationMutex.Lock()
	require.Equal(t, 2, len(trieStorage.snapshots))
	trieStorage.storageOperationMutex.Unlock()

	require.Nil(t, trieStorage.GetSnapshotThatContainsHash(rootHash0), "the oldest snapshot was rotated out")
	for _, rootHash := range [][]byte{rootHash1, rootHash3} {
		snapshot := trieStorage.GetSnapshotThatContainsHash(rootHash)
		require.NotNil(t, snapshot)
		val, err := snapshot.Get(rootHash)
		require.NoError(t, err)
		require.NotNil(t, val)
		snapshot.DecreaseNumReferences()
	}

	// the snapshot kept in the directory "1" is on disk: a restart finds it there
	closeSnapshots(trieStorage)
	_, restartedStorage, _ := newEmptyTrieAt(trieStorage.snapshotDbCfg.FilePath)
	t.Cleanup(func() { closeSnapshots(restartedStorage) })

	snapshot := restartedStorage.GetSnapshotThatContainsHash(rootHash1)
	require.NotNil(t, snapshot, "the snapshot that was not rotated out lost its directory")
}

// A node that starts with a snapshot directory missing in the middle of the sequence rotates the
// oldest snapshot out, and deletes that snapshot's directory, not the one the gap stands for.
func TestSnapshotRotationAfterRestartWithAMissingSnapshotDirectory(t *testing.T) {
	t.Parallel()

	tr, trieStorage, _ := newEmptyTrie()
	snapshotsPath := trieStorage.snapshotDbCfg.FilePath
	t.Cleanup(func() { _ = os.RemoveAll(snapshotsPath) })

	_ = tr.Update([]byte("doe"), []byte("reindeer"))
	rootHash0 := takeSnapshotAndWait(t, tr, trieStorage, true)
	_ = tr.Update([]byte("dog"), []byte("puppy"))
	rootHash1 := takeSnapshotAndWait(t, tr, trieStorage, true)
	requireSnapshotDirs(t, trieStorage, "0", "1")
	closeSnapshots(trieStorage)

	// the snapshots are now 0 and 2: the id 1 is missing
	require.NoError(t, os.Rename(path.Join(snapshotsPath, "1"), path.Join(snapshotsPath, "2")))

	restartedTr, restartedStorage, _ := newEmptyTrieAt(snapshotsPath)
	t.Cleanup(func() { closeSnapshots(restartedStorage) })
	requireSnapshotDirs(t, restartedStorage, "0", "2")

	_ = restartedTr.Update([]byte("dogglesworth"), []byte("cat"))
	rootHash3 := takeSnapshotAndWait(t, restartedTr, restartedStorage, true)

	requireSnapshotDirs(t, restartedStorage, "2", "3")
	require.Nil(t, restartedStorage.GetSnapshotThatContainsHash(rootHash0))
	for _, rootHash := range [][]byte{rootHash1, rootHash3} {
		snapshot := restartedStorage.GetSnapshotThatContainsHash(rootHash)
		require.NotNil(t, snapshot)
		snapshot.DecreaseNumReferences()
	}
}

// A snapshot that is rotated out while a reader still uses it is kept until that reader is done,
// and then its own directory is deleted, also when the ids of the snapshots have a gap.
func TestSnapshotInUseIsRemovedFromItsOwnDirectoryWhenReleased(t *testing.T) {
	t.Parallel()

	tr, trieStorage, _ := newEmptyTrie()
	t.Cleanup(func() {
		closeSnapshots(trieStorage)
		_ = os.RemoveAll(trieStorage.snapshotDbCfg.FilePath)
	})

	_ = tr.Update([]byte("doe"), []byte("reindeer"))
	rootHash0 := takeSnapshotAndWait(t, tr, trieStorage, true)
	_ = tr.Update([]byte("dog"), []byte("puppy"))
	rootHash1 := takeSnapshotAndWait(t, tr, trieStorage, true)

	inUse := trieStorage.GetSnapshotThatContainsHash(rootHash0)
	require.NotNil(t, inUse)

	require.NoError(t, os.Mkdir(path.Join(trieStorage.snapshotDbCfg.FilePath, "2"), os.ModePerm))
	_ = tr.Update([]byte("dogglesworth"), []byte("cat"))
	_ = takeSnapshotAndWait(t, tr, trieStorage, true)

	// rotated out, but still read
	requireSnapshotDirs(t, trieStorage, "0", "1", "2", "3")
	val, err := inUse.Get(rootHash0)
	require.NoError(t, err)
	require.NotNil(t, val)

	inUse.DecreaseNumReferences()
	requireSnapshotDirs(t, trieStorage, "1", "2", "3")

	// releasing it once more does not remove anything else
	inUse.DecreaseNumReferences()
	snapshot := trieStorage.GetSnapshotThatContainsHash(rootHash1)
	require.NotNil(t, snapshot)
	snapshot.DecreaseNumReferences()
	requireSnapshotDirs(t, trieStorage, "1", "2", "3")
}

// A snapshot asked for a root that the newest snapshot database already holds, from an earlier
// snapshot or from a checkpoint, is not taken again: no database is created and none is rotated out.
func TestSnapshotOfARootAlreadyInTheNewestSnapshotDbDoesNotRotate(t *testing.T) {
	t.Parallel()

	tr, trieStorage, _ := newEmptyTrie()
	t.Cleanup(func() {
		closeSnapshots(trieStorage)
		_ = os.RemoveAll(trieStorage.snapshotDbCfg.FilePath)
	})

	_ = tr.Update([]byte("doe"), []byte("reindeer"))
	rootHash0 := takeSnapshotAndWait(t, tr, trieStorage, true)
	_ = tr.Update([]byte("dog"), []byte("puppy"))
	rootHash1 := takeSnapshotAndWait(t, tr, trieStorage, true)
	requireSnapshotDirs(t, trieStorage, "0", "1")

	// the same root again, as a snapshot
	require.Equal(t, rootHash1, takeSnapshotAndWait(t, tr, trieStorage, true))
	requireSnapshotDirs(t, trieStorage, "0", "1")

	// a checkpoint puts a new root in the newest database; a snapshot of that root finds it there
	_ = tr.Update([]byte("dogglesworth"), []byte("cat"))
	rootHash2 := takeSnapshotAndWait(t, tr, trieStorage, false)
	require.Equal(t, rootHash2, takeSnapshotAndWait(t, tr, trieStorage, true))
	requireSnapshotDirs(t, trieStorage, "0", "1")

	trieStorage.storageOperationMutex.Lock()
	require.Equal(t, 2, len(trieStorage.snapshots))
	require.Equal(t, 2, trieStorage.snapshotId)
	trieStorage.storageOperationMutex.Unlock()

	for _, rootHash := range [][]byte{rootHash0, rootHash1, rootHash2} {
		snapshot := trieStorage.GetSnapshotThatContainsHash(rootHash)
		require.NotNil(t, snapshot)
		snapshot.DecreaseNumReferences()
	}

	// the next new root rotates as usual
	_ = tr.Update([]byte("horse"), []byte("mustang"))
	_ = takeSnapshotAndWait(t, tr, trieStorage, true)
	requireSnapshotDirs(t, trieStorage, "1", "2")
}

// closeCountingDb counts how many times it was closed.
type closeCountingDb struct {
	data.DBWriteCacher
	numCloseCalls int
	errClose      error
}

func (ccd *closeCountingDb) Close() error {
	ccd.numCloseCalls++
	return ccd.errClose
}

// A snapshot db marked for removal is closed and deleted once: when it is marked, if nobody uses it,
// or when its last reader releases it. Marking or releasing it again does nothing more.
func TestSnapshotDb_IsRemovedOnce(t *testing.T) {
	t.Parallel()

	newDb := func(t *testing.T) (*snapshotDb, *closeCountingDb, string) {
		dir := path.Join(t.TempDir(), "0")
		require.NoError(t, os.Mkdir(dir, os.ModePerm))
		db := &closeCountingDb{DBWriteCacher: memorydb.New()}

		return &snapshotDb{DBWriteCacher: db, path: dir}, db, dir
	}
	requireDeleted := func(t *testing.T, dir string) {
		require.Eventually(t, func() bool {
			_, err := os.Stat(dir)
			return os.IsNotExist(err)
		}, 10*time.Second, 10*time.Millisecond)
	}

	t.Run("not in use: removed when marked", func(t *testing.T) {
		t.Parallel()

		snapshot, db, dir := newDb(t)
		snapshot.MarkForRemoval()
		require.Equal(t, 1, db.numCloseCalls)
		require.True(t, snapshot.removed)
		requireDeleted(t, dir)

		snapshot.MarkForRemoval()
		snapshot.DecreaseNumReferences()
		require.Equal(t, 1, db.numCloseCalls)
	})

	t.Run("in use: removed by the last release", func(t *testing.T) {
		t.Parallel()

		snapshot, db, dir := newDb(t)
		snapshot.IncreaseNumReferences()
		snapshot.IncreaseNumReferences()
		snapshot.MarkForRemoval()
		snapshot.DecreaseNumReferences()
		require.Equal(t, 0, db.numCloseCalls)
		require.False(t, snapshot.removed)
		require.True(t, directoryExists(dir))

		snapshot.DecreaseNumReferences()
		require.Equal(t, 1, db.numCloseCalls)
		require.True(t, snapshot.removed)
		requireDeleted(t, dir)

		snapshot.DecreaseNumReferences()
		snapshot.MarkForRemoval()
		require.Equal(t, 1, db.numCloseCalls)
	})

	t.Run("a db that does not close keeps its directory, and is tried again", func(t *testing.T) {
		t.Parallel()

		snapshot, db, dir := newDb(t)
		db.errClose = errors.New("close failed")
		snapshot.MarkForRemoval()
		require.Equal(t, 1, db.numCloseCalls)

		// The directory is deleted in the background, so its presence alone proves little: the
		// snapshot db records whether that deletion was started.
		require.False(t, snapshot.removed)
		require.True(t, directoryExists(dir))

		db.errClose = nil
		snapshot.DecreaseNumReferences()
		require.Equal(t, 2, db.numCloseCalls)
		require.True(t, snapshot.removed)
		requireDeleted(t, dir)

		snapshot.DecreaseNumReferences()
		require.Equal(t, 2, db.numCloseCalls)
	})

	t.Run("a db with no directory of its own is never removed", func(t *testing.T) {
		t.Parallel()

		db := &closeCountingDb{DBWriteCacher: memorydb.New()}
		snapshot := &snapshotDb{DBWriteCacher: db}
		snapshot.MarkForRemoval()
		snapshot.DecreaseNumReferences()
		require.Equal(t, 0, db.numCloseCalls)
	})
}
