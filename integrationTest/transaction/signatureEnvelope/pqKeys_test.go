package signatureEnvelope

import (
	"bytes"
	"crypto/mldsa"
	"encoding/hex"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/core/process/kda/kdautils"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/crypto/signing/mldsa44"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/integrationTest"
	"github.com/klever-io/klever-go/integrationTest/processorNode"
	commonTxTest "github.com/klever-io/klever-go/integrationTest/transaction"
	"github.com/klever-io/klever-go/kapps"
	"github.com/klever-io/klever-go/network/api/models"
	"github.com/klever-io/klever-go/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

// mldsaKey is an ML-DSA-44 key made from a seed, with its key id and proof of possession
type mldsaKey struct {
	private *mldsa.PrivateKey
	public  []byte
	id      []byte
	proof   []byte
}

func newMLDSAKey(t *testing.T, seedByte byte) mldsaKey {
	t.Helper()
	private, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), bytes.Repeat([]byte{seedByte}, 32))
	require.NoError(t, err)
	public := private.PublicKey().Bytes()
	id, err := keyid.KeyID(keyid.MLDSA44, public)
	require.NoError(t, err)
	message, err := keyid.PossessionMessage(id)
	require.NoError(t, err)
	proof, err := private.SignDeterministic(message, &mldsa.Options{Context: mldsa44.ProofContext})
	require.NoError(t, err)
	return mldsaKey{private: private, public: public, id: id, proof: proof}
}

// sign signs a transaction hash as an envelope entry
func (k mldsaKey) sign(t *testing.T, txHash []byte) *transaction.TxSignature {
	t.Helper()
	signature, err := k.private.Sign(nil, txHash, &mldsa.Options{Context: mldsa44.Context})
	require.NoError(t, err)
	return &transaction.TxSignature{Algorithm: transaction.SignatureAlgorithm_SigMLDSA44, KeyId: k.id, Signature: signature}
}

func (k mldsaKey) withProof(weight int64) *transaction.AccKey {
	return &transaction.AccKey{
		Address: k.id, Weight: weight, Algorithm: transaction.SignatureAlgorithm_SigMLDSA44,
		PublicKey: k.public, Proof: k.proof,
	}
}

// updatePermissionTx builds a permission update from the wallet, signed by it through field 2
func updatePermissionTx(
	t *testing.T,
	node *processorNode.ProcessorNode,
	wallet *processorNode.NodeAccount,
	permissions ...*transaction.AccPermission,
) (*transaction.Transaction, []byte) {
	t.Helper()
	request := make([]models.PermissionTXRequest, 0, len(permissions))
	for _, p := range permissions {
		signers := make([]models.SignerTXRequest, 0, len(p.Signers))
		for _, s := range p.Signers {
			signers = append(signers, signerRequest(s))
		}
		request = append(request, models.PermissionTXRequest{
			Type: int32(p.Type), PermissionName: p.PermissionName, Threshold: p.Threshold,
			Operations: hex.EncodeToString(p.Operations), Signers: signers,
		})
	}
	tx, txHash, err := commonTxTest.CreateTransactionOnly(node, wallet, transaction.TXContract_UpdateAccountPermissionContractType,
		map[string]any{"permissions": request})
	require.NoError(t, err)
	return tx, txHash
}

func signerRequest(s *transaction.AccKey) models.SignerTXRequest {
	if s.Algorithm == transaction.SignatureAlgorithm_SigEd25519 {
		return models.SignerTXRequest{Address: processorNode.TestAddressPubkeyConverter.Encode(s.Address), Weight: s.Weight}
	}
	return models.SignerTXRequest{
		Weight: s.Weight, Algorithm: int32(s.Algorithm), KeyID: hex.EncodeToString(s.Address),
		PublicKey: hex.EncodeToString(s.PublicKey), Proof: hex.EncodeToString(s.Proof),
	}
}

func permissionParameter(t *testing.T, permissions ...*transaction.AccPermission) *anypb.Any {
	t.Helper()
	parameter := new(anypb.Any)
	err := anypb.MarshalFrom(parameter, &transaction.UpdateAccountPermissionContract{Permissions: permissions},
		proto.MarshalOptions{Deterministic: true})
	require.NoError(t, err)
	return parameter
}

