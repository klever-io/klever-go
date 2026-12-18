package state_test

import (
	"encoding/hex"
	"testing"

	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/crypto/hashing/blake2b"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/state/factory"
	"github.com/klever-io/klever-go/data/trie"
	"github.com/klever-io/klever-go/tools/marshal"
	"github.com/stretchr/testify/require"
)

// The golden values below were captured from the code before KLC-3128 added Key.algorithm
// (3) and Key.publicKey (4). Both fields are zero for every signer that exists today, and
// proto3 leaves zero fields out, so an account with permissions must keep serializing to
// the same bytes and the accounts trie must keep the same root. If one of these values
// changes, the change moves the state root of every account with permissions: a consensus
// break, not a test to update.
const (
	pqCompatGoldenAccountHex = "0a20d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a28e807380542331a054f776e657220012a0201ff32240a20d75a" +
		"980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a10014269080110011a086d756c746973696720022a03ff0f0132240a20d7" +
		"5a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a100132240a203d4017c3e843895a92b70aa74d1b7ebc9c982ccf2ec496" +
		"8cc0cd55f12af4660c100132060a0400000000"
	pqCompatGoldenRootHex = "61c3ee5ff96e1c19738e05c364bc6362079441b6c8af666d5ba318d830c2c89f"
)

const (
	pqCompatOwnerHex  = "d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a"
	pqCompatSignerHex = "3d4017c3e843895a92b70aa74d1b7ebc9c982ccf2ec4968cc0cd55f12af4660c"
)

func pqCompatAccount(t *testing.T, addressHex string) *state.UserAccountData {
	t.Helper()

	owner, err := hex.DecodeString(pqCompatOwnerHex)
	require.NoError(t, err)
	signer, err := hex.DecodeString(pqCompatSignerHex)
	require.NoError(t, err)
	address, err := hex.DecodeString(addressHex)
	require.NoError(t, err)

	return &state.UserAccountData{
		Address: address,
		Balance: 1000,
		Nonce:   5,
		Permissions: []*state.Permission{
			{
				Type:           state.Permission_Owner,
				PermissionName: "Owner",
				Threshold:      1,
				Operations:     []byte{0x01, 0xff},
				Signers:        []*state.Key{{Address: owner, Weight: 1}},
			},
			{
				ID:             1,
				Type:           state.Permission_User,
				PermissionName: "multisig",
				Threshold:      2,
				Operations:     []byte{0xff, 0x0f, 0x01},
				Signers: []*state.Key{
					{Address: owner, Weight: 1},
					{Address: signer, Weight: 1},
					{Address: []byte{0, 0, 0, 0}},
				},
			},
		},
	}
}

func TestUserAccountData_PQFieldsKeepExistingBytes(t *testing.T) {
	t.Parallel()

	m := &marshal.ProtoMarshalizer{}
	data, err := m.Marshal(pqCompatAccount(t, pqCompatOwnerHex))
	require.NoError(t, err)
	require.Equal(t, pqCompatGoldenAccountHex, hex.EncodeToString(data))

	decoded := &state.UserAccountData{}
	require.NoError(t, m.Unmarshal(decoded, data))
	for _, perm := range decoded.GetPermissions() {
		for _, key := range perm.GetSigners() {
			require.Zero(t, key.GetAlgorithm(), "an existing signer decodes as ed25519")
			require.Empty(t, key.GetPublicKey(), "an existing signer has no stored public key")
		}
	}

	again, err := m.Marshal(decoded)
	require.NoError(t, err)
	require.Equal(t, data, again, "decode and re-encode must not change existing state")
}

func TestUserAccountData_PQFieldsKeepStateRoot(t *testing.T) {
	t.Parallel()

	m := &marshal.ProtoMarshalizer{}
	hasher := &blake2b.Blake2b{}
	storage, err := trie.NewTrieStorageManagerWithoutPruning(mock.NewMemDbMock())
	require.NoError(t, err)
	tr, err := trie.NewTrie(storage, m, hasher, 5)
	require.NoError(t, err)
	adb, err := state.NewAccountsDB(tr, hasher, m, factory.NewAccountCreator(), core.Normal)
	require.NoError(t, err)

	for _, addressHex := range []string{pqCompatOwnerHex, pqCompatSignerHex} {
		golden := pqCompatAccount(t, addressHex)
		acc, err := adb.LoadAccount(golden.Address)
		require.NoError(t, err)
		user, ok := acc.(state.UserAccountHandler)
		require.True(t, ok)
		require.NoError(t, user.AddToBalance(golden.Balance, nil, false))
		user.IncreaseNonce(golden.Nonce)
		user.SetPermissions(golden.Permissions)
		require.NoError(t, adb.SaveAccount(user))
	}

	root, err := adb.Commit()
	require.NoError(t, err)
	require.Equal(t, pqCompatGoldenRootHex, hex.EncodeToString(root))
}
