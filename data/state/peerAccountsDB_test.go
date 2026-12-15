package state_test

import (
	"context"
	"encoding/binary"
	"testing"
	"time"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/tools/check"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type peerCheckpointCall struct {
	name string
	call func(adb *state.PeerAccountsDB, rootHash []byte)
}

func peerCheckpointCalls() []peerCheckpointCall {
	return []peerCheckpointCall{
		{
			name: "SnapshotState",
			call: func(adb *state.PeerAccountsDB, rootHash []byte) {
				adb.SnapshotState(rootHash, context.Background())
			},
		},
		{
			name: "SetStateCheckpoint",
			call: func(adb *state.PeerAccountsDB, rootHash []byte) {
				adb.SetStateCheckpoint(rootHash, context.Background())
			},
		},
	}
}

func newPeerAccountsDBOnStorageManager(
	t *testing.T,
	storageManager *mock.StorageManagerStub,
	processingMode core.NodeProcessingMode,
) *state.PeerAccountsDB {
	t.Helper()

	adb, err := state.NewPeerAccountsDB(
		&mock.TrieStub{
			GetStorageManagerCalled: func() data.StorageManager {
				return storageManager
			},
		},
		&mock.HasherMock{},
		&mock.MarshalizerMock{},
		&mock.AccountsFactoryStub{},
		processingMode,
	)
	require.NoError(t, err)

	return adb
}

func savedNumCheckpoints(db data.DBWriteCacher) uint32 {
	val, err := db.Get([]byte("state checkpoint"))
	if err != nil || len(val) < 4 {
		return 0
	}

	return binary.BigEndian.Uint32(val)
}

func TestNewPeerAccountsDB_WithNilTrieShouldErr(t *testing.T) {
	t.Parallel()

	adb, err := state.NewPeerAccountsDB(
		nil,
		&mock.HasherMock{},
		&mock.MarshalizerMock{},
		&mock.AccountsFactoryStub{},
		core.Normal,
	)

	assert.True(t, check.IfNil(adb))
	assert.Equal(t, common.ErrNilTrie, err)
}

func TestNewPeerAccountsDB_WithNilHasherShouldErr(t *testing.T) {
	t.Parallel()

	adb, err := state.NewPeerAccountsDB(
		&mock.TrieStub{},
		nil,
		&mock.MarshalizerMock{},
		&mock.AccountsFactoryStub{},
		core.Normal,
	)

	assert.True(t, check.IfNil(adb))
	assert.Equal(t, common.ErrNilHasher, err)
}

func TestNewPeerAccountsDB_WithNilMarshalizerShouldErr(t *testing.T) {
	t.Parallel()

	adb, err := state.NewPeerAccountsDB(
		&mock.TrieStub{},
		&mock.HasherMock{},
		nil,
		&mock.AccountsFactoryStub{},
		core.Normal,
	)

	assert.True(t, check.IfNil(adb))
	assert.Equal(t, common.ErrNilMarshalizer, err)
}

func TestNewPeerAccountsDB_WithNilAddressFactoryShouldErr(t *testing.T) {
	t.Parallel()

	adb, err := state.NewPeerAccountsDB(
		&mock.TrieStub{},
		&mock.HasherMock{},
		&mock.MarshalizerMock{},
		nil,
		core.Normal,
	)

	assert.True(t, check.IfNil(adb))
	assert.Equal(t, common.ErrNilAccountFactory, err)
}

func TestNewPeerAccountsDB_OkValsShouldWork(t *testing.T) {
	t.Parallel()

	adb, err := state.NewPeerAccountsDB(
		&mock.TrieStub{
			GetStorageManagerCalled: func() data.StorageManager {
				return &mock.StorageManagerStub{
					DatabaseCalled: func() data.DBWriteCacher {
						return mock.NewMemDbMock()
					},
				}
			},
		},
		&mock.HasherMock{},
		&mock.MarshalizerMock{},
		&mock.AccountsFactoryStub{},
		core.Normal,
	)

	assert.Nil(t, err)
	assert.False(t, check.IfNil(adb))
}

