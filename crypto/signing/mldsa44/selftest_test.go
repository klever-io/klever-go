package mldsa44

import (
	"crypto/fips140"
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSelfTest(t *testing.T) {
	require.NoError(t, SelfTest())
}

func readSelfTestVector(t *testing.T) map[string]string {
	t.Helper()

	vector := make(map[string]string)
	require.NoError(t, json.Unmarshal(selfTestVector, &vector))
	return vector
}

// The embedded copy must stay the rows the shared vectors pin
func TestSelfTest_VectorIsTheSharedOne(t *testing.T) {
	data, err := os.ReadFile("../keyid/testdata/mldsa44_signature_vectors.json")
	require.NoError(t, err)
	type row struct{ PublicKey, Message, Signature string }
	var shared struct{ Valid, Possession []row }
	require.NoError(t, json.Unmarshal(data, &shared))

	v := readSelfTestVector(t)
	assert.Equal(t, shared.Valid[0], row{v["publicKey"], v["message"], v["signature"]})
	assert.Equal(t, shared.Possession[0], row{v["publicKey"], v["possessionMessage"], v["proof"]})
}

func TestSelfTest_FailsWhenAVectorDoesNotVerify(t *testing.T) {
	signature := []byte(readSelfTestVector(t)["signature"])
	signature[0] ^= 1 // still a hex digit
	cases := map[string]struct {
		field, value string
		cause        error
		names        string
	}{
		"key":       {"publicKey", "00", ErrInvalidPublicKey, "pinned transaction signature"},
		"signature": {"signature", string(signature), ErrInvalidSignature, "pinned transaction signature"},
		"proof":     {"possessionMessage", "00", ErrInvalidSignature, "pinned proof of possession"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			v := readSelfTestVector(t)
			v[c.field] = c.value
			data, err := json.Marshal(v)
			require.NoError(t, err)

			err = selfTest(data)
			require.ErrorIs(t, err, ErrSelfTestFailed)
			assert.ErrorIs(t, err, c.cause)
			assert.ErrorContains(t, err, c.names)
			assert.ErrorContains(t, err, "Go Cryptographic Module "+fips140.Version())
		})
	}

	assert.ErrorIs(t, selfTest([]byte(`{"publicKey":"zz"}`)), ErrSelfTestFailed)
}

func TestModuleHint_BlamesOnlyTheModuleWithoutMLDSA(t *testing.T) {
	assert.Contains(t, moduleHint("v1.0.0"), "has no ML-DSA, rebuild")
	assert.Equal(t, "latest", moduleHint("latest"))
	assert.Equal(t, "v1.26.0", moduleHint("v1.26.0"))
}