// repriceAndSign computes a transaction's cost and its field-2 signature again after its
// contracts changed
func repriceAndSign(
	t *testing.T,
	node *processorNode.ProcessorNode,
	wallet *processorNode.NodeAccount,
	tx *transaction.Transaction,
) (*transaction.Transaction, []byte) {
	t.Helper()
	cost, err := node.EconomicsData.ComputeTransactionCost(tx, true)
	require.NoError(t, err)
	signatureFee, err := node.SignatureFee(tx)
	require.NoError(t, err)
	tx.RawData.BandwidthFee = cost.BandwidthFee + signatureFee
	tx.RawData.KAppFee = cost.KAppFee

	return signWithWallet(t, node, wallet, tx)
}

// signWithWallet signs a transaction again after its RawData changed, through field 2
func signWithWallet(
	t *testing.T,
	node *processorNode.ProcessorNode,
	wallet *processorNode.NodeAccount,
	tx *transaction.Transaction,
) (*transaction.Transaction, []byte) {
	t.Helper()
	txHash, err := tools.CalculateHash(node.InternalMarshalizer, node.TxSignHasher, tx.GetRaw())
	require.NoError(t, err)
	signature, err := wallet.TxSingleSigner.Sign(wallet.SkTxSign, txHash)
	require.NoError(t, err)
	tx.Signature = [][]byte{signature}
	return tx, txHash
}

func ownerPermission(threshold int64, signers ...*transaction.AccKey) *transaction.AccPermission {
	return &transaction.AccPermission{Type: transaction.AccPermission_Owner, Threshold: threshold, Signers: signers}
}

func walletSigner(wallet *processorNode.NodeAccount) *transaction.AccKey {
	return &transaction.AccKey{Address: wallet.Address, Weight: 1}
}

// proposeOneBlock sends the transactions to the first node and makes every node commit one block
// chain is the slot and nonce of the next block
type chain struct{ slot, nonce uint64 }

func newChain() *chain { return &chain{slot: 1, nonce: 1} }

func proposeOneBlock(t *testing.T, nodes []*processorNode.ProcessorNode, c *chain, txs ...*transaction.Transaction) []*processorNode.ProcessorNode {
	t.Helper()
	for _, tx := range txs {
		_, err := nodes[0].SendTransaction(tx)
		require.NoError(t, err)
	}
	time.Sleep(1000 * time.Millisecond)

	var err error
	c.slot, c.nonce, nodes, err = integrationTest.ProposeAndSyncOneBlock(t, nodes, 0, c.slot, c.nonce)
	require.NoError(t, err)
	return nodes
}

func storedPQKey(t *testing.T, node *processorNode.ProcessorNode, address, id []byte) []byte {
	t.Helper()
	account := integrationTest.GetUserAccount(node, address)
	require.NotNil(t, account)
	value, err := account.RetrieveValue(kapps.PermissionKeyStorageKey(id))
	if errors.Is(err, common.ErrNilTrie) {
		return nil // the account never stored anything
	}
	require.NoError(t, err)
	return value
}

func setupNodes(t *testing.T) ([]*processorNode.ProcessorNode, []*processorNode.NodeAccount) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping test in short mode.")
	}
	nodes, wallets, err := commonTxTest.CreateStandardSetupForTxTests(2)
	require.NoError(t, err)
	time.Sleep(300 * time.Millisecond)
	closeAtEnd(t, nodes)
	require.True(t, nodes[0].ForkController.PQSignaturesV1(), "the integration config must enable PQSignaturesV1")
	return nodes, wallets
}

func closeAtEnd(t *testing.T, nodes []*processorNode.ProcessorNode) {
	t.Helper()
	t.Cleanup(func() {
		for _, n := range nodes {
			n.Messenger.Close()
			assert.NoError(t, n.VMContainer.Close())
		}
	})
}

// KLC-2925: a registered ML-DSA-44 key reaches the account's data trie on every node, and an
// update that no longer lists it removes it
func TestPQKeys_RegistrationWritesAndDropRemovesTheKey(t *testing.T) {
	nodes, wallets := setupNodes(t)
	key := newMLDSAKey(t, 1)
	c := newChain()

	register, _ := updatePermissionTx(t, nodes[0], wallets[0], ownerPermission(1, walletSigner(wallets[0]), key.withProof(1)))
	nodes = proposeOneBlock(t, nodes, c, register)
	for _, n := range nodes {
		require.Equal(t, key.public, storedPQKey(t, n, wallets[0].Address, key.id))
		permission, _, err := integrationTest.GetUserAccount(n, wallets[0].Address).GetPermission(0)
		require.NoError(t, err)
		require.Len(t, permission.Signers, 2)
		require.Equal(t, uint32(keyid.MLDSA44), permission.Signers[1].Algorithm)
		require.Empty(t, permission.Signers[1].PublicKey)
	}

	drop, _ := updatePermissionTx(t, nodes[0], wallets[0], ownerPermission(1, walletSigner(wallets[0])))
	nodes = proposeOneBlock(t, nodes, c, drop)
	for _, n := range nodes {
		require.Empty(t, storedPQKey(t, n, wallets[0].Address, key.id))
	}
}

