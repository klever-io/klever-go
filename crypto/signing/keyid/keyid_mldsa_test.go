//go:build go1.27

package keyid_test

import (
	"crypto/mldsa"
	"encoding/hex"
	"testing"

	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestKeyID_MLDSASeedsMatchVectors checks that each ML-DSA seed in the shared
// vectors generates the listed public key with the standard library. It runs
// once the toolchain is on Go 1.27 (KLC-2656).
func TestKeyID_MLDSASeedsMatchVectors(t *testing.T) {
	t.Parallel()

	params := map[keyid.Algorithm]mldsa.Parameters{
		keyid.MLDSA44: mldsa.MLDSA44(),
		keyid.MLDSA65: mldsa.MLDSA65(),
		keyid.MLDSA87: mldsa.MLDSA87(),
	}

	checked := 0
	for _, v := range loadVectors(t).Vectors {
		p, ok := params[keyid.Algorithm(v.Algorithm)]
		if !ok {
			continue
		}
		require.NotEmpty(t, v.Seed, v.Name)

		sk, err := mldsa.NewPrivateKey(p, mustHex(t, v.Seed))
		require.NoError(t, err, v.Name)
		assert.Equal(t, v.PublicKey, hex.EncodeToString(sk.PublicKey().Bytes()), v.Name)

		size, _ := keyid.Algorithm(v.Algorithm).PublicKeySize()
		assert.Equal(t, p.PublicKeySize(), size, v.Name)
		checked++
	}
	assert.GreaterOrEqual(t, checked, 3)
}
