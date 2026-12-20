package state

import (
	"context"
	"sync"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/crypto/hashing"
	"github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/tools/check"
	"github.com/klever-io/klever-go/tools/marshal"
)

// PeerAccountsDB will save and synchronize data from peer processor, plus will synchronize with nodesCoordinator
type PeerAccountsDB struct {
	*AccountsDB
}

// NewPeerAccountsDB creates a new account manager
func NewPeerAccountsDB(
	trie data.Trie,
	hasher hashing.Hasher,
	marshalizer marshal.Marshalizer,
	accountFactory AccountFactory,
	processingMode core.NodeProcessingMode,
) (*PeerAccountsDB, error) {
	if check.IfNil(trie) {
		return nil, common.ErrNilTrie
	}
	if check.IfNil(hasher) {
		return nil, common.ErrNilHasher
	}
	if check.IfNil(marshalizer) {
		return nil, common.ErrNilMarshalizer
	}
	if check.IfNil(accountFactory) {
		return nil, common.ErrNilAccountFactory
	}

	numCheckpoints := getNumAccountsCheckpoints(trie.GetStorageManager())
	return &PeerAccountsDB{
		&AccountsDB{
			mainTrie:       trie,
			hasher:         hasher,
			marshalizer:    marshalizer,
			accountFactory: accountFactory,
			entries:        make([]JournalAccountEntry, 0),
			dataTries:      NewDataTriesHolder(),
			mutOp:          sync.RWMutex{},
			numCheckpoints: numCheckpoints,
			loadCodeMeasurements: &loadingMeasurements{
				identifier: "load code",
			},
			processingMode: processingMode,
		},
	}, nil
}

// SnapshotState triggers the snapshotting process of the state trie
func (adb *PeerAccountsDB) SnapshotState(rootHash []byte, _ context.Context) {
	log.Trace("peerAccountsDB.SnapshotState", "root hash", rootHash)
	trieStorageManager := adb.mainTrie.GetStorageManager()

	trieStorageManager.EnterPruningBufferingMode()
	trieStorageManager.TakeSnapshot(rootHash)
	trieStorageManager.ExitPruningBufferingMode()

	adb.recordCheckpoint(trieStorageManager)
}

// SetStateCheckpoint triggers the checkpointing process of the state trie
func (adb *PeerAccountsDB) SetStateCheckpoint(rootHash []byte, _ context.Context) {
	log.Trace("peerAccountsDB.SetStateCheckpoint", "root hash", rootHash)
	trieStorageManager := adb.mainTrie.GetStorageManager()

	trieStorageManager.EnterPruningBufferingMode()
	trieStorageManager.SetCheckpoint(rootHash)
	trieStorageManager.ExitPruningBufferingMode()

	adb.recordCheckpoint(trieStorageManager)
}

func (adb *PeerAccountsDB) recordCheckpoint(trieStorageManager data.StorageManager) {
	if adb.processingMode == core.ImportDb {
		adb.increaseNumCheckpoints(trieStorageManager)
		return
	}

	go adb.increaseNumCheckpoints(trieStorageManager)
}

// RecreateAllTries recreates all the tries from the accounts DB
func (adb *PeerAccountsDB) RecreateAllTries(rootHash []byte, _ context.Context) (map[string]data.Trie, error) {
	recreatedTrie, err := adb.mainTrie.Recreate(rootHash)
	if err != nil {
		return nil, err
	}

	allTries := make(map[string]data.Trie)
	allTries[string(rootHash)] = recreatedTrie

	return allTries, nil
}

// IsInterfaceNil returns true if there is no value under the interface
func (adb *PeerAccountsDB) IsInterfaceNil() bool {
	return adb == nil
}
