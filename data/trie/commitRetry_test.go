package trie

import (
	"encoding/hex"
	"errors"
	"fmt"
	"testing"

	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/data"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errInjectedPut = errors.New("injected put failure")

// failOncePutDb fails the failAt-th Put (1-based) and stores every other one.
type failOncePutDb struct {
	*mock.MemDbMock
	puts   int
	failAt int
}

func newFailOncePutDb(failAt int) *failOncePutDb {
	return &failOncePutDb{MemDbMock: mock.NewMemDbMock(), failAt: failAt}
}

func (db *failOncePutDb) Put(key, val []byte) error {
	db.puts++
	if db.puts == db.failAt {
		return errInjectedPut
	}
	return db.MemDbMock.Put(key, val)
}

func requireAllInDb(t *testing.T, db data.DBWriteCacher, hashes data.ModifiedHashes) {
	t.Helper()

	for h := range hashes {
		key, err := hex.DecodeString(h)
		require.NoError(t, err)

		_, err = db.Get(key)
		require.NoError(t, err, "node %s missing from db", h)
	}
}

// allNodeHashes runs setHash before the commit under test, so that commit starts
// from already hashed nodes.
func allNodeHashes(t *testing.T, n node) data.ModifiedHashes {
	t.Helper()

	require.Nil(t, n.setHash())
	hashes := make(data.ModifiedHashes)
	require.Nil(t, n.getDirtyHashes(hashes))
	return hashes
}

func TestNode_commitRetryAfterFailedPutWritesEveryNode(t *testing.T) {
	t.Parallel()

	newLeaf := func() node { return getLn(getTestMarshalizerAndHasher()) }
	newBranch := func() node {
		bn, _ := getBnAndCollapsedBn(getTestMarshalizerAndHasher())
		return bn
	}
	newExtension := func() node { return getCanonicalEn() }

	testCases := []struct {
		name           string
		newNode        func() node
		failAt         int
		numNodes       int
		checkAfterFail func(t *testing.T, n node)
	}{
		{name: "leaf own put", newNode: newLeaf, failAt: 1, numNodes: 1},
		{
			// puts run child 2, child 6, child 13, then the branch
			name:     "branch child put",
			newNode:  newBranch,
			failAt:   2,
			numNodes: 4,
			checkAfterFail: func(t *testing.T, n node) {
				assert.True(t, n.(*branchNode).children[6].isDirty())
			},
		},
		{name: "branch own put", newNode: newBranch, failAt: 4, numNodes: 4},
		// puts run the three leaves, the branch child, then the extension
		{name: "extension child put", newNode: newExtension, failAt: 3, numNodes: 5},
		{name: "extension own put", newNode: newExtension, failAt: 5, numNodes: 5},
	}

	for _, tc := range testCases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			db := newFailOncePutDb(tc.failAt)
			n := tc.newNode()
			hashes := allNodeHashes(t, n)
			require.Len(t, hashes, tc.numNodes)

			err := n.commit(false, 0, 5, db, db)
			assert.Equal(t, errInjectedPut, err)
			assert.True(t, n.isDirty())
			if tc.checkAfterFail != nil {
				tc.checkAfterFail(t, n)
			}

			err = n.commit(false, 0, 5, db, db)
			assert.Nil(t, err)
			assert.False(t, n.isDirty())
			// one extra put for the failed one: persisted nodes are not rewritten
			assert.Equal(t, tc.numNodes+1, db.puts)
			requireAllInDb(t, db, hashes)
		})
	}
}

func TestPatriciaMerkleTrie_CommitRetryAfterFailedPutPersistsEveryNode(t *testing.T) {
	t.Parallel()

	const numNodes = 6

	// level 5 keeps the whole trie in memory, level 1 collapses during the commit
	for _, maxTrieLevelInMemory := range []uint{5, 1} {
		// the last put is the root, behind the clean-root early return of Commit
		for failAt := 1; failAt <= numNodes; failAt++ {
			maxTrieLevelInMemory, failAt := maxTrieLevelInMemory, failAt
			t.Run(fmt.Sprintf("level %d failAt %d", maxTrieLevelInMemory, failAt), func(t *testing.T) {
				t.Parallel()

				db := newFailOncePutDb(failAt)
				tr := initTrie()
				tr.trieStorage.(*trieStorageManager).db = db
				tr.maxTrieLevelInMemory = maxTrieLevelInMemory
				hashes := allNodeHashes(t, tr.root)
				require.Len(t, hashes, numNodes)

				err := tr.Commit()
				assert.Equal(t, errInjectedPut, err)
				assert.True(t, tr.root.isDirty())

				err = tr.Commit()
				assert.Nil(t, err)
				assert.False(t, tr.root.isDirty())
				assert.Equal(t, numNodes+1, db.puts)
				requireAllInDb(t, db, hashes)
			})
		}
	}
}
