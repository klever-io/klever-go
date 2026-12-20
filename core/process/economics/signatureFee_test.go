package economics

import (
	"bytes"
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/kapps"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func pqPermission(threshold int64, algorithms ...keyid.Algorithm) *state.Permission {
	permission := &state.Permission{Threshold: threshold}
	for i, alg := range algorithms {
		permission.Signers = append(permission.Signers, &state.Key{
			Address: bytes.Repeat([]byte{byte(i + 1)}, keyid.Size), Weight: 1, Algorithm: uint32(alg),
		})
	}
	return permission
}

func withSignaturePrice(price string) *EconomicsData {
	ed := newMockEconomicsData()
	ed.proposalController.Set(createProposalController(map[int32]*kapps.Parameter{
		int32(kapps.EnumParameter_FeePerPQSignature): {Type: kapps.EnumType_Int64, Value: []byte(price)},
	}))
	return ed
}

func TestComputeSignatureFee(t *testing.T) {
	t.Parallel()

	t.Run("a permission with ed25519 signers only pays nothing, without reading the price", func(t *testing.T) {
		t.Parallel()
		ed := &EconomicsData{}
		fee, err := ed.ComputeSignatureFee(pqPermission(1, keyid.Ed25519, keyid.Ed25519))
		require.NoError(t, err)
		assert.Zero(t, fee)
	})

	t.Run("the price for each post-quantum signature the permission can need", func(t *testing.T) {
		t.Parallel()
		ed := withSignaturePrice("1000000")

		fee, err := ed.ComputeSignatureFee(pqPermission(2, keyid.Ed25519, keyid.MLDSA44))
		require.NoError(t, err)
		assert.Equal(t, int64(1_000_000), fee, "hybrid, threshold 2: one ML-DSA signature")

		fee, err = ed.ComputeSignatureFee(pqPermission(2, keyid.MLDSA44, keyid.MLDSA44, keyid.MLDSA44))
		require.NoError(t, err)
		assert.Equal(t, int64(2_000_000), fee, "2-of-3 ML-DSA")
	})

	t.Run("no price before the fork, or a price of 0, is no fee", func(t *testing.T) {
		t.Parallel()
		fee, err := newMockEconomicsData().ComputeSignatureFee(pqPermission(1, keyid.MLDSA44))
		require.NoError(t, err)
		assert.Zero(t, fee)

		fee, err = withSignaturePrice("0").ComputeSignatureFee(pqPermission(1, keyid.MLDSA44))
		require.NoError(t, err)
		assert.Zero(t, fee)
	})

	t.Run("a post-quantum signer before the proposal controller is wired in", func(t *testing.T) {
		t.Parallel()
		_, err := (&EconomicsData{}).ComputeSignatureFee(pqPermission(1, keyid.MLDSA44))
		assert.ErrorIs(t, err, process.ErrProposalNotInitialized)
	})

	t.Run("a price whose product overflows", func(t *testing.T) {
		t.Parallel()
		ed := withSignaturePrice("4611686018427387904") // 1 << 62, beyond the governance bound
		_, err := ed.ComputeSignatureFee(pqPermission(2, keyid.MLDSA44, keyid.MLDSA44))
		assert.ErrorIs(t, err, common.ErrInt64Overflow)
	})
}

// The most any tx can pay for its signatures: the price for each of core.MaxPermissionSigners
func TestMaxSignatureFee(t *testing.T) {
	t.Parallel()

	fee, err := withSignaturePrice("1000000").MaxSignatureFee()
	require.NoError(t, err)
	assert.Equal(t, int64(10_000_000), fee)

	fee, err = newMockEconomicsData().MaxSignatureFee()
	require.NoError(t, err)
	assert.Zero(t, fee, "no price before the fork")

	_, err = (&EconomicsData{}).MaxSignatureFee()
	assert.ErrorIs(t, err, process.ErrProposalNotInitialized)
}
