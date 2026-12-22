package signatureEnvelope

import (
	"bytes"
	"testing"

	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/kapp"
	"github.com/klever-io/klever-go/core/kapp/accounts"
	"github.com/klever-io/klever-go/core/kapp/builtInFunctions"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/integrationTest"
	"github.com/klever-io/klever-go/integrationTest/processorNode"
	"github.com/klever-io/klever-go/vmcommon"
	"github.com/stretchr/testify/require"
)

// contractUpdatesPermissions calls kleverUpdateAccountPermission on the wallet through the node's
// blockchain hook, as a contract's call reaches it, against the state the chain left, and saves
// what it changed
func contractUpdatesPermissions(
	t *testing.T,
	node *processorNode.ProcessorNode,
	contract []byte,
	wallet *processorNode.NodeAccount,
	permissions ...*transaction.AccPermission,
) error {
	t.Helper()
	encoded, err := builtInFunctions.EncodeAccountPermissionData(permissions)
	require.NoError(t, err)

	node.KappController.SetCurrentKAppContext(kapp.NewKappContext(kapp.ArgsNewKAppContext{
		OriginalSender: wallet.Address, Block: &block.Block{},
	}))
	_, err = node.BlockChainHook.ProcessBuiltInFunction(&vmcommon.ContractCallInput{
		VMInput: vmcommon.VMInput{
			CallerAddr:  contract,
			Arguments:   [][]byte{wallet.Address, encoded},
			GasProvided: 1_000_000_000,
		},
		RecipientAddr: contract,
		Function:      core.BuiltInFunctionUpdateAccountPermission,
	})
	require.NoError(t, node.AccountsCacher.SaveAll())
	return err
}

// KLC-3239: a contract allowed to update an account names signers by address only. It keeps a
// stored ML-DSA-44 key by listing its id, drops it by leaving it out, can't add it
// back, and can't leave out the Owner.
func TestPQKeys_AContractKeepsOrDropsAStoredKey(t *testing.T) {
	nodes, wallets := setupNodes(t)
	key := newMLDSAKey(t, 1)
	node, wallet := nodes[0], wallets[0]
	contract := append(make([]byte, core.NumInitCharactersForScAddress), bytes.Repeat([]byte{7}, 32-core.NumInitCharactersForScAddress)...)
	contractSigner := &transaction.AccKey{Address: contract, Weight: 2}
	byAddress := func(address []byte) *transaction.AccKey { return &transaction.AccKey{Address: address, Weight: 1} }

	register, _ := updatePermissionTx(t, node, wallet,
		ownerPermission(2, walletSigner(wallet), key.withProof(1), contractSigner))
	nodes = proposeOneBlock(t, nodes, newChain(), register)
	node = nodes[0]
	require.Equal(t, key.public, storedPQKey(t, node, wallet.Address, key.id))

	owner := func() []signerView { return ownerSigners(t, node, wallet) }
	walletView := signerView{wallet.Address, 1, keyid.Ed25519}
	keyView := signerView{key.id, 1, keyid.MLDSA44}
	contractView := signerView{contract, 2, keyid.Ed25519}
	registered := []signerView{walletView, keyView, contractView}
	require.Equal(t, registered, owner())

	// no Owner: refused, nothing changes
	err := contractUpdatesPermissions(t, node, contract, wallet, &transaction.AccPermission{
		Type: transaction.AccPermission_User, Threshold: 1, Signers: []*transaction.AccKey{byAddress(key.id)},
	})
	require.ErrorIs(t, err, accounts.ErrOwnerPermissionRequired)
	require.Equal(t, registered, owner())
	require.Equal(t, key.public, storedPQKey(t, node, wallet.Address, key.id))

	// listed by its id: the key stays an ML-DSA-44 signer
	err = contractUpdatesPermissions(t, node, contract, wallet, ownerPermission(2, byAddress(key.id), contractSigner))
	require.NoError(t, err)
	require.Equal(t, []signerView{keyView, contractView}, owner())
	require.Equal(t, key.public, storedPQKey(t, node, wallet.Address, key.id))

	// left out: the key is dropped
	err = contractUpdatesPermissions(t, node, contract, wallet, ownerPermission(1, walletSigner(wallet), contractSigner))
	require.NoError(t, err)
	require.Equal(t, []signerView{walletView, contractView}, owner())
	require.Empty(t, storedPQKey(t, node, wallet.Address, key.id))

	// listed again after the drop: only an ed25519 signer, as a contract can't add a post-quantum key
	err = contractUpdatesPermissions(t, node, contract, wallet, ownerPermission(1, walletSigner(wallet), byAddress(key.id), contractSigner))
	require.NoError(t, err)
	require.Equal(t, []signerView{walletView, {key.id, 1, keyid.Ed25519}, contractView}, owner())
	require.Empty(t, storedPQKey(t, node, wallet.Address, key.id))
}

type signerView struct {
	address   []byte
	weight    int64
	algorithm keyid.Algorithm
}

// ownerSigners reads the signers of the wallet's Owner permission
func ownerSigners(t *testing.T, node *processorNode.ProcessorNode, wallet *processorNode.NodeAccount) []signerView {
	t.Helper()
	permission, _, err := integrationTest.GetUserAccount(node, wallet.Address).GetPermission(0)
	require.NoError(t, err)
	require.Equal(t, "Owner", permission.Type.String())
	var signers []signerView
	for _, s := range permission.Signers {
		signers = append(signers, signerView{s.Address, s.Weight, keyid.Algorithm(s.Algorithm)})
	}
	return signers
}
