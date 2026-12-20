package transaction_test

import (
	"errors"
	"math"
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/data/state"
	dt "github.com/klever-io/klever-go/data/transaction"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Block processing adds the fee for post-quantum signatures to the computed bandwidth fee and
// refuses a tx that declares less (KLC-2924)
func TestCheckSignatureFee(t *testing.T) {
	t.Parallel()

	permission := &state.Permission{Threshold: 1}
	withFee := func(fee int64, err error) *mock.EconomicsHandlerStub {
		return &mock.EconomicsHandlerStub{
			ComputeSignatureFeeCalled: func(p *state.Permission) (int64, error) {
				assert.Same(t, permission, p)
				return fee, err
			},
		}
	}
	tx := func(bandwidthFee int64) *dt.Transaction {
		return &dt.Transaction{RawData: &dt.Transaction_Raw{BandwidthFee: bandwidthFee}}
	}

	t.Run("no post-quantum signer leaves the cost as it was", func(t *testing.T) {
		t.Parallel()
		cost := &dt.CostResponse{BandwidthFee: 100}
		require.NoError(t, mockProcessor(withFee(0, nil)).CheckSignatureFee(tx(100), permission, cost))
		assert.Equal(t, int64(100), cost.BandwidthFee)
	})

	t.Run("paying exactly, the fee joins the computed cost, so it never becomes gas", func(t *testing.T) {
		t.Parallel()
		cost := &dt.CostResponse{BandwidthFee: 100}
		require.NoError(t, mockProcessor(withFee(50, nil)).CheckSignatureFee(tx(150), permission, cost))
		assert.Equal(t, int64(150), cost.BandwidthFee)
	})

	t.Run("paying more is fine", func(t *testing.T) {
		t.Parallel()
		cost := &dt.CostResponse{BandwidthFee: 100}
		require.NoError(t, mockProcessor(withFee(50, nil)).CheckSignatureFee(tx(1000), permission, cost))
		assert.Equal(t, int64(150), cost.BandwidthFee)
	})

	t.Run("paying less is refused", func(t *testing.T) {
		t.Parallel()
		cost := &dt.CostResponse{BandwidthFee: 100}
		err := mockProcessor(withFee(50, nil)).CheckSignatureFee(tx(149), permission, cost)
		assert.ErrorIs(t, err, process.ErrInvalidTransactionFees)
		assert.EqualError(t, err, process.ErrInvalidTransactionFees.Error()+
			": bandwidth fee 149 is below 150, of which 50 pays for post-quantum signatures")
	})

	t.Run("the fee handler's error", func(t *testing.T) {
		t.Parallel()
		expected := errors.New("expected")
		err := mockProcessor(withFee(0, expected)).CheckSignatureFee(tx(100), permission, &dt.CostResponse{})
		assert.ErrorIs(t, err, expected)
	})

	t.Run("a sum that overflows", func(t *testing.T) {
		t.Parallel()
		err := mockProcessor(withFee(math.MaxInt64, nil)).CheckSignatureFee(tx(math.MaxInt64), permission, &dt.CostResponse{BandwidthFee: 1})
		assert.ErrorIs(t, err, common.ErrInt64Overflow)
	})
}
