package state_test

import (
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/state"
	"github.com/stretchr/testify/require"
)

func TestAccountsDB_PinCommittedStateOutlivesPruning(t *testing.T) {
	t.Parallel()

	adb := newPruningProofAccountsDB(t, mock.NewMemDbMock(), &mock.ProtobufMarshalizerMock{})
	_, err := adb.PinCommittedState()
	require.ErrorIs(t, err, state.ErrStateRootUnavailable, "nothing is committed yet")

	address := make([]byte, 32)
	address[0] = 1
	other := make([]byte, 32)
	other[0] = 2
	// changes the account and prunes the root before the change, as a new block does
	commit := func() []byte {
		oldRoot, err := adb.RootHash()
		require.NoError(t, err)
		putBalance(t, adb, address, 10)
		putBalance(t, adb, other, 1) // two accounts, so that the read has to load nodes from storage
		newRoot, err := adb.Commit()
		require.NoError(t, err)
		adb.CancelPrune(newRoot, data.NewRoot)
		adb.PruneTrie(oldRoot, data.OldRoot)
		return newRoot
	}
	requireBalance := func(pinned *state.PinnedState, want int64) {
		t.Helper()
		account, err := pinned.GetAccount(address)
		require.NoError(t, err)
		require.Equal(t, want, account.(state.UserAccountHandler).GetBalance(nil, false))
	}

	pinnedRoot := commit()
	pinned, err := adb.PinCommittedState()
	require.NoError(t, err)
	commit()
	commit()

	requireBalance(pinned, 10)
	require.True(t, adb.IsRootHashAvailable(pinnedRoot))
	require.Equal(t, 0, adb.NumTrackedDataTries())
	_, err = pinned.GetAccount(make([]byte, 32))
	require.ErrorIs(t, err, common.ErrAccNotFound)

	pinned.Release()
	pinned.Release()
	commit()
	require.False(t, adb.IsRootHashAvailable(pinnedRoot), "pruning must resume")

	// a second Release must not undo another pin
	secondRoot, err := adb.RootHash()
	require.NoError(t, err)
	second, err := adb.PinCommittedState()
	require.NoError(t, err)
	pinned.Release()
	commit()
	commit()
	require.True(t, adb.IsRootHashAvailable(secondRoot))
	requireBalance(second, 40)
	second.Release()
}

func TestAccountsDB_PinCommittedStateFailsWithoutBlockingPruning(t *testing.T) {
	t.Parallel()

	db := mock.NewMemDbMock()
	adb := newPruningProofAccountsDB(t, db, &mock.ProtobufMarshalizerMock{})
	address := make([]byte, 32)
	address[0] = 1
	commit := func() []byte {
		putBalance(t, adb, address, 10)
		root, err := adb.Commit()
		require.NoError(t, err)
		adb.CancelPrune(root, data.NewRoot)
		return root
	}

	missingRoot := commit()
	node, err := db.Get(missingRoot)
	require.NoError(t, err)
	require.NoError(t, db.Remove(missingRoot))
	_, err = adb.PinCommittedState()
	require.ErrorIs(t, err, data.ErrHashNotFound)

	require.NoError(t, db.Put(missingRoot, node))
	commit()
	adb.PruneTrie(missingRoot, data.OldRoot)
	require.False(t, adb.IsRootHashAvailable(missingRoot), "a failed pin must not keep pruning buffered")
}
