package signatureEnvelope

import (
	"testing"
	"time"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/data/batch"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/integrationTest"
	"github.com/klever-io/klever-go/integrationTest/processorNode"
	commonTxTest "github.com/klever-io/klever-go/integrationTest/transaction"
	"github.com/stretchr/testify/require"
)

// setupNodesBeforePQSignatures starts nodes with the production fork controller, PQSignaturesV1
// active from epoch 1 and every other fork from genesis
func setupNodesBeforePQSignatures(t *testing.T, numWallets int) ([]*processorNode.ProcessorNode, []*processorNode.NodeAccount) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping test in short mode.")
	}
	mainConfig := commonTxTest.LoadDefaultConfigs(t, commonTxTest.ConfigPath)
	mainConfig.EnableEpochs = config.EnableEpochs{PQSignaturesV1: 1}
	nodes, err := processorNode.CreateNodesWithForkController(2, 2, mainConfig, processorNode.ForksFromConfig(mainConfig.EnableEpochs))
	require.NoError(t, err)
	closeAtEnd(t, nodes)

	wallets := make([]*processorNode.NodeAccount, numWallets)
	for i := range wallets {
		wallets[i] = processorNode.CreateNodeAccount()
	}
	integrationTest.MintAllWallets(nodes, wallets, 1_000_000_000_000)
	time.Sleep(300 * time.Millisecond)
	for _, n := range nodes {
		require.False(t, n.ForkController.PQSignaturesV1())
		require.True(t, n.ForkController.FixAuditChangesV7())
	}
	return nodes, wallets
}

// KLC-3132: an envelope is refused by the three sites until PQSignaturesV1 activates, and one that
// waits in the pools runs on every node right after. An account that keeps using field 2 is not
// affected.
func TestEnvelope_ActivatesAtTheForkEpoch(t *testing.T) {
	nodes, wallets := setupNodesBeforePQSignatures(t, 3)
	legacy := wallets[2]
	l := &lifecycle{t: t, nodes: nodes, chain: newChain(), owner: wallets[0], payee: wallets[1]}
	before := balance(l.nodes[0], l.payee)

	early, _ := l.transfer()
	envelopeOnly(early, walletEntry(t, l.nodes[0], l.owner, early))
	interceptor, validator, err := l.nodes[0].AdmissionVerdicts(early)
	require.NoError(t, err)
	require.ErrorIs(t, interceptor, common.ErrNoSignatures, "the interceptor only looks at field 2")
	require.ErrorIs(t, validator, process.ErrSignatureEnvelopeNotEnabled)

	const legacyAmount = 1
	sent := uint64(0)
	for l.epoch() < 1 {
		require.Less(t, sent, uint64(2*slotsPerEpoch), "the chain does not reach the fork epoch")
		addToEveryPool(t, l.nodes, early) // a proposer that refuses it drops it from its pool
		tx, _ := transferTx(t, l.nodes[0], legacy, l.payee, legacyAmount)
		l.nodes = proposeOneBlock(t, l.nodes, l.chain, tx)
		sent++
		for _, n := range l.nodes {
			require.Zero(t, nonce(n, l.owner), "the envelope ran before the fork")
			if l.epoch() < 1 { // the epoch start block carries no transactions
				require.Equal(t, sent, nonce(n, legacy))
			}
		}
	}

	tx, _ := transferTx(t, l.nodes[0], legacy, l.payee, legacyAmount)
	l.nodes = proposeOneBlock(t, l.nodes, l.chain, tx)
	sent++
	l.settled = 1
	for _, n := range l.nodes {
		require.True(t, n.ForkController.PQSignaturesV1())
		require.Equal(t, l.settled, nonce(n, l.owner), "the waiting envelope runs once the fork is active")
		require.Equal(t, sent, nonce(n, legacy))
		require.Equal(t, before+transferAmount+int64(sent)*legacyAmount, balance(n, l.payee)) // #nosec G115
	}

	fresh, _ := l.transfer()
	l.commit(envelopeOnly(fresh, walletEntry(t, l.nodes[0], l.owner, fresh)))
}