// transferTx builds a transfer from the wallet and returns it with the hash its signers sign
func transferTx(t *testing.T, node *processorNode.ProcessorNode, from, to *processorNode.NodeAccount, amount int64) (*transaction.Transaction, []byte) {
	t.Helper()
	tx, txHash, err := commonTxTest.CreateTransactionOnly(node, from, transaction.TXContract_TransferContractType,
		map[string]any{"receiver": processorNode.TestAddressPubkeyConverter.Encode(to.Address), "amount": amount, "asset": "KLV"})
	require.NoError(t, err)
	return tx, txHash
}

func balance(node *processorNode.ProcessorNode, wallet *processorNode.NodeAccount) int64 {
	return integrationTest.GetUserAccount(node, wallet.Address).GetBalance(kdautils.KLVIdentifier, true)
}

func nonce(node *processorNode.ProcessorNode, wallet *processorNode.NodeAccount) uint64 {
	return integrationTest.GetUserAccount(node, wallet.Address).GetNonce()
}

// KLC-2925: once registered, an ML-DSA-44 key signs through the envelope, alone or next to the
// account's ed25519 key, on every node
func TestPQKeys_ARegisteredKeySignsThroughTheEnvelope(t *testing.T) {
	nodes, wallets := setupNodes(t)
	key := newMLDSAKey(t, 1)
	c := newChain()

	// the ML-DSA key alone meets the threshold
	register, _ := updatePermissionTx(t, nodes[0], wallets[0], ownerPermission(1, walletSigner(wallets[0]), key.withProof(1)))
	nodes = proposeOneBlock(t, nodes, c, register)

	before := balance(nodes[0], wallets[1])
	tx, txHash := transferTx(t, nodes[0], wallets[0], wallets[1], 1000)
	tx.Signature = nil
	tx.Signatures = []*transaction.TxSignature{key.sign(t, txHash)}
	nodes = proposeOneBlock(t, nodes, c, tx)
	for _, n := range nodes {
		require.Equal(t, uint64(2), nonce(n, wallets[0]))
		require.Equal(t, before+1000, balance(n, wallets[1]))
	}

	// the ML-DSA key alone authorizes the move to a hybrid owner, naming itself by id only
	tx, _ = updatePermissionTx(t, nodes[0], wallets[0], ownerPermission(2, walletSigner(wallets[0]),
		&transaction.AccKey{Address: key.id, Weight: 1, Algorithm: transaction.SignatureAlgorithm_SigMLDSA44}))
	tx.Signature = nil
	tx.Signatures = []*transaction.TxSignature{key.sign(t, hashOf(t, nodes[0], tx))}
	nodes = proposeOneBlock(t, nodes, c, tx)
	for _, n := range nodes {
		permission, _, err := integrationTest.GetUserAccount(n, wallets[0].Address).GetPermission(0)
		require.NoError(t, err)
		require.Equal(t, int64(2), permission.Threshold)
	}

	tx, txHash = transferTx(t, nodes[0], wallets[0], wallets[1], 1000)
	tx.Signature = nil
	tx.Signatures = []*transaction.TxSignature{key.sign(t, txHash), walletEntry(t, nodes[0], wallets[0], tx)}
	nodes = proposeOneBlock(t, nodes, c, tx)
	for _, n := range nodes {
		require.Equal(t, uint64(4), nonce(n, wallets[0]))
		require.Equal(t, before+2000, balance(n, wallets[1]))
	}

	// the ed25519 key alone is refused at admission
	tx, _ = transferTx(t, nodes[0], wallets[0], wallets[1], 1000)
	_, err := nodes[0].SendTransaction(tx)
	require.ErrorIs(t, err, common.ErrSignatureThreshold)
}