func TestPeerAccountsDB_SnapshotState(t *testing.T) {
	t.Parallel()

	enterCalled := false
	exitCalled := false
	snapshotCalled := false
	rootHash := []byte("root-hash")

	adb, _ := state.NewPeerAccountsDB(
		&mock.TrieStub{
			GetStorageManagerCalled: func() data.StorageManager {
				return &mock.StorageManagerStub{
					DatabaseCalled: func() data.DBWriteCacher {
						return mock.NewMemDbMock()
					},
					EnterPruningBufferingModeCalled: func() {
						enterCalled = true
					},
					ExitPruningBufferingModeCalled: func() {
						exitCalled = true
					},
					TakeSnapshotCalled: func(hash []byte) {
						snapshotCalled = true
						assert.Equal(t, rootHash, hash)
					},
				}
			},
		},
		&mock.HasherMock{},
		&mock.MarshalizerMock{},
		&mock.AccountsFactoryStub{},
		core.Normal,
	)

	adb.SnapshotState(rootHash, nil)

	assert.True(t, enterCalled)
	assert.True(t, exitCalled)
	assert.True(t, snapshotCalled)
}

func TestPeerAccountsDB_SetStateCheckpoint(t *testing.T) {
	t.Parallel()

	enterCalled := false
	exitCalled := false
	checkpointCalled := false
	rootHash := []byte("checkpoint-root")

	adb, _ := state.NewPeerAccountsDB(
		&mock.TrieStub{
			GetStorageManagerCalled: func() data.StorageManager {
				return &mock.StorageManagerStub{
					DatabaseCalled: func() data.DBWriteCacher {
						return mock.NewMemDbMock()
					},
					EnterPruningBufferingModeCalled: func() {
						enterCalled = true
					},
					ExitPruningBufferingModeCalled: func() {
						exitCalled = true
					},
					SetCheckpointCalled: func(hash []byte) {
						checkpointCalled = true
						assert.Equal(t, rootHash, hash)
					},
				}
			},
		},
		&mock.HasherMock{},
		&mock.MarshalizerMock{},
		&mock.AccountsFactoryStub{},
		core.Normal,
	)

	adb.SetStateCheckpoint(rootHash, nil)

	assert.True(t, enterCalled)
	assert.True(t, exitCalled)
	assert.True(t, checkpointCalled)
}

func TestPeerAccountsDB_RecreateAllTries(t *testing.T) {
	t.Parallel()

	t.Run("successful recreation", func(t *testing.T) {
		t.Parallel()

		rootHash := []byte("trie-root")
		recreatedTrie := &mock.TrieStub{}

		adb, _ := state.NewPeerAccountsDB(
			&mock.TrieStub{
				GetStorageManagerCalled: func() data.StorageManager {
					return &mock.StorageManagerStub{
						DatabaseCalled: func() data.DBWriteCacher {
							return mock.NewMemDbMock()
						},
					}
				},
				RecreateCalled: func(root []byte) (data.Trie, error) {
					assert.Equal(t, rootHash, root)
					return recreatedTrie, nil
				},
			},
			&mock.HasherMock{},
			&mock.MarshalizerMock{},
			&mock.AccountsFactoryStub{},
			core.Normal,
		)

		tries, err := adb.RecreateAllTries(rootHash, nil)
		assert.Nil(t, err)
		assert.NotNil(t, tries)
		assert.Equal(t, 1, len(tries))
		assert.Equal(t, recreatedTrie, tries[string(rootHash)])
	})

	t.Run("recreation error", func(t *testing.T) {
		t.Parallel()

		rootHash := []byte("trie-root")
		expectedErr := common.ErrNilTrie

		adb, _ := state.NewPeerAccountsDB(
			&mock.TrieStub{
				GetStorageManagerCalled: func() data.StorageManager {
					return &mock.StorageManagerStub{
						DatabaseCalled: func() data.DBWriteCacher {
							return mock.NewMemDbMock()
						},
					}
				},
				RecreateCalled: func(root []byte) (data.Trie, error) {
					return nil, expectedErr
				},
			},
			&mock.HasherMock{},
			&mock.MarshalizerMock{},
			&mock.AccountsFactoryStub{},
			core.Normal,
		)

		tries, err := adb.RecreateAllTries(rootHash, nil)
		assert.Equal(t, expectedErr, err)
		assert.Nil(t, tries)
	})
}

