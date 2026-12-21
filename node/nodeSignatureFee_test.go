package node_test

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The node prices a transaction with the fee for the post-quantum signatures the sender's
// permission can need, as block processing charges it (KLC-2924)
func TestEstimateTransactionFees_AddsTheSignatureFee(t *testing.T) {
	t.Parallel()

	const baseFee, signatureFee = int64(1e6), int64(3e6)
	sender, err := hex.DecodeString(createDummyHexAddress(64))
	require.NoError(t, err)
	expected := errors.New("expected")

	userAccount := func(address []byte) state.AccountHandler {
		acc, _ := state.NewUserAccount(address)
		acc.Permissions = []*state.Permission{{ID: 0, Type: state.Permission_Owner, Threshold: 1}}
		return acc
	}

	cases := []struct {
		name        string
		account     func(address []byte) (state.AccountHandler, error)
		permID      int32
		feeErr      error
		sigFee      int64
		wantFee     int64
		wantErr     error
		wantPricing bool
	}{
		{name: "an account whose permission has post-quantum signers",
			account: func(a []byte) (state.AccountHandler, error) { return userAccount(a), nil },
			wantFee: baseFee + signatureFee, wantPricing: true},
		{name: "an account that doesn't exist yet has the default ed25519 owner",
			account: func([]byte) (state.AccountHandler, error) { return nil, common.ErrAccNotFound },
			wantFee: baseFee},
		{name: "a permission the account doesn't hold is left to processing",
			account: func(a []byte) (state.AccountHandler, error) { return userAccount(a), nil },
			permID:  7, wantFee: baseFee},
		{name: "an account that isn't a user account",
			account: func(a []byte) (state.AccountHandler, error) { return state.NewPeerAccount(a) },
			wantFee: baseFee},
		{name: "an error reading the account",
			account: func([]byte) (state.AccountHandler, error) { return nil, expected },
			wantErr: expected},
		{name: "the fee handler's error",
			account: func(a []byte) (state.AccountHandler, error) { return userAccount(a), nil },
			feeErr:  expected, wantErr: expected, wantPricing: true},
		{name: "a signature fee that overflows the bandwidth fee",
			account: func(a []byte) (state.AccountHandler, error) { return userAccount(a), nil },
			sigFee:  math.MaxInt64, wantErr: common.ErrInt64Overflow, wantPricing: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			priced := false
			feeHandler := &mock.FeeHandlerStub{
				ComputeTransactionCostCalled: func(process.TransactionWithFeeHandler) (*transaction.CostResponse, error) {
					return &transaction.CostResponse{BandwidthFee: baseFee}, nil
				},
				ComputeSignatureFeeCalled: func(*state.Permission) (int64, error) {
					priced = true
					if tc.sigFee != 0 {
						return tc.sigFee, tc.feeErr
					}
					return signatureFee, tc.feeErr
				},
			}
			accounts := &mock.AccountsStub{GetExistingAccountCalled: tc.account}
			n, err := createNodeWithFeeHandlerAndAccounts(t, feeHandler, accounts)
			require.NoError(t, err)

			tx := transaction.NewBaseTransaction(sender, 0, nil, 0, 0)
			require.NoError(t, tx.SetChainID(chainID))
			tx.RawData.PermissionID = tc.permID
			require.NoError(t, tx.AddTransaction(transaction.TXArgs{
				Type:       uint32(transaction.TXContract_TransferContractType),
				Sender:     sender,
				Contract:   json.RawMessage(`{"receiver": "ff5f4bf41899fcabd6751809c037f7f18838eacad8c59d27f221dc9be9301854", "amount": 1000}`),
				NodeHelper: n,
			}))

			cost, err := n.EstimateTransactionFees(tx)
			assert.Equal(t, tc.wantPricing, priced)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantFee, cost.BandwidthFee)
		})
	}
}

// Simulate builds the transaction through CreateTransaction, so the bandwidth fee it answers
// carries the fee for the post-quantum signatures the sender's permission can need (KLC-2924)
func TestCreateTransaction_TheSimulatedBandwidthFeeIncludesTheSignatureFee(t *testing.T) {
	t.Parallel()

	const baseFee, signatureFee = int64(1e6), int64(3e6)
	feeHandler := &mock.FeeHandlerStub{
		ComputeTransactionCostCalled: func(process.TransactionWithFeeHandler) (*transaction.CostResponse, error) {
			return &transaction.CostResponse{BandwidthFee: baseFee}, nil
		},
		ComputeSignatureFeeCalled: func(*state.Permission) (int64, error) { return signatureFee, nil },
	}
	accounts := &mock.AccountsStub{GetExistingAccountCalled: func(address []byte) (state.AccountHandler, error) {
		acc, err := state.NewUserAccount(address)
		require.NoError(t, err)
		acc.Permissions = []*state.Permission{{ID: 0, Type: state.Permission_Owner, Threshold: 1}}
		require.NoError(t, acc.AddToBalance(1e9, nil, true))
		return acc, nil
	}}
	n, err := createNodeWithFeeHandlerAndAccounts(t, feeHandler, accounts)
	require.NoError(t, err)

	transfer, err := json.Marshal(map[string]any{"Receiver": createDummyHexAddress(64), "Amount": 10, "Asset": "KLV"})
	require.NoError(t, err)
	base := &transaction.TXBaseInfo{Sender: createDummyHexAddress(64)}

	tx, _, err := n.CreateTransaction(0, base, []json.RawMessage{transfer}, false)
	require.NoError(t, err)
	assert.Equal(t, baseFee+signatureFee, tx.GetBandwidthFee())
}