// KLC-2925: block processing checks each transaction against the state the transactions before
// it left. Admission accepted the transfer while the key was registered; in the block, the drop
// runs first, the permission no longer lists the key, and the transfer is left out.
func TestPQKeys_AKeyDroppedEarlierInTheBlockNoLongerSigns(t *testing.T) {
	nodes, wallets := setupNodes(t)
	key := newMLDSAKey(t, 1)
	c := newChain()

	register, _ := updatePermissionTx(t, nodes[0], wallets[0], ownerPermission(1, walletSigner(wallets[0]), key.withProof(1)))
	nodes = proposeOneBlock(t, nodes, c, register)

	drop, _ := updatePermissionTx(t, nodes[0], wallets[0], ownerPermission(1, walletSigner(wallets[0])))
	before := balance(nodes[0], wallets[1])
	tx, txHash := transferTx(t, nodes[0], wallets[0], wallets[1], 1000)
	tx.Signature = nil
	tx.Signatures = []*transaction.TxSignature{key.sign(t, txHash)}
	nodes = proposeOneBlock(t, nodes, c, drop, tx)

	for _, n := range nodes {
		require.Empty(t, storedPQKey(t, n, wallets[0].Address, key.id))
		require.Equal(t, before, balance(n, wallets[1]), "the transfer signed by the dropped key moved nothing")
		require.Equal(t, uint64(2), nonce(n, wallets[0]), "block processing left the transfer out: register and drop only")
	}
}

// KLC-2925: an update that lists no Owner would reset it to the account's own ed25519 key and drop
// every post-quantum key, so on an account that stores one it fails and changes nothing
func TestPQKeys_AnUpdateWithoutAnOwnerKeepsTheKey(t *testing.T) {
	nodes, wallets := setupNodes(t)
	key := newMLDSAKey(t, 1)
	c := newChain()

	register, _ := updatePermissionTx(t, nodes[0], wallets[0], ownerPermission(1, walletSigner(wallets[0]), key.withProof(1)))
	nodes = proposeOneBlock(t, nodes, c, register)

	userOnly, _ := updatePermissionTx(t, nodes[0], wallets[0],
		&transaction.AccPermission{Type: transaction.AccPermission_User, Threshold: 1, Signers: []*transaction.AccKey{walletSigner(wallets[0])}})
	nodes = proposeOneBlock(t, nodes, c, userOnly)

	for _, n := range nodes {
		require.Equal(t, uint64(2), nonce(n, wallets[0]), "the failed update is in the block")
		require.NotEmpty(t, storedPQKey(t, n, wallets[0].Address, key.id))
		permission, _, err := integrationTest.GetUserAccount(n, wallets[0].Address).GetPermission(0)
		require.NoError(t, err)
		require.Equal(t, "Owner", permission.Type.String())
		require.Len(t, permission.Signers, 2, "the hybrid owner, unchanged")
	}
}

// hashOf is the hash a transaction's signers sign
func hashOf(t *testing.T, node *processorNode.ProcessorNode, tx *transaction.Transaction) []byte {
	t.Helper()
	txHash, err := tools.CalculateHash(node.InternalMarshalizer, node.TxSignHasher, tx.GetRaw())
	require.NoError(t, err)
	return txHash
}

// walletEntry signs a transaction with the wallet's ed25519 key as an envelope entry
func walletEntry(t *testing.T, node *processorNode.ProcessorNode, wallet *processorNode.NodeAccount, tx *transaction.Transaction) *transaction.TxSignature {
	t.Helper()
	signature, err := wallet.TxSingleSigner.Sign(wallet.SkTxSign, hashOf(t, node, tx))
	require.NoError(t, err)
	return &transaction.TxSignature{Algorithm: transaction.SignatureAlgorithm_SigEd25519, KeyId: wallet.Address, Signature: signature}
}

// KLC-2925: a registration in a transaction that fails later is reverted with it, data trie included
func TestPQKeys_AFailedTransactionLeavesNoKey(t *testing.T) {
	nodes, wallets := setupNodes(t)
	key := newMLDSAKey(t, 1)
	c := newChain()

	tx, _ := updatePermissionTx(t, nodes[0], wallets[0], ownerPermission(1, walletSigner(wallets[0]), key.withProof(1)))
	// a second contract that fails when it runs: a permission with no signers
	tx.RawData.Contract = append(tx.RawData.Contract, &transaction.TXContract{
		Type:      transaction.TXContract_UpdateAccountPermissionContractType,
		Parameter: permissionParameter(t, ownerPermission(1)),
	})
	tx, _ = repriceAndSign(t, nodes[0], wallets[0], tx)
	nodes = proposeOneBlock(t, nodes, c, tx)

	for _, n := range nodes {
		require.Equal(t, uint64(1), nonce(n, wallets[0]), "the failed transaction is in the block")
		require.Empty(t, storedPQKey(t, n, wallets[0].Address, key.id))
		permission, _, err := integrationTest.GetUserAccount(n, wallets[0].Address).GetPermission(0)
		require.NoError(t, err)
		require.Len(t, permission.Signers, 1, "the default owner, as before")
	}
}

