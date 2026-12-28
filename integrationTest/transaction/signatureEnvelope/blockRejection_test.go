package signatureEnvelope

import (
	"testing"

	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/integrationTest"
	"github.com/klever-io/klever-go/integrationTest/processorNode"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// KLC-3245: a validator that finds a refused envelope in a proposed block rejects the block and
// keeps its state. The transaction hash leaves the signatures out, so the proposer can hold a form
// of the transaction it runs while the validator holds a refused form of the same transaction. A
// form that only admission refuses, for a signature the threshold doesn't need, runs the same.
func TestEnvelope_AValidatorRejectsABlockWithARefusedEnvelope(t *testing.T) {
	nodes, wallets := setupNodes(t)
	l := &lifecycle{t: t, nodes: nodes, chain: newChain(), owner: wallets[0], payee: wallets[1]}
	key := newMLDSAKey(t, 1)

	// either key alone meets the threshold
	register, _ := updatePermissionTx(t, l.nodes[0], l.owner, ownerPermission(1, walletSigner(l.owner), key.withProof(1)))
	l.runBlock(register)
	l.settled++

	tx, _ := l.transfer()
	mixed := proto.Clone(tx).(*transaction.Transaction)
	mixed.Signatures = []*transaction.TxSignature{walletEntry(t, l.nodes[0], l.owner, tx)}
	l.rejectBlock(tx, mixed, process.ErrMixedSignatureFields)

	tx, txHash := l.transfer()
	surplus := envelopeOnly(proto.Clone(tx).(*transaction.Transaction),
		walletEntry(t, l.nodes[0], l.owner, tx), key.sign(t, txHash))
	l.placeForms(tx, surplus, process.ErrSurplusSignatures)
	require.NoError(t, l.proposeBlock())
	l.settled++
	for _, n := range l.nodes {
		require.Equal(t, l.settled, nonce(n, l.owner))
		require.Equal(t, l.stateOf(l.nodes[0]), l.stateOf(n))
	}
}

// placeForms gives the next proposer one form of a transaction and the validators another, which
// admission refuses with want
func (l *lifecycle) placeForms(valid, refused *transaction.Transaction, want error) {
	t := l.t
	t.Helper()
	require.Equal(t, poolKey(t, l.nodes[0], valid), poolKey(t, l.nodes[0], refused), "both forms are the same transaction")
	_, verdict, err := l.nodes[0].AdmissionVerdicts(refused)
	require.NoError(t, err)
	require.ErrorIs(t, verdict, want)

	l.nodes, _, err = integrationTest.ConsensusNodes(l.nodes, l.chain.slot)
	require.NoError(t, err)
	require.NotEmpty(t, l.nodes[1:])
	addToEveryPool(t, l.nodes[:1], valid)
	addToEveryPool(t, l.nodes[1:], refused)
}

// rejectBlock proposes a block with a transaction the validators hold in a refused form, checks
// that they reject the block with an execution mismatch and an unchanged state, and then that they
// accept the same block with the form the proposer ran
func (l *lifecycle) rejectBlock(valid, refused *transaction.Transaction, want error) {
	t := l.t
	t.Helper()
	l.placeForms(valid, refused, want)
	key, validators := poolKey(t, l.nodes[0], valid), l.nodes[1:]
	l.rejectProposal(key)

	for _, n := range validators {
		n.DataPool.Transactions().RemoveData(key, "0")
	}
	addToEveryPool(t, validators, valid)
	l.acceptRejected()
}

// rejectProposal has the first node propose a block with the transaction and checks that the
// others reject it with an execution mismatch and an unchanged state
func (l *lifecycle) rejectProposal(key []byte) {
	t := l.t
	t.Helper()
	proposer, validators := l.nodes[0], l.nodes[1:]
	before := make([]nodeState, len(validators))
	for i, n := range validators {
		before[i] = l.stateOf(n)
	}

	err := l.proposeBlock()
	require.ErrorIs(t, err, process.ErrBlockExecutionNotMatchingHeader)
	require.ErrorIs(t, err, process.ErrInvalidTXFees)
	require.Same(t, proposer, l.nodes[0])
	require.Equal(t, [][]byte{key}, proposer.Blkc.GetCurrentBlockHeader().GetTxHashes(), "the block carries the transaction")
	for i, n := range validators {
		require.Equal(t, before[i], l.stateOf(n), "a rejected block changed the state")
	}
}

// acceptRejected checks that the validators accept the block they rejected, once the only thing
// the test put in its way is gone
func (l *lifecycle) acceptRejected() {
	t := l.t
	t.Helper()
	l.settled++
	for _, n := range l.nodes[1:] {
		require.NoError(t, n.SyncNode(l.chain.nonce-1), "only the refused transaction kept the block out")
		require.Equal(t, l.stateOf(l.nodes[0]), l.stateOf(n))
		require.Equal(t, l.settled, nonce(n, l.owner))
	}
}

// nodeState is what a node committed: its head, its tries and the lifecycle accounts
type nodeState struct {
	head                   []byte
	accounts, kapps, peers []byte
	ownerNonce             uint64
	ownerBalance, received int64
}

func (l *lifecycle) stateOf(n *processorNode.ProcessorNode) nodeState {
	l.t.Helper()
	accounts, err := n.AccountsAdapter.RootHash()
	require.NoError(l.t, err)
	kapps, err := n.KappsAdapter.RootHash()
	require.NoError(l.t, err)
	peers, err := n.PeersAdapter.RootHash()
	require.NoError(l.t, err)
	return nodeState{
		head: n.Blkc.GetCurrentBlockHeaderHash(), accounts: accounts, kapps: kapps, peers: peers,
		ownerNonce: nonce(n, l.owner), ownerBalance: balance(n, l.owner), received: balance(n, l.payee),
	}
}
