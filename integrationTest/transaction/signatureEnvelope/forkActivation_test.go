package signatureEnvelope

import (
	"testing"
	"time"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/core/process"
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
