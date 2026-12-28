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

// twoSignerAccount gives the owner a permission with two ed25519 signers of weight 1, the owner's
// wallet and the payee's, and the threshold
func twoSignerAccount(t *testing.T, threshold int64) *lifecycle {
	t.Helper()
	nodes, wallets := setupNodes(t)
	l := &lifecycle{t: t, nodes: nodes, chain: newChain(), owner: wallets[0], payee: wallets[1]}
	register, _ := updatePermissionTx(t, nodes[0], l.owner, l.twoSigners(threshold))
	l.runBlock(register)
	l.settled = 1
	require.Equal(t, l.settled, nonce(l.nodes[0], l.owner))
	return l
}

func (l *lifecycle) twoSigners(threshold int64) *transaction.AccPermission {
	return ownerPermission(threshold, walletSigner(l.owner), walletSigner(l.payee))
}

// signedByBoth returns a copy of tx with both wallets' signatures in the envelope
func (l *lifecycle) signedByBoth(tx *transaction.Transaction) *transaction.Transaction {
	l.t.Helper()
	return envelopeOnly(proto.Clone(tx).(*transaction.Transaction),
		walletEntry(l.t, l.nodes[0], l.owner, tx), walletEntry(l.t, l.nodes[0], l.payee, tx))
}

// A node that requested a transaction for a block checks it against its own state, where the
// permission may still need fewer signatures than when the block runs it. The node takes the
// transaction, and then the block.
func TestEnvelope_ARequestedTransactionMayCarryASurplusSignature(t *testing.T) {
	l := twoSignerAccount(t, 1)
	raise, _ := updatePermissionTx(t, l.nodes[0], l.owner, l.twoSigners(2))
	tx, _ := l.transfer()
	tx = l.signedByBoth(tx)
	key := poolKey(t, l.nodes[0], tx)

	var err error
	l.nodes, _, err = integrationTest.ConsensusNodes(l.nodes, l.chain.slot)
	require.NoError(t, err)
	syncing := l.nodes[1]
	addToEveryPool(t, l.nodes, raise)
	addToEveryPool(t, l.nodes[:1], tx)
	l.proposeOnly()
	l.settled += 2
	require.Equal(t, l.settled, nonce(l.nodes[0], l.owner), "the proposer ran both transactions")
	require.Equal(t, uint64(1), nonce(syncing, l.owner))

	_, verdict, err := syncing.AdmissionVerdicts(tx)
	require.NoError(t, err)
	require.ErrorIs(t, verdict, process.ErrSurplusSignatures, "as a new transaction it is refused")

	syncing.WhiteListHandler.Add([][]byte{key}) // as requesting it does
	gossip(t, syncing, tx)
	waitInPool(t, syncing, key)
	require.NoError(t, syncing.SyncNode(l.chain.nonce-1))
	require.Equal(t, l.stateOf(l.nodes[0]), l.stateOf(syncing))
}

// The signatures a transaction needed when it was admitted may be more than it needs when its block
// runs it. Block processing takes them in either signature field, with the same result.
func TestEnvelope_ALoweredThresholdKeepsAnAdmittedTransaction(t *testing.T) {
	l := twoSignerAccount(t, 2)
	lower, _ := updatePermissionTx(t, l.nodes[0], l.owner, l.twoSigners(1))
	lower = l.signedByBoth(lower)
	tx, _ := l.transfer()
	envelope := l.signedByBoth(tx)
	legacy := proto.Clone(tx).(*transaction.Transaction)
	legacy.Signature = nil
	for _, entry := range envelope.Signatures {
		legacy.Signature = append(legacy.Signature, entry.Signature)
	}
	for _, form := range []*transaction.Transaction{lower, envelope, legacy} {
		requireAdmitted(t, l.nodes[0], form)
	}

	var err error
	l.nodes, _, err = integrationTest.ConsensusNodes(l.nodes, l.chain.slot)
	require.NoError(t, err)
	addToEveryPool(t, l.nodes, lower)
	addToEveryPool(t, l.nodes[:1], envelope)
	addToEveryPool(t, l.nodes[1:], legacy)
	require.NoError(t, l.proposeBlock())
	l.settled += 2
	for _, n := range l.nodes {
		require.Equal(t, l.settled, nonce(n, l.owner))
		require.Equal(t, l.stateOf(l.nodes[0]), l.stateOf(n))
	}
}

// A block runs a transaction that carries more post-quantum signatures than its fee pays for. The
// proposer holds it with one and the validators with two, and both charge it the same.
func TestEnvelope_ABlockTakesMorePostQuantumSignaturesThanTheFeePaysFor(t *testing.T) {
	nodes, wallets := setupNodes(t)
	l := &lifecycle{t: t, nodes: nodes, chain: newChain(), owner: wallets[0], payee: wallets[1]}
	a, b := newMLDSAKey(t, 1), newMLDSAKey(t, 2)
	register, _ := updatePermissionTx(t, l.nodes[0], l.owner, ownerPermission(1, a.withProof(1), b.withProof(1)))
	l.runBlock(register)
	l.settled++

	tx, _ := l.transfer()
	paid := l.signedBy(a, tx, computedFee(t, l.nodes[0], tx)+defaultFeePerPQSignature)
	requireAdmitted(t, l.nodes[0], paid)
	hash := hashOf(t, l.nodes[0], paid)
	surplus := envelopeOnly(proto.Clone(paid).(*transaction.Transaction), a.sign(t, hash), b.sign(t, hash))

	l.placeForms(paid, surplus, process.ErrSurplusSignatures)
	require.NoError(t, l.proposeBlock())
	l.settled++
	for _, n := range l.nodes {
		require.Equal(t, l.settled, nonce(n, l.owner))
		require.Equal(t, l.stateOf(l.nodes[0]), l.stateOf(n))
	}
}

func requireAdmitted(t *testing.T, node *processorNode.ProcessorNode, tx *transaction.Transaction) {
	t.Helper()
	interceptor, validator, err := node.AdmissionVerdicts(tx)
	require.NoError(t, err)
	require.NoError(t, interceptor)
	require.NoError(t, validator)
}
