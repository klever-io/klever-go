package node

import (
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/stretchr/testify/require"
)

// A node built without accounts can't price the signatures, and says so
func TestNode_ComputeSignatureFeeRequiresAccounts(t *testing.T) {
	t.Parallel()

	n := &Node{}
	fee, err := n.computeSignatureFee(transaction.NewBaseTransaction([]byte("sender"), 0, nil, 0, 0))
	require.ErrorIs(t, err, common.ErrNilAccountsAdapter)
	require.Zero(t, fee)
}
