package signatureEnvelope

import (
	"bytes"
	_ "embed"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core/kapp/accounts"
	"github.com/klever-io/klever-go/core/kapp/builtInFunctions"
	procTx "github.com/klever-io/klever-go/core/process/transaction"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/data/api"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/integrationTest"
	"github.com/klever-io/klever-go/integrationTest/processorNode"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/anypb"
)

// permissionUpdaterCode is built from testdata/permission-updater.wat, which says what it does
//
//go:embed testdata/permission-updater.wasm
var permissionUpdaterCode []byte

// contractGas is the gas each contract transaction pays for
const contractGas = 50_000_000

// contractTx builds a deploy or a call from the wallet; data is what the VM parses
func contractTx(
	t *testing.T,
	node *processorNode.ProcessorNode,
	wallet *processorNode.NodeAccount,
	contract *transaction.SmartContract,
	data ...string,
) (*transaction.Transaction, []byte) {
	t.Helper()
	parameter, err := anypb.New(contract)
	require.NoError(t, err)
	tx, _ := transferTx(t, node, wallet, wallet, 1)
	tx.RawData.Contract = []*transaction.TXContract{{Type: transaction.TXContract_SmartContractType, Parameter: parameter}}
	tx.RawData.Data = [][]byte{[]byte(strings.Join(data, "@"))}

	cost, err := node.EconomicsData.ComputeTransactionCost(tx, false)
	require.NoError(t, err)
	tx.RawData.BandwidthFee = cost.BandwidthFee + contractGas/int64(cost.GasMultiplier) // #nosec G115
	tx.RawData.KAppFee = cost.KAppFee
	return signWithWallet(t, node, wallet, tx)
}

// updaterCall calls the contract's update on the wallet, once for each list of permissions
func updaterCall(
	t *testing.T,
	node *processorNode.ProcessorNode,
	caller *processorNode.NodeAccount,
	contract []byte,
	wallet *processorNode.NodeAccount,
	updates ...*transaction.AccPermission,
) (*transaction.Transaction, []byte) {
	t.Helper()
	data := []string{"update", hex.EncodeToString(wallet.Address)}
	for _, permission := range updates {
		encoded, err := builtInFunctions.EncodeAccountPermissionData([]*transaction.AccPermission{permission})
		require.NoError(t, err)
		data = append(data, hex.EncodeToString(encoded))
	}
	return contractTx(t, node, caller, &transaction.SmartContract{Type: transaction.SmartContract_SCInvoke, Address: contract}, data...)
}

// receiptData finds the data of the transaction's first receipt of a type
func receiptData(tx *transaction.Transaction, receiptType procTx.ReceiptType) [][]byte {
	for _, receipt := range tx.Receipts {
		if bytes.Equal(receipt.Data[0], procTx.NewReceipt(receiptType, 0).Data[0]) {
			return receipt.Data
		}
	}
	return nil
}