// KLC-2925: block processing reads the key a transaction earlier in the same block wrote, on
// every node. Admission checks against committed state and would refuse the second transaction,
// for an ed25519 signer added the same way too, so the network never builds such a block; the
// transaction goes straight into both pools to test block processing alone.
func TestPQKeys_AKeyRegisteredEarlierInTheBlockSigns(t *testing.T) {
	nodes, wallets := setupNodes(t)
	key := newMLDSAKey(t, 1)
	c := newChain()

	register, _ := updatePermissionTx(t, nodes[0], wallets[0], ownerPermission(1, walletSigner(wallets[0]), key.withProof(1)))
	before := balance(nodes[0], wallets[1])
	// priced before the key exists, so the transfer adds the fee for the ML-DSA signature it
	// will owe once the registration ran (KLC-2924)
	tx, _ := transferTx(t, nodes[0], wallets[0], wallets[1], 1000)
	tx.RawData.BandwidthFee += defaultFeePerPQSignature
	tx.Signature = nil
	tx.Signatures = []*transaction.TxSignature{key.sign(t, hashOf(t, nodes[0], tx))}
	addToEveryPool(t, nodes, tx)

	nodes = proposeOneBlock(t, nodes, c, register)
	for _, n := range nodes {
		require.Equal(t, uint64(2), nonce(n, wallets[0]), "both transactions are in the block")
		require.Equal(t, before+1000, balance(n, wallets[1]))
	}
}

// defaultFeePerPQSignature is FeePerPQSignature as PQSignaturesV1 sets it: 1 KLV
const defaultFeePerPQSignature = 1_000_000

// addToEveryPool puts a transaction straight into every node's pool, past admission
func addToEveryPool(t *testing.T, nodes []*processorNode.ProcessorNode, tx *transaction.Transaction) {
	t.Helper()
	key := poolKey(t, nodes[0], tx)
	for _, n := range nodes {
		n.DataPool.Transactions().AddData(key, tx, 100, "0")
	}
}

// poolKey is the key a transaction has in a node's pool
func poolKey(t *testing.T, node *processorNode.ProcessorNode, tx *transaction.Transaction) []byte {
	t.Helper()
	key, err := tools.CalculateHash(node.InternalMarshalizer, node.Hasher, tx.GetRaw())
	require.NoError(t, err)
	return key
}

// KLC-2924: the fee for post-quantum signatures comes from the permission in state when the
// transaction runs. Block processing checks it before charging any fee, so a transfer priced
// before its signer was registered is left out of the block on every node, and admission refuses
// such a transfer once the registration is committed.
func TestPQKeys_ATransferThatDoesNotPayForItsPQSignatureIsRefused(t *testing.T) {
	nodes, wallets := setupNodes(t)
	key := newMLDSAKey(t, 1)
	c := newChain()

	register, _ := updatePermissionTx(t, nodes[0], wallets[0], ownerPermission(1, walletSigner(wallets[0]), key.withProof(1)))
	before := balance(nodes[0], wallets[1])
	tx, txHash := transferTx(t, nodes[0], wallets[0], wallets[1], 1000)
	tx.Signature = nil
	tx.Signatures = []*transaction.TxSignature{key.sign(t, txHash)}
	addToEveryPool(t, nodes, tx)

	nodes = proposeOneBlock(t, nodes, c, register)
	for _, n := range nodes {
		require.Equal(t, uint64(1), nonce(n, wallets[0]), "the underpaid transfer is left out: the registration only")
		require.Equal(t, before, balance(n, wallets[1]))
	}

	_, err := nodes[0].SendTransaction(tx)
	require.ErrorIs(t, err, process.ErrInvalidTransactionFees)

	tx.RawData.BandwidthFee += defaultFeePerPQSignature
	tx.Signatures = []*transaction.TxSignature{key.sign(t, hashOf(t, nodes[0], tx))}
	_, err = nodes[0].SendTransaction(tx)
	require.NoError(t, err, "the same transfer paying for its signature is admitted")
}

