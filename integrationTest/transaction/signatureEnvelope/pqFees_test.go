package signatureEnvelope

import (
	"testing"

	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/integrationTest"
	"github.com/klever-io/klever-go/integrationTest/processorNode"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// runBlock puts the transactions into every node's pool, past admission and without gossip, and
// makes every node commit one block
func (l *lifecycle) runBlock(txs ...*transaction.Transaction) {
	l.t.Helper()
	for _, tx := range txs {
		addToEveryPool(l.t, l.nodes, tx)
	}
	require.NoError(l.t, l.proposeBlock())
}

// proposeBlock has the slot's proposer commit one block and the other nodes process it, and returns
// their errors
func (l *lifecycle) proposeBlock() error {
	l.t.Helper()
	l.proposeOnly()
	return integrationTest.SyncBlock(l.nodes, 0, l.chain.nonce-1)
}

// proposeOnly has the slot's proposer commit one block that the other nodes have yet to process.
// They get the block straight from the proposer, so it can't arrive late.
func (l *lifecycle) proposeOnly() {
	l.t.Helper()
	nodes, publicKeys, err := integrationTest.ConsensusNodes(l.nodes, l.chain.slot)
	require.NoError(l.t, err)
	l.nodes = nodes
	integrationTest.UpdateSlot(nodes, l.chain.slot)
	require.NoError(l.t, integrationTest.ProposeBlock(nodes, publicKeys, 0, l.chain.slot, l.chain.nonce))

	head := nodes[0].Blkc
	require.Equal(l.t, l.chain.nonce, head.GetCurrentBlockHeader().GetNonce())
	for _, n := range nodes[1:] {
		n.DataPool.Headers().AddHeader(head.GetCurrentBlockHeaderHash(), head.GetCurrentBlockHeader().Clone())
	}
	l.chain.slot++
	l.chain.nonce++
}

// registerKey makes the ML-DSA key the owner's only signer
func (l *lifecycle) registerKey(key mldsaKey) {
	l.t.Helper()
	register, _ := updatePermissionTx(l.t, l.nodes[0], l.owner, ownerPermission(1, key.withProof(1)))
	l.runBlock(register)
	l.settled++
	for _, n := range l.nodes {
		require.Equal(l.t, l.settled, nonce(n, l.owner))
		require.Equal(l.t, key.public, storedPQKey(l.t, n, l.owner.Address, key.id))
	}
}

// signedBy sets the transaction's bandwidth fee and signs it with the ML-DSA key alone
func (l *lifecycle) signedBy(key mldsaKey, tx *transaction.Transaction, bandwidthFee int64) *transaction.Transaction {
	l.t.Helper()
	tx.RawData.BandwidthFee = bandwidthFee
	return envelopeOnly(tx, key.sign(l.t, hashOf(l.t, l.nodes[0], tx)))
}

// computedFee is the transaction's bandwidth fee without the one for its signatures
func computedFee(t *testing.T, node *processorNode.ProcessorNode, tx *transaction.Transaction) int64 {
	t.Helper()
	cost, err := node.EconomicsData.ComputeTransactionCost(tx, false)
	require.NoError(t, err)
	return cost.BandwidthFee
}

// KLC-3293: validators reject a block with a transaction that doesn't pay for its post-quantum
// signature, and keep their state. The proposer holds a price of 0, so it runs the transaction.
func TestPQKeys_AValidatorRejectsABlockWithAnUnderpaidSignature(t *testing.T) {
	nodes, wallets := setupNodes(t)
	l := &lifecycle{t: t, nodes: nodes, chain: newChain(), owner: wallets[0], payee: wallets[1]}
	key := newMLDSAKey(t, 1)
	l.registerKey(key)

	tx, _ := l.transfer()
	underpaid := l.signedBy(key, tx, computedFee(t, l.nodes[0], tx)+defaultFeePerPQSignature-1)
	_, verdict, err := l.nodes[0].AdmissionVerdicts(underpaid)
	require.NoError(t, err)
	require.ErrorIs(t, verdict, process.ErrInvalidTransactionFees)

	l.nodes, _, err = integrationTest.ConsensusNodes(l.nodes, l.chain.slot)
	require.NoError(t, err)
	validators := l.nodes[1:]
	require.NotEmpty(t, validators)
	setSignaturePrice(l.nodes[:1], 0)
	addToEveryPool(t, l.nodes, underpaid)
	l.rejectProposal(poolKey(t, l.nodes[0], underpaid))

	// at the proposer's price the same block is valid, so only the fee kept it out
	setSignaturePrice(validators, 0)
	addToEveryPool(t, validators, underpaid)
	l.acceptRejected()
}

// KLC-3293: before PQSignaturesV1 validators reject a block with a transaction they hold signed
// through the envelope, and take the same block with the legacy signature the proposer ran
func TestEnvelope_AValidatorRejectsABlockWithAnEnvelopeBeforeTheFork(t *testing.T) {
	nodes, wallets := setupNodesBeforePQSignatures(t, 2)
	l := &lifecycle{t: t, nodes: nodes, chain: newChain(), owner: wallets[0], payee: wallets[1]}
	l.runBlock() // the test nodes start with uncommitted state, which the first commit settles

	tx, _ := l.transfer()
	early := envelopeOnly(proto.Clone(tx).(*transaction.Transaction), walletEntry(t, l.nodes[0], l.owner, tx))
	l.rejectBlock(tx, early, process.ErrSignatureEnvelopeNotEnabled)
	for _, n := range l.nodes {
		require.False(t, n.ForkController.PQSignaturesV1())
	}
}

// KLC-3293: the first block of the fork epoch that carries transactions charges for post-quantum
// signatures. Both accounts register a key and sign with it in that block; the one that doesn't
// pay for the signature is left out by every node.
func TestPQKeys_TheSignatureFeeAppliesFromTheFirstBlockOfTheForkEpoch(t *testing.T) {
	nodes, wallets := setupNodesBeforePQSignatures(t, 3)
	paying := &lifecycle{t: t, nodes: nodes, chain: newChain(), owner: wallets[0], payee: wallets[2]}
	for paying.epoch() < 1 {
		require.LessOrEqual(t, paying.chain.nonce, uint64(2*slotsPerEpoch), "the chain does not reach the fork epoch")
		paying.runBlock()
	}
	nodes = paying.nodes
	for _, n := range nodes {
		require.True(t, n.ForkController.PQSignaturesV1())
		require.True(t, n.Blkc.GetCurrentBlockHeader().GetIsEpochStart(), "the epoch has no other block yet")
	}
	short := &lifecycle{t: t, nodes: nodes, chain: paying.chain, owner: wallets[1], payee: wallets[2]}

	var txs []*transaction.Transaction
	for i, l := range []*lifecycle{paying, short} {
		key := newMLDSAKey(t, byte(i+1)) // #nosec G115
		register, _ := updatePermissionTx(t, nodes[0], l.owner, ownerPermission(1, key.withProof(1)))
		transfer, _ := l.transfer()
		fee := computedFee(t, nodes[0], transfer) + defaultFeePerPQSignature
		if l == short {
			fee--
		}
		txs = append(txs, register, l.signedBy(key, transfer, fee))
	}

	before := balance(nodes[0], wallets[2])
	paying.runBlock(txs...)
	for _, n := range paying.nodes {
		require.Equal(t, uint32(1), headEpoch(n))
		require.Equal(t, uint64(2), nonce(n, paying.owner), "the transfer that pays for its signature runs")
		require.Equal(t, uint64(1), nonce(n, short.owner), "the one that pays 1 less is left out")
		require.Equal(t, before+transferAmount, balance(n, wallets[2]))
	}
}

// KLC-3293: the interceptor with the node's real fees, instead of the test nodes' free ones. A
// surplus over the gas cap passes it when signatures can explain it. The tx validator then decides,
// since only the sender's permission says whether they do.
func TestPQKeys_TheInterceptorAllowsForTheSignatureFee(t *testing.T) {
	nodes, wallets := setupNodes(t)
	l := &lifecycle{t: t, nodes: nodes, chain: newChain(), owner: wallets[0], payee: wallets[1]}
	key := newMLDSAKey(t, 1)
	l.registerKey(key)

	node := l.nodes[0]
	node.FeeHandler = node.EconomicsData
	verdicts := func(tx *transaction.Transaction) (error, error) {
		interceptor, validator, err := node.AdmissionVerdicts(tx)
		require.NoError(t, err)
		return interceptor, validator
	}

	tx, _ := l.attempt()
	cost, err := node.EconomicsData.ComputeTransactionCost(tx, false)
	require.NoError(t, err)
	require.NotZero(t, cost.GasMultiplier)
	price := int64(node.EconomicsData.MaxGasLimitPerTX()/cost.GasMultiplier) + 1 // #nosec G115
	signed := l.signedBy(key, tx, cost.BandwidthFee+price)
	ed25519Only, _ := transferTx(t, node, l.payee, l.owner, transferAmount)
	ed25519Only.RawData.BandwidthFee = cost.BandwidthFee + price
	signWithWallet(t, node, l.payee, ed25519Only)

	setSignaturePrice(l.nodes, 0)
	interceptor, _ := verdicts(signed)
	require.ErrorIs(t, interceptor, process.ErrInvalidMaxGasLimitPerTx, "with no signature fee the surplus is gas")

	setSignaturePrice(l.nodes, price)
	interceptor, validator := verdicts(signed)
	require.NoError(t, interceptor)
	require.NoError(t, validator, "the surplus pays for the signature")

	interceptor, validator = verdicts(ed25519Only)
	require.NoError(t, interceptor, "the interceptor reads no permission")
	require.ErrorIs(t, validator, process.ErrInvalidMaxGasLimitPerTx, "an ed25519 signer's surplus is gas")

	// a transaction carries ten signatures at most
	interceptor, _ = verdicts(l.signedBy(key, tx, cost.BandwidthFee+core.MaxPermissionSigners*price))
	require.NoError(t, interceptor)
	interceptor, _ = verdicts(l.signedBy(key, tx, cost.BandwidthFee+(core.MaxPermissionSigners+1)*price))
	require.ErrorIs(t, interceptor, process.ErrInvalidMaxGasLimitPerTx)
}

// KLC-3293: a transaction whose contract fails still pays for its post-quantum signature
func TestPQKeys_AFailedTransactionPaysForItsSignature(t *testing.T) {
	nodes, wallets := setupNodes(t)
	l := &lifecycle{t: t, nodes: nodes, chain: newChain(), owner: wallets[0], payee: wallets[1]}
	key := newMLDSAKey(t, 1)
	l.registerKey(key)

	// it moves more than the owner has, so it fails when it runs
	before := balance(l.nodes[0], l.owner)
	received := balance(l.nodes[0], l.payee)
	tx, _ := transferTx(t, l.nodes[0], l.owner, l.payee, 2*before)
	fee := computedFee(t, l.nodes[0], tx)
	require.NotZero(t, tx.GetKAppFee())

	l.runBlock(l.signedBy(key, proto.Clone(tx).(*transaction.Transaction), fee))
	for _, n := range l.nodes {
		require.Equal(t, l.settled, nonce(n, l.owner), "without the signature fee it is not in the block")
		require.Equal(t, before, balance(n, l.owner))
	}

	failing := l.signedBy(key, tx, fee+defaultFeePerPQSignature)
	hash := hashOf(t, l.nodes[0], failing)
	l.runBlock(failing)
	for _, n := range l.nodes {
		require.Equal(t, transaction.Transaction_FAILED, committedTx(t, n, hash).Result)
		require.Equal(t, l.settled+1, nonce(n, l.owner))
		require.Equal(t, before-fee-defaultFeePerPQSignature, balance(n, l.owner), "it pays its bandwidth fee in full, and no kApp fee")
		require.Equal(t, received, balance(n, l.payee))
	}
}
