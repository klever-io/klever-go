package signatureEnvelope

import (
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/integrationTest/processorNode"
	commonTxTest "github.com/klever-io/klever-go/integrationTest/transaction"
	"github.com/stretchr/testify/require"
)

// pqActivation turns a node's PQSignaturesV1 stub on from an epoch, as its epoch notifier reports it
type pqActivation struct {
	forks *mock.ForkControllerStub
	epoch uint32
}

func (a *pqActivation) EpochConfirmed(epoch uint32) { a.forks.PQSignaturesV1Value = epoch >= a.epoch }
func (a *pqActivation) IsInterfaceNil() bool        { return a == nil }

// activatePQSignaturesAt is needed because the test nodes' fork stub has every fork on and ignores
// the enableEpochs config
func activatePQSignaturesAt(t *testing.T, nodes []*processorNode.ProcessorNode, epoch uint32) {
	t.Helper()
	for _, n := range nodes {
		forks, ok := n.ForkController.(*mock.ForkControllerStub)
		require.True(t, ok, "%T", n.ForkController)
		n.EpochNotifier.RegisterNotifyHandler(&pqActivation{forks: forks, epoch: epoch})
		require.False(t, forks.PQSignaturesV1())
	}
}

// KLC-3132: an envelope is refused by the three sites until PQSignaturesV1 activates, and one that
// waits in the pools runs on every node right after. An account that keeps using field 2 is not
// affected.
func TestEnvelope_ActivatesAtTheForkEpoch(t *testing.T) {
	nodes, wallets := setupNodes(t)
	legacy := commonTxTest.CreateAndMintAccount(1_000_000_000, nodes)
	activatePQSignaturesAt(t, nodes, 1)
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