// KLC-2924: the node prices a transaction under a permission with post-quantum signers with the
// fee its signatures will owe, and an account with ed25519 signers only pays what it paid before
func TestPQKeys_TheNodePricesThePQSignatures(t *testing.T) {
	nodes, wallets := setupNodes(t)
	key := newMLDSAKey(t, 1)
	other := newMLDSAKey(t, 2)
	c := newChain()

	legacy, _ := transferTx(t, nodes[0], wallets[0], wallets[1], 1000)
	cost, err := nodes[0].EconomicsData.ComputeTransactionCost(legacy, false)
	require.NoError(t, err)
	require.Equal(t, cost.BandwidthFee, legacy.GetBandwidthFee(), "no post-quantum signer, no extra fee")
	wallets[0].Nonce--

	// hybrid: ed25519 + ML-DSA, threshold 2, and a second ML-DSA key that can stand in for the
	// ed25519 one: the two ML-DSA keys together reach the threshold, so the fee counts two
	register, _ := updatePermissionTx(t, nodes[0], wallets[0], ownerPermission(2, walletSigner(wallets[0]), key.withProof(1), other.withProof(1)))
	nodes = proposeOneBlock(t, nodes, c, register)

	tx, txHash := transferTx(t, nodes[0], wallets[0], wallets[1], 1000)
	require.Equal(t, cost.BandwidthFee+2*defaultFeePerPQSignature, tx.GetBandwidthFee())

	before := balance(nodes[0], wallets[1])
	tx.Signature = nil
	tx.Signatures = []*transaction.TxSignature{key.sign(t, txHash), walletEntry(t, nodes[0], wallets[0], tx)}
	nodes = proposeOneBlock(t, nodes, c, tx)
	for _, n := range nodes {
		require.Equal(t, before+1000, balance(n, wallets[1]), "paying for two signatures and carrying one is fine")
	}
}

// setSignaturePrice sets FeePerPQSignature on every node, as a passed proposal would
func setSignaturePrice(nodes []*processorNode.ProcessorNode, price int64) {
	for _, n := range nodes {
		params := n.ProposalController.GetActiveParameters()
		params[int32(kapps.EnumParameter_FeePerPQSignature)] = &kapps.Parameter{
			Type: kapps.EnumType_Int64, Value: []byte(strconv.FormatInt(price, 10)),
		}
		n.ProposalController.RestoreParameters(params)
	}
}

// KLC-2924: governance may price a post-quantum signature above what the per-tx gas cap allows as
// gas. The signature fee is not gas, so the account can still transact; a legacy tx declaring the
// same surplus is gas, and is still refused at admission. The test nodes' interceptor runs on a
// free fee handler, so this covers the tx validator's exact check and block processing; the
// interceptor's side is TestInterceptedTransaction_ASignatureFeeAboveTheGasCapIsNotGas.
func TestPQKeys_ASignatureFeeAboveTheGasCapIsNotGas(t *testing.T) {
	nodes, wallets := setupNodes(t)
	key := newMLDSAKey(t, 1)
	c := newChain()

	register, _ := updatePermissionTx(t, nodes[0], wallets[0], ownerPermission(1, walletSigner(wallets[0]), key.withProof(1)))
	nodes = proposeOneBlock(t, nodes, c, register)

	legacy, _ := transferTx(t, nodes[0], wallets[1], wallets[0], 1000)
	cost, err := nodes[0].EconomicsData.ComputeTransactionCost(legacy, false)
	require.NoError(t, err)
	require.NotZero(t, cost.GasMultiplier)
	price := int64(nodes[0].EconomicsData.MaxGasLimitPerTX()/cost.GasMultiplier) + 1 // #nosec G115
	setSignaturePrice(nodes, price)

	legacy.RawData.BandwidthFee = cost.BandwidthFee + price
	signWithWallet(t, nodes[0], wallets[1], legacy)
	_, err = nodes[0].SendTransaction(legacy)
	require.ErrorIs(t, err, process.ErrInvalidMaxGasLimitPerTx, "as gas, the surplus is over the cap")

	before := balance(nodes[0], wallets[1])
	tx, txHash := transferTx(t, nodes[0], wallets[0], wallets[1], 1000)
	require.Equal(t, cost.BandwidthFee+price, tx.GetBandwidthFee())
	tx.Signature = nil
	tx.Signatures = []*transaction.TxSignature{key.sign(t, txHash)}
	_, err = nodes[0].SendTransaction(tx)
	require.NoError(t, err, "the same surplus paying for a signature is admitted")

	nodes = proposeOneBlock(t, nodes, c, tx)
	for _, n := range nodes {
		require.Equal(t, before+1000, balance(n, wallets[1]))
	}
}
