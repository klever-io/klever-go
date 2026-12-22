package process_test

import (
	"bytes"
	"testing"

	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// KLC-3237: the layout is stored on chain, so it is spelled out here item by item.
func TestParseSignedBy(t *testing.T) {
	t.Parallel()

	first, second := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	// 32 ASCII digits: an address that would also parse as a number
	digits := bytes.Repeat([]byte{'1'}, 32)
	ed25519, mldsa44 := uint32(keyid.Ed25519), uint32(keyid.MLDSA44)

	valid := map[string]struct {
		data [][]byte
		want []process.SignedBySigner
	}{
		"no signer": {nil, []process.SignedBySigner{}},
		"ed25519 signers, as before the fork": {
			[][]byte{first, []byte("2"), second, []byte("1")},
			[]process.SignedBySigner{{Address: first, Weight: 2, Algorithm: ed25519}, {Address: second, Weight: 1, Algorithm: ed25519}},
		},
		"hybrid, ed25519 first": {
			[][]byte{first, []byte("1"), second, []byte("3"), []byte("1")},
			[]process.SignedBySigner{{Address: first, Weight: 1, Algorithm: ed25519}, {Address: second, Weight: 3, Algorithm: mldsa44}},
		},
		"hybrid, ML-DSA-44 first": {
			[][]byte{second, []byte("3"), []byte("1"), digits, []byte("1")},
			[]process.SignedBySigner{{Address: second, Weight: 3, Algorithm: mldsa44}, {Address: digits, Weight: 1, Algorithm: ed25519}},
		},
		"two ML-DSA-44 signers": { // six items, as three ed25519 signers would be
			[][]byte{first, []byte("1"), []byte("1"), second, []byte("1"), []byte("1")},
			[]process.SignedBySigner{{Address: first, Weight: 1, Algorithm: mldsa44}, {Address: second, Weight: 1, Algorithm: mldsa44}},
		},
		"the longest weight and algorithm": {
			[][]byte{first, []byte("9223372036854775807"), []byte("4294967295")},
			[]process.SignedBySigner{{Address: first, Weight: 9223372036854775807, Algorithm: 4294967295}},
		},
	}
	for name, c := range valid {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			signers, err := process.ParseSignedBy(c.data)
			require.NoError(t, err)
			assert.Equal(t, c.want, signers)
		})
	}

	invalid := map[string][][]byte{
		"an address without a weight": {first},
		"a short address":             {first[:31], []byte("1")},
		"a weight that is no number":  {first, []byte("x")},
		"an algorithm that is none":   {first, []byte("1"), []byte("x")},
		"an item after the algorithm": {first, []byte("1"), []byte("1"), []byte("1")},
		"a signed weight":             {first, []byte("+1")},
		"a padded weight":             {first, []byte("01")},
		"a padded algorithm":          {first, []byte("1"), []byte("01")},
		"an explicit ed25519":         {first, []byte("1"), []byte("0")},
	}
	for name, data := range invalid {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := process.ParseSignedBy(data)
			assert.ErrorIs(t, err, process.ErrInvalidSignedBy)
		})
	}
}
