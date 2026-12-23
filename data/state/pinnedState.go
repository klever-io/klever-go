package state

import (
	"context"
	"sync"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/tools/check"
	"github.com/klever-io/klever-go/tools/marshal"
)

// PinnedState reads the accounts of one committed root, whatever is committed after it. It
// has its own trie, so its reads do not take the lock that block processing needs, and
// pruning is buffered until Release so that the root stays in storage.
type PinnedState struct {
	trie           data.Trie
	marshalizer    marshal.Marshalizer
	accountFactory AccountFactory
	release        func()
}

// PinCommittedState pins the last committed root. It reads only the root node, so it is
// cheap enough for the commit goroutine. The caller must call Release.
func (adb *AccountsDB) PinCommittedState() (*PinnedState, error) {
	adb.mutOp.Lock()
	defer adb.mutOp.Unlock()

	if len(adb.lastRootHash) == 0 {
		return nil, ErrStateRootUnavailable
	}

	storageManager := adb.mainTrie.GetStorageManager()
	storageManager.EnterPruningBufferingMode()
	trie, err := adb.mainTrie.RecreateFromMainDb(adb.lastRootHash)
	if err != nil {
		storageManager.ExitPruningBufferingMode()
		return nil, err
	}

	return &PinnedState{
		trie:           trie,
		marshalizer:    adb.marshalizer,
		accountFactory: adb.accountFactory,
		release:        sync.OnceFunc(storageManager.ExitPruningBufferingMode),
	}, nil
}

// GetAccount returns an existing account without its data trie.
func (ps *PinnedState) GetAccount(address []byte) (AccountHandler, error) {
	val, err := ps.trie.Get(address)
	if err != nil {
		return nil, err
	}
	if val == nil {
		return nil, common.ErrAccNotFound
	}

	account, err := ps.accountFactory.CreateAccount(address)
	if err != nil {
		return nil, err
	}
	if check.IfNil(account) {
		return nil, common.ErrNilAccountHandler
	}

	return account, ps.marshalizer.Unmarshal(account, val)
}

// GetAllLeaves walks the data trie stored under rootHash, the root hash of a pinned account.
func (ps *PinnedState) GetAllLeaves(rootHash []byte, ctx context.Context) (*data.TrieIteratorChannels, error) {
	return ps.trie.GetAllLeavesOnChannel(rootHash, ctx)
}

// Release lets pruning resume. Calls after the first do nothing.
func (ps *PinnedState) Release() {
	ps.release()
}
