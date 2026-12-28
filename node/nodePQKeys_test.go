package node_test

import (
	"encoding/hex"
	"testing"

	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/kapp"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/node"
	"github.com/stretchr/testify/require"
)

// kappsWithForks is a kApp controller with a fork controller of the test's choice
type kappsWithForks struct {
	kapp.KAppController
	forks core.ForkController
}

func (k kappsWithForks) GetForkController() core.ForkController { return k.forks }

// Both ways to broadcast a transaction through the API refuse a post-quantum signer before
// PQSignaturesV1, and take it from the fork on
func TestSendTransactions_RefusePostQuantumSignersBeforeTheFork(t *testing.T) {
	t.Parallel()

	sender, err := hex.DecodeString(createDummyHexAddress(64))
	require.NoError(t, err)
	newTx := func() *transaction.Transaction {
		tx := transaction.NewBaseTransaction(sender, 0, nil, 0, 0)
		require.NoError(t, tx.SetChainID(chainID))
		require.NoError(t, tx.PushContract(transaction.TXContract_UpdateAccountPermissionContractType,
			&transaction.UpdateAccountPermissionContract{Permissions: []*transaction.AccPermission{{
				Type: transaction.AccPermission_Owner, Threshold: 1,
				Signers: []*transaction.AccKey{{Address: sender, Weight: 1, Algorithm: transaction.SignatureAlgorithm_SigMLDSA44}},
			}}}))
		tx.AddSignature(sigOk)
		return tx
	}

	sends := map[string]func(n *node.Node) error{
		"one": func(n *node.Node) error {
			_, err := n.SendTransaction(newTx())
			return err
		},
		"bulk": func(n *node.Node) error {
			_, err := n.SendBulkTransactions([]*transaction.Transaction{newTx()})
			return err
		},
	}
	for name, send := range sends {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			for _, active := range []bool{false, true} {
				accounts := &mock.AccountsStub{GetExistingAccountCalled: func(address []byte) (state.AccountHandler, error) {
					return state.NewUserAccount(address)
				}}
				forks := mock.NewForkControllerStub().SetFork("PQSignaturesV1", active)
				n, err := createNode(t, node.WithForkController(forks),
					node.WithKAppController(kappsWithForks{getKAppController(t, accounts), forks}))
				require.NoError(t, err)

				err = send(n)
				if active {
					require.NoError(t, err)
				} else {
					require.ErrorIs(t, err, process.ErrPostQuantumSignersNotEnabled)
				}
			}
		})
	}
}