func TestPeerAccountsDB_QueuesTheCheckpointInsidePruningBufferingMode(t *testing.T) {
	t.Parallel()

	for _, checkpoint := range peerCheckpointCalls() {
		t.Run(checkpoint.name, func(t *testing.T) {
			t.Parallel()

			db := mock.NewMemDbMock()
			events := make([]string, 0)
			storageManager := &mock.StorageManagerStub{
				DatabaseCalled: func() data.DBWriteCacher {
					return db
				},
				EnterPruningBufferingModeCalled: func() {
					events = append(events, "enter")
				},
				ExitPruningBufferingModeCalled: func() {
					events = append(events, "exit")
				},
				TakeSnapshotCalled: func(_ []byte) {
					events = append(events, "queue")
				},
				SetCheckpointCalled: func(_ []byte) {
					events = append(events, "queue")
				},
			}
			adb := newPeerAccountsDBOnStorageManager(t, storageManager, core.Normal)

			checkpoint.call(adb, []byte("root-hash"))

			assert.Equal(t, []string{"enter", "queue", "exit"}, events)
		})
	}
}

func TestPeerAccountsDB_CheckpointReturnsBeforeTheBatchDelayElapses(t *testing.T) {
	t.Parallel()

	for _, checkpoint := range peerCheckpointCalls() {
		t.Run(checkpoint.name, func(t *testing.T) {
			t.Parallel()

			db := mock.NewMemDbMock()
			batchDelayElapsed := make(chan struct{})
			storageManager := &mock.StorageManagerStub{
				DatabaseCalled: func() data.DBWriteCacher {
					return db
				},
				GetSnapshotDbBatchDelayCalled: func() int {
					<-batchDelayElapsed
					return 0
				},
			}
			adb := newPeerAccountsDBOnStorageManager(t, storageManager, core.Normal)

			returned := make(chan struct{})
			go func() {
				checkpoint.call(adb, []byte("root-hash"))
				close(returned)
			}()

			select {
			case <-returned:
			case <-time.After(time.Second):
				assert.Fail(t, "the call waited for the snapshot batch delay")
			}
			assert.Equal(t, uint32(0), savedNumCheckpoints(db))

			close(batchDelayElapsed)

			assert.Eventually(t, func() bool {
				return savedNumCheckpoints(db) == 1
			}, time.Second, time.Millisecond)
			assert.Equal(t, uint32(1), adb.GetNumCheckpoints())
		})
	}
}

func TestPeerAccountsDB_ConcurrentCheckpointsSaveTheFinalCount(t *testing.T) {
	t.Parallel()

	numCheckpoints := 50
	db := mock.NewMemDbMock()
	storageManager := &mock.StorageManagerStub{
		DatabaseCalled: func() data.DBWriteCacher {
			return db
		},
	}
	adb := newPeerAccountsDBOnStorageManager(t, storageManager, core.Normal)

	calls := peerCheckpointCalls()
	for i := range numCheckpoints {
		calls[i%len(calls)].call(adb, []byte("root-hash"))
	}

	assert.Eventually(t, func() bool {
		return adb.GetNumCheckpoints() == uint32(numCheckpoints) &&
			savedNumCheckpoints(db) == uint32(numCheckpoints)
	}, time.Second, time.Millisecond)
}

func TestPeerAccountsDB_ImportDbSavesTheCheckpointCountBeforeReturning(t *testing.T) {
	t.Parallel()

	for _, checkpoint := range peerCheckpointCalls() {
		t.Run(checkpoint.name, func(t *testing.T) {
			t.Parallel()

			db := mock.NewMemDbMock()
			storageManager := &mock.StorageManagerStub{
				DatabaseCalled: func() data.DBWriteCacher {
					return db
				},
			}
			adb := newPeerAccountsDBOnStorageManager(t, storageManager, core.ImportDb)

			checkpoint.call(adb, []byte("root-hash"))

			assert.Equal(t, uint32(1), savedNumCheckpoints(db))
			assert.Equal(t, uint32(1), adb.GetNumCheckpoints())
		})
	}
}