// KLC-3261: a deployed contract updates the permissions of an account with ML-DSA-44 signers in
// transactions every node runs. It keeps or drops a stored key, and a refused update takes back
// everything the call changed before it.
func TestPQKeys_ADeployedContractKeepsOrDropsAStoredKey(t *testing.T) {
	nodes, wallets := setupNodes(t)
	wallet, caller := wallets[0], wallets[1]
	key, other := newMLDSAKey(t, 1), newMLDSAKey(t, 2)
	c := newChain()

	deploy, deployHash := contractTx(t, nodes[0], caller, &transaction.SmartContract{Type: transaction.SmartContract_SCDeploy},
		hex.EncodeToString(permissionUpdaterCode), hex.EncodeToString(common.WasmVirtualMachine), "0000")
	nodes = proposeOneBlock(t, nodes, c, deploy)
	contract := deployedAddress(t, nodes[0], deployHash)

	contractSigner := &transaction.AccKey{Address: contract, Weight: 2}
	register, _ := updatePermissionTx(t, nodes[0], wallet, ownerPermission(2, walletSigner(wallet), key.withProof(1), other.withProof(1), contractSigner))
	nodes = proposeOneBlock(t, nodes, c, register)

	walletView := signerView{wallet.Address, 1, keyid.Ed25519}
	keyView := signerView{key.id, 1, keyid.MLDSA44}
	otherView := signerView{other.id, 1, keyid.MLDSA44}
	contractView := signerView{contract, 2, keyid.Ed25519}
	requireState := func(ran, storedKey, storedOther []byte, owner ...signerView) {
		t.Helper()
		for _, n := range nodes {
			require.Equal(t, owner, ownerSigners(t, n, wallet))
			require.Equal(t, storedKey, storedPQKey(t, n, wallet.Address, key.id))
			require.Equal(t, storedOther, storedPQKey(t, n, wallet.Address, other.id))
			require.Equal(t, ran, contractValue(t, n, contract, "ran"))
		}
	}
	requireState(nil, key.public, other.public, walletView, keyView, otherView, contractView)

	keep := ownerPermission(2, &transaction.AccKey{Address: key.id, Weight: 1}, contractSigner)
	drop := ownerPermission(1, walletSigner(wallet), contractSigner)
	noOwner := &transaction.AccPermission{
		Type: transaction.AccPermission_User, Threshold: 1, Signers: []*transaction.AccKey{walletSigner(wallet)},
	}

	// no Owner: refused, and the contract's own write is taken back; so is an accepted update
	// that dropped the other key earlier in the call
	refused, refusedHash := updaterCall(t, nodes[0], caller, contract, wallet, noOwner)
	refusedLater, refusedLaterHash := updaterCall(t, nodes[0], caller, contract, wallet, keep, noOwner)
	nodes = proposeOneBlock(t, nodes, c, refused, refusedLater)
	for _, n := range nodes {
		for _, hash := range [][]byte{refusedHash, refusedLaterHash} {
			tx := committedTx(t, n, hash)
			require.Equal(t, transaction.Transaction_FAILED, tx.Result)
			require.Contains(t, string(bytes.Join(receiptData(tx, procTx.Error), []byte(" "))), accounts.ErrOwnerPermissionRequired.Error())
		}
	}
	requireState(nil, key.public, other.public, walletView, keyView, otherView, contractView)

	// listed by its id, the key stays an ML-DSA-44 signer; left out, the other is dropped
	kept, keptHash := updaterCall(t, nodes[0], caller, contract, wallet, keep)
	nodes = proposeOneBlock(t, nodes, c, kept)
	require.Equal(t, transaction.Transaction_SUCCESS, committedTx(t, nodes[0], keptHash).Result)
	requireState([]byte{1}, key.public, nil, keyView, contractView)

	// left out: the last key is dropped
	dropped, droppedHash := updaterCall(t, nodes[0], caller, contract, wallet, drop)
	nodes = proposeOneBlock(t, nodes, c, dropped)
	require.Equal(t, transaction.Transaction_SUCCESS, committedTx(t, nodes[0], droppedHash).Result)
	requireState([]byte{1}, nil, nil, walletView, contractView)

	// slot 6 starts epoch 1 and takes no transactions
	nodes = proposeOneBlock(t, nodes, c)

	// listed again after the drop: only an ed25519 signer, as a contract can't add a post-quantum key
	relist := ownerPermission(1, walletSigner(wallet), &transaction.AccKey{Address: key.id, Weight: 1}, contractSigner)
	relisted, relistedHash := updaterCall(t, nodes[0], caller, contract, wallet, relist)
	nodes = proposeOneBlock(t, nodes, c, relisted)
	require.Equal(t, transaction.Transaction_SUCCESS, committedTx(t, nodes[0], relistedHash).Result)
	requireState([]byte{1}, nil, nil, walletView, signerView{key.id, 1, keyid.Ed25519}, contractView)
}

func committedTx(t *testing.T, node *processorNode.ProcessorNode, hash []byte) *transaction.Transaction {
	t.Helper()
	tx, err := node.GetTransaction(hash, true)
	require.NoError(t, err)
	require.Equal(t, api.TRANSACTION_STATUS_ON_CHAIN, tx.Status, "the transaction is not in a block")
	return tx.Transaction
}

// deployedAddress reads the new contract's address from its deploy receipt
func deployedAddress(t *testing.T, node *processorNode.ProcessorNode, hash []byte) []byte {
	t.Helper()
	tx := committedTx(t, node, hash)
	require.Equal(t, transaction.Transaction_SUCCESS, tx.Result, "the deploy failed: %v", tx.Receipts)
	receipt := receiptData(tx, procTx.SCTrigger)
	require.Len(t, receipt, 4)
	return receipt[3]
}

// contractValue reads what the contract stored under a key
func contractValue(t *testing.T, node *processorNode.ProcessorNode, contract []byte, key string) []byte {
	t.Helper()
	value, err := integrationTest.GetUserAccount(node, contract).RetrieveValue([]byte(key))
	if err != nil {
		require.ErrorIs(t, err, common.ErrNilTrie)
	}
	return value
}
