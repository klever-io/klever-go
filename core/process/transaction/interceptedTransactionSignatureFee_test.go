package transaction_test

import (
	"strconv"
	"testing"

	commonMock "github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/core/process/economics"
	dataTransaction "github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/kapps"
	"github.com/stretchr/testify/require"
)

// KLC-2924: the interceptor can't tell a signature fee from gas, since only the sender's permission
// says how much of the declared bandwidth fee pays for signatures. It lets a tx over the per-tx gas
// cap through when the most any tx can pay for its signatures explains the excess, and leaves the
// exact check to the tx validator. Before the fork that most is 0, and nothing changes.
func TestInterceptedTransaction_ASignatureFeeAboveTheGasCapIsNotGas(t *testing.T) {
	t.Parallel()

	chainID := []byte("chain")
	newTx := func(t *testing.T) *dataTransaction.Transaction {
		tx := dataTransaction.NewBaseTransaction(senderAddress, 0, nil, 0, 0)
		tx.Signature = append(tx.Signature, sigOk)
		require.NoError(t, tx.SetChainID(chainID))
		require.NoError(t, AddTransfer(tx, createMockPubkeyConverter(), senderAddress, recvAddress, token, 10))
		return tx
	}
	withPrice := func(t *testing.T, price int64) *economics.EconomicsData {
		ed, err := economics.NewEconomicsData(economics.ArgsNewEconomicsData{EpochNotifier: &commonMock.EpochNotifierStub{}})
		require.NoError(t, err)
		pc := createProposalController()
		params := pc.GetActiveParameters()
		params[int32(kapps.EnumParameter_FeePerPQSignature)] = &kapps.Parameter{
			Type: kapps.EnumType_Int64, Value: []byte(strconv.FormatInt(price, 10)),
		}
		pc.RestoreParameters(params)
		require.NoError(t, ed.SetProposalController(pc))
		return ed
	}
	// a bandwidth fee whose surplus over the cost is beyond the gas cap by one unit of fee
	overTheCap := func(t *testing.T, ed *economics.EconomicsData, extra int64) (*dataTransaction.Transaction, int64) {
		tx := newTx(t)
		cost, err := ed.ComputeTransactionCost(tx, false)
		require.NoError(t, err)
		require.NotZero(t, cost.GasMultiplier)
		surplus := int64(ed.MaxGasLimitPerTX()/cost.GasMultiplier) + 1 // #nosec G115
		tx.RawData.BandwidthFee = cost.BandwidthFee + surplus + extra
		tx.RawData.KAppFee = cost.KAppFee
		return tx, surplus
	}
	check := func(t *testing.T, ed *economics.EconomicsData, tx *dataTransaction.Transaction) (*dataTransaction.Transaction, error) {
		txi, err := createInterceptedTxFromPlainTx(tx, ed, chainID, 1)
		require.NoError(t, err)
		return txi.FeeTransaction(), txi.CheckValidity()
	}

	t.Run("before the fork the surplus is gas, and over the cap", func(t *testing.T) {
		t.Parallel()
		ed := withPrice(t, 0)
		tx, _ := overTheCap(t, ed, 0)
		_, err := check(t, ed, tx)
		require.ErrorIs(t, err, process.ErrInvalidMaxGasLimitPerTx)
	})

	t.Run("a surplus the signatures can explain is let through, as no gas", func(t *testing.T) {
		t.Parallel()
		ed := withPrice(t, 1_000_000)
		tx, surplus := overTheCap(t, ed, 0)
		ed = withPrice(t, surplus) // one post-quantum signature costs the whole surplus
		intercepted, err := check(t, ed, tx)
		require.NoError(t, err)
		require.Zero(t, intercepted.GasLimit)
	})

	t.Run("what the signatures can't explain stays gas, under the cap", func(t *testing.T) {
		t.Parallel()
		ed := withPrice(t, 1_000_000)
		tx, surplus := overTheCap(t, ed, 0)
		price := surplus / 20 // ten signers pay half the surplus
		ed = withPrice(t, price)
		intercepted, err := check(t, ed, tx)
		require.NoError(t, err)
		cost, err := ed.ComputeTransactionCost(tx, false)
		require.NoError(t, err)
		require.Equal(t, uint64(surplus-10*price)*cost.GasMultiplier, intercepted.GasLimit) // #nosec G115
	})

	t.Run("a surplus beyond what any tx can pay for signatures is refused", func(t *testing.T) {
		t.Parallel()
		ed := withPrice(t, 1_000_000)
		tx, _ := overTheCap(t, ed, 10*1_000_000) // the most ten signers pay: the excess remains
		_, err := check(t, ed, tx)
		require.ErrorIs(t, err, process.ErrInvalidMaxGasLimitPerTx)
	})
}

// A price the interceptor can't read lets nothing through: the gas cap stands
func TestInterceptedTransaction_AnUnreadableSignaturePriceKeepsTheGasCap(t *testing.T) {
	t.Parallel()

	chainID := []byte("chain")
	tx := dataTransaction.NewBaseTransaction(senderAddress, 0, nil, 0, 100)
	tx.Signature = append(tx.Signature, sigOk)
	require.NoError(t, tx.SetChainID(chainID))
	require.NoError(t, AddTransfer(tx, createMockPubkeyConverter(), senderAddress, recvAddress, token, 10))

	feeHandler := &commonMock.FeeHandlerStub{
		CheckValidityTxValuesCalled: func(process.TransactionWithFeeHandler) (*dataTransaction.CostResponse, error) {
			return &dataTransaction.CostResponse{}, nil
		},
		ComputeGasCalled: func(*dataTransaction.Transaction, *dataTransaction.CostResponse) (uint64, uint64, error) {
			return 0, 0, process.ErrInvalidMaxGasLimitPerTx
		},
		MaxSignatureFeeCalled: func() (int64, error) { return 0, process.ErrProposalNotInitialized },
	}
	txi, err := createInterceptedTxFromPlainTx(tx, feeHandler, chainID, 1)
	require.NoError(t, err)
	require.ErrorIs(t, txi.CheckValidity(), process.ErrInvalidMaxGasLimitPerTx)
}
