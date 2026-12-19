package peer_test

import (
	"bytes"
	"math/rand"
	"slices"
	"testing"

	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/process/peer"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/state/factory"
	"github.com/klever-io/klever-go/data/trie"
	"github.com/klever-io/klever-go/sharding"
	"github.com/stretchr/testify/require"
)

// The nodes coordinator sorts the jailed validators with sharding.CompareTrieLeafOrder
// before promoting them, without a fork gate, because the list it receives is already
// in that order. This pins the walk-to-list half of that claim: GetValidatorInfoForRootHash
// returns validators in peer-trie leaf order, keyed by their BLS public key. It does not
// cover the validators kapp keying each peer account by its BLS key when it is claimed.
func TestValidatorStatistics_GetValidatorInfoForRootHashFollowsTrieLeafOrder(t *testing.T) {
	t.Parallel()

	arguments := createMockArguments()
	storageManager, err := trie.NewTrieStorageManagerWithoutPruning(mock.NewMemDbMock())
	require.Nil(t, err)
	tr, err := trie.NewTrie(storageManager, arguments.Marshalizer, &mock.HasherMock{}, 5)
	require.Nil(t, err)
	peerAdapter, err := state.NewPeerAccountsDB(tr, &mock.HasherMock{}, arguments.Marshalizer, factory.NewPeerAccountCreator(), core.Normal)
	require.Nil(t, err)

	rnd := rand.New(rand.NewSource(1))
	for i := 0; i < 50; i++ {
		blsKey := make([]byte, 96)
		_, _ = rnd.Read(blsKey)

		account, errLoad := peerAdapter.LoadAccount(blsKey)
		require.Nil(t, errLoad)
		peerAccount := account.(state.PeerAccountHandler)
		require.Nil(t, peerAccount.SetBLSPublicKey(blsKey))
		require.Nil(t, peerAdapter.SaveAccount(peerAccount))
	}
	rootHash, err := peerAdapter.Commit()
	require.Nil(t, err)

	arguments.PeerAdapter = peerAdapter
	arguments.ForkController = mock.NewForkControllerStub()
	validatorStatistics, err := peer.NewValidatorStatisticsProcessor(arguments)
	require.Nil(t, err)

	infos, err := validatorStatistics.GetValidatorInfoForRootHash(rootHash)
	require.Nil(t, err)
	require.Equal(t, 50, len(infos))

	byTrieLeafOrder := func(a, b *state.ValidatorInfo) int {
		return sharding.CompareTrieLeafOrder(a.PublicKey, b.PublicKey)
	}
	byBytes := func(a, b *state.ValidatorInfo) int {
		return bytes.Compare(a.PublicKey, b.PublicKey)
	}
	require.True(t, slices.IsSortedFunc(infos, byTrieLeafOrder))
	// the two orders differ for these keys, so the check above is not passing by accident
	require.False(t, slices.IsSortedFunc(infos, byBytes))
}
