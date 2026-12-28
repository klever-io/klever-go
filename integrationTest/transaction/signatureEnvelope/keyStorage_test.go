package signatureEnvelope

import (
	"bytes"
	_ "embed"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/integrationTest"
	"github.com/klever-io/klever-go/integrationTest/processorNode"
	"github.com/klever-io/klever-go/kapps"
	"github.com/stretchr/testify/require"
)

// storageWriterCode is built from testdata/storage-writer.wat, which says what it does
//
//go:embed testdata/storage-writer.wasm
var storageWriterCode []byte

// errWriteFailed is the data-trie error of failingAccount
var errWriteFailed = errors.New("data trie write failed")

// failingCacher hands out one account whose data trie takes a number of writes and then fails. The
// account behind it is the node's own cached one, so whatever an update did to it before the
// failure is there for the node to save.
type failingCacher struct {
	state.AccountsCacher
	address []byte
	writes  int
	wrote   int
	failed  int
}

func (c *failingCacher) GetExistingUser(address []byte) (state.UserAccountHandler, error) {
	account, err := c.AccountsCacher.GetExistingUser(address)
	if err != nil || !bytes.Equal(address, c.address) {
		return account, err
	}
	return &failingAccount{UserAccountHandler: account, cacher: c}, nil
}

type failingAccount struct {
	state.UserAccountHandler
	cacher *failingCacher
}

// SaveKeyValue counts a failure only when the update's three signers are already set, so the test also
// fails if an update starts to write its keys before its permissions
func (a *failingAccount) SaveKeyValue(key []byte, value []byte) error {
	if a.cacher.writes == 0 {
		if len(a.GetPermissions()) > 0 && len(a.GetPermissions()[0].Signers) == 3 {
			a.cacher.failed++
		}
		return errWriteFailed
	}
	a.cacher.writes--
	a.cacher.wrote++
	return a.UserAccountHandler.SaveKeyValue(key, value)
}

// KLC-3293: an update that fails while it writes its keys, after it set the new permissions and
// wrote the first key, leaves neither: the transaction fails on every node and the account is as it was.
// Two places undo it, the accounts cacher's reset in the transaction processor and the revert of the
// accounts in block processing. Either is enough here, so this test fails only when both are broken.
func TestPQKeys_AFailedKeyWriteLeavesNoPartialUpdate(t *testing.T) {
	nodes, wallets := setupNodes(t)
	l := &lifecycle{t: t, nodes: nodes, chain: newChain(), owner: wallets[0], payee: wallets[1]}
	first, second := newMLDSAKey(t, 1), newMLDSAKey(t, 2)
	update := ownerPermission(1, walletSigner(l.owner), first.withProof(1), second.withProof(1))
	requireOwner := func(signers int, firstKey, secondKey []byte) {
		t.Helper()
		for _, n := range l.nodes {
			require.Equal(t, l.settled, nonce(n, l.owner))
			permission, _, err := integrationTest.GetUserAccount(n, l.owner.Address).GetPermission(0)
			require.NoError(t, err)
			require.Len(t, permission.Signers, signers)
			require.Equal(t, firstKey, storedPQKey(t, n, l.owner.Address, first.id))
			require.Equal(t, secondKey, storedPQKey(t, n, l.owner.Address, second.id))
		}
	}

	cachers := make(map[*processorNode.ProcessorNode]*failingCacher, len(l.nodes))
	for _, n := range l.nodes {
		cachers[n] = &failingCacher{AccountsCacher: n.AccountsCacher, address: l.owner.Address, writes: 1}
		require.NoError(t, n.KappController.GetAccountsKApp().SetAccountsCacher(cachers[n]))
	}
	failing, _ := updatePermissionTx(t, l.nodes[0], l.owner, update)
	hash := hashOf(t, l.nodes[0], failing)
	l.runBlock(failing)
	l.settled++
	for _, n := range l.nodes {
		require.Equal(t, 1, cachers[n].wrote, "the first key was written")
		require.Equal(t, 1, cachers[n].failed, "the second was not, with the new permissions set")
		tx := committedTx(t, n, hash)
		require.Equal(t, transaction.Transaction_FAILED, tx.Result)
		require.Equal(t, transaction.Transaction_SaveAccountError, tx.ResultCode)
		require.NoError(t, n.KappController.GetAccountsKApp().SetAccountsCacher(n.AccountsCacher))
	}
	requireOwner(1, nil, nil)

	// a later transaction of the account, which saves it again, brings nothing back
	transfer, _ := l.transfer()
	l.runBlock(transfer)
	l.settled++
	requireOwner(1, nil, nil)

	retried, _ := updatePermissionTx(t, l.nodes[0], l.owner, update)
	l.runBlock(retried)
	l.settled++
	requireOwner(3, first.public, second.public)
}

// KLC-3293: a contract can't write where accounts store their permission keys, KLV-PQKEY/, not even
// in its own storage. Under any other key the same call works.
func TestPQKeys_AContractCannotWriteAPermissionKey(t *testing.T) {
	nodes, wallets := setupNodes(t)
	l := &lifecycle{t: t, nodes: nodes, chain: newChain(), owner: wallets[0], payee: wallets[1]}
	key := newMLDSAKey(t, 1)

	deploy, deployHash := contractTx(t, l.nodes[0], l.owner, &transaction.SmartContract{Type: transaction.SmartContract_SCDeploy},
		hex.EncodeToString(storageWriterCode), hex.EncodeToString(common.WasmVirtualMachine), "0000")
	l.runBlock(deploy)
	contract := deployedAddress(t, l.nodes[0], deployHash)
	write := func(storageKey []byte) (*transaction.Transaction, []byte) {
		return contractTx(t, l.nodes[0], l.owner, &transaction.SmartContract{Type: transaction.SmartContract_SCInvoke, Address: contract},
			"write", hex.EncodeToString(storageKey), hex.EncodeToString(key.public))
	}

	permissionKey := kapps.PermissionKeyStorageKey(key.id)
	require.True(t, bytes.HasPrefix(permissionKey, []byte("KLV-PQKEY/")))
	plainKey := append([]byte("X"), permissionKey...)
	refused, refusedHash := write(permissionKey)
	prefixOnly, prefixOnlyHash := write([]byte(kapps.PermissionKeyPrefix))
	accepted, acceptedHash := write(plainKey)
	l.runBlock(refused, prefixOnly, accepted)
	for _, n := range l.nodes {
		for _, hash := range [][]byte{refusedHash, prefixOnlyHash} {
			tx := committedTx(t, n, hash)
			require.Equal(t, transaction.Transaction_FAILED, tx.Result)
			require.Equal(t, transaction.Transaction_VMExecutionFailed, tx.ResultCode)
		}
		require.Equal(t, transaction.Transaction_SUCCESS, committedTx(t, n, acceptedHash).Result)
		require.Empty(t, contractValue(t, n, contract, string(permissionKey)))
		require.Empty(t, contractValue(t, n, contract, kapps.PermissionKeyPrefix))
		require.Equal(t, key.public, contractValue(t, n, contract, string(plainKey)))
	}
}
