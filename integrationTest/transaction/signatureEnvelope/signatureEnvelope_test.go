package signatureEnvelope

import (
	"testing"
	"time"

	"github.com/klever-io/klever-go/core/process/kda/kdautils"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/integrationTest"
	"github.com/klever-io/klever-go/integrationTest/processorNode"
	commonTxTest "github.com/klever-io/klever-go/integrationTest/transaction"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// KLC-2923: a transfer signed through the field-9 envelope goes through the
// interceptor, admission and block processing on both nodes. The integration
// config leaves PQSignaturesV1 at epoch 0, so the envelope is enabled here.
func TestTransaction_TransferSignedThroughTheEnvelope(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping test in short mode.")
	}

	initialBalance := int64(1_000_000_000_000)
	nodes, wallets, err := commonTxTest.CreateStandardSetupForTxTests(2)
	require.Nil(t, err)
	time.Sleep(300 * time.Millisecond)
	defer func() {
		for _, n := range nodes {
			n.Messenger.Close()
		}
	}()
	require.True(t, nodes[0].ForkController.PQSignaturesV1(), "the integration config must enable PQSignaturesV1")

	amount := int64(1000)
	tx, _, err := commonTxTest.CreateTransactionOnly(
		nodes[0],
		wallets[0],
		transaction.TXContract_TransferContractType,
		struct {
			Receiver string
			Amount   int64
			Asset    string
		}{
			Receiver: processorNode.TestAddressPubkeyConverter.Encode(wallets[1].Address),
			Amount:   amount,
			Asset:    "KLV",
		},
	)
	require.Nil(t, err)

	// the signature is over the RawData hash either way: move it from field 2 into the envelope
	tx.Signatures = []*transaction.TxSignature{{
		Algorithm: transaction.SignatureAlgorithm_SigEd25519,
		KeyId:     wallets[0].Address,
		Signature: tx.Signature[0],
	}}
	tx.Signature = nil

	_, err = nodes[0].SendTransaction(tx)
	require.Nil(t, err)
	time.Sleep(1000 * time.Millisecond)

	slot := integrationTest.IncrementAndPrintSlot(0)
	_, _, nodes, err = integrationTest.ProposeAndSyncOneBlock(t, nodes, 0, slot, 1)
	require.Nil(t, err)

	for _, n := range nodes {
		senderAccount := integrationTest.GetUserAccount(n, wallets[0].Address)
		require.NotNil(t, senderAccount)
		assert.Equal(t, uint64(1), senderAccount.GetNonce())
		assert.Equal(t, initialBalance-(amount+tx.GetTotalFees()), senderAccount.GetBalance(kdautils.KLVIdentifier, true))

		receiverAccount := integrationTest.GetUserAccount(n, wallets[1].Address)
		require.NotNil(t, receiverAccount)
		assert.Equal(t, initialBalance+amount, receiverAccount.GetBalance(kdautils.KLVIdentifier, true))
	}
}
