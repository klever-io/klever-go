package disabled

import (
	"testing"

	"github.com/klever-io/klever-go/data/state"
	"github.com/stretchr/testify/require"
)

// Outside block processing there is no price to read, so no signature is charged
func TestFeeHandler_ComputeSignatureFeeIsZero(t *testing.T) {
	t.Parallel()

	fh := &FeeHandler{}
	permission := &state.Permission{Threshold: 1}

	fee, err := fh.ComputeSignatureFee(permission)
	require.NoError(t, err)
	require.Zero(t, fee)

	fee, err = fh.MaxSignatureFee()
	require.NoError(t, err)
	require.Zero(t, fee)
}