// Before PQSignaturesV1 a node refuses a new transaction that registers a post-quantum key, from
// its API and from gossip, but takes the same transaction when it requested it for a block. Block
// processing runs it on every node as before the refusal existed.
func TestPQKeys_BeforeTheForkOnlyARequestedRegistrationIsAdmitted(t *testing.T) {
	nodes, wallets := setupNodesBeforePQSignatures(t, 3)
	owner, sender := wallets[0], wallets[1]
	key := newMLDSAKey(t, 1)

	// the transaction builder refuses the signer too, so it goes into a built transaction
	register, _ := updatePermissionTx(t, nodes[0], owner, ownerPermission(1, walletSigner(owner)))
	register.RawData.Contract[0].Parameter = permissionParameter(t, ownerPermission(1, walletSigner(owner), key.withProof(1)))
	register, _ = repriceAndSign(t, nodes[0], owner, register)
	_, err := nodes[0].SendTransaction(register)
	require.ErrorIs(t, err, process.ErrPostQuantumSignersNotEnabled)

	// a node handles the transactions of one message in order, so once it holds the transfer it
	// has decided on the registration
	transfer, _ := transferTx(t, nodes[0], sender, wallets[2], transferAmount)
	registerKey, transferKey := poolKey(t, nodes[0], register), poolKey(t, nodes[0], transfer)
	for _, n := range nodes {
		gossip(t, n, register, transfer)
		waitInPool(t, n, transferKey)
		_, found := n.DataPool.Transactions().SearchFirstData(registerKey)
		require.False(t, found, "gossip admitted the registration")

		n.RequestHandler.RequestTransaction([][]byte{registerKey})
		gossip(t, n, register)
		waitInPool(t, n, registerKey)
	}

	nodes = proposeOneBlock(t, nodes, newChain())
	for _, n := range nodes {
		require.False(t, n.ForkController.PQSignaturesV1())
		require.Equal(t, uint64(1), nonce(n, sender))
		require.Equal(t, uint64(1), nonce(n, owner), "the block carries the registration")
		require.Empty(t, storedPQKey(t, n, owner.Address, key.id))
		permission, _, err := integrationTest.GetUserAccount(n, owner.Address).GetPermission(0)
		require.NoError(t, err)
		require.Len(t, permission.Signers, 2)
		require.Equal(t, key.id, permission.Signers[1].Address)
		require.Zero(t, permission.Signers[1].Algorithm, "stored as before the fork")
	}
}

// Before PQSignaturesV1 a node refuses a message with an envelope, and every transaction in it, even
// when it requested them. Once a block turns the fork on, it can request all of them again at once.
func TestEnvelope_ANodeRequestsRefusedTransactionsAgainAtTheFork(t *testing.T) {
	nodes, wallets := setupNodesBeforePQSignatures(t, 3)
	l := &lifecycle{t: t, nodes: nodes, chain: newChain(), owner: wallets[0], payee: wallets[2]}
	legacy, _ := transferTx(t, nodes[0], wallets[1], l.payee, transferAmount)
	envelope, _ := l.transfer()
	envelopeOnly(envelope, walletEntry(t, nodes[0], l.owner, envelope))
	keys := [][]byte{poolKey(t, nodes[0], legacy), poolKey(t, nodes[0], envelope)}

	for l.chain.slot%slotsPerEpoch != 0 { // the epoch start block turns the fork on
		l.runBlock()
	}
	for _, n := range l.nodes {
		require.False(t, n.ForkController.PQSignaturesV1())
		n.RequestHandler.RequestTransaction(keys)
		for _, key := range keys {
			require.True(t, n.RequestedItemsHandler.Has(string(key)))
		}
		require.ErrorIs(t, deliver(t, n, legacy, envelope), common.ErrNoSignatures)
	}

	l.runBlock()
	validator := l.nodes[1] // building a block, as the proposer did, forgets no request
	require.True(t, validator.ForkController.PQSignaturesV1())
	for _, key := range keys {
		require.False(t, validator.RequestedItemsHandler.Has(string(key)), "still counted as requested")
	}
	validator.RequestHandler.RequestTransaction(keys)
	for _, key := range keys {
		require.True(t, validator.RequestedItemsHandler.Has(string(key)), "requested again")
	}

	for _, n := range l.nodes {
		gossip(t, n, legacy, envelope)
		for _, key := range keys {
			waitInPool(t, n, key)
		}
	}
	l.runBlock()
	for _, n := range l.nodes {
		require.Equal(t, uint64(1), nonce(n, l.owner))
		require.Equal(t, uint64(1), nonce(n, wallets[1]))
	}
}

// gossip hands transactions to a node's interceptor as one message from a peer
func gossip(t *testing.T, node *processorNode.ProcessorNode, txs ...*transaction.Transaction) {
	t.Helper()
	require.NoError(t, deliver(t, node, txs...))
}

// deliver is gossip that returns the interceptor's refusal
func deliver(t *testing.T, node *processorNode.ProcessorNode, txs ...*transaction.Transaction) error {
	t.Helper()
	message := &batch.Batch{}
	for _, tx := range txs {
		data, err := node.InternalMarshalizer.Marshal(tx)
		require.NoError(t, err)
		message.Data = append(message.Data, data)
	}
	data, err := node.InternalMarshalizer.Marshal(message)
	require.NoError(t, err)
	interceptor, err := node.InterceptorsContainer.Get(common.TransactionTopic)
	require.NoError(t, err)
	return interceptor.ProcessReceivedMessage(&mock.P2PMessageMock{DataField: data, PeerField: "peer"}, "peer")
}

func waitInPool(t *testing.T, node *processorNode.ProcessorNode, key []byte) {
	t.Helper()
	require.Eventually(t, func() bool {
		_, found := node.DataPool.Transactions().SearchFirstData(key)
		return found
	}, 5*time.Second, 10*time.Millisecond)
}
