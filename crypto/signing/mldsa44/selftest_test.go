package mldsa44

import (
	"bytes"
	"crypto/fips140"
	"encoding/hex"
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

			err = selfTest(data, Verify, VerifyProof)
			require.ErrorIs(t, err, ErrSelfTestFailed)
			assert.ErrorIs(t, err, c.cause)
			assert.ErrorContains(t, err, c.names)
			assert.ErrorContains(t, err, "Go Cryptographic Module "+fips140.Version())
		})
	}

	assert.ErrorIs(t, selfTest([]byte(`{"publicKey":"zz"}`), Verify, VerifyProof), ErrSelfTestFailed)
}

// A verifier that accepts what it should refuse fails the self-test, whatever it accepts
func TestSelfTest_FailsWhenABadSignatureIsAccepted(t *testing.T) {
	v := make(map[string][]byte)
	for field, value := range readSelfTestVector(t) {
		decoded, err := hex.DecodeString(value)
		require.NoError(t, err)
		v[field] = decoded
	}
	// lax wraps a verifier so that it also accepts what accepts reports
	lax := func(verify verifier, accepts func(message, signature []byte) bool) verifier {
		return func(publicKey, message, signature []byte) error {
			if accepts(message, signature) {
				return nil
			}
			return verify(publicKey, message, signature)
		}
	}
	anything := func(_, _ []byte) bool { return true }
	altered := func(pinned []byte) func(_, signature []byte) bool {
		return func(_, signature []byte) bool {
			return len(signature) == SignatureSize && !bytes.Equal(signature, v["signature"]) && !bytes.Equal(signature, v["proof"]) &&
				bytes.Equal(signature[:32], pinned[:32])
		}
	}
	exactly := func(want []byte) func(_, signature []byte) bool {
		return func(_, signature []byte) bool { return bytes.Equal(signature, want) }
	}

	cases := map[string]struct {
		verify, verifyProof verifier
		names               string
	}{
		"any transaction signature": {lax(Verify, anything), VerifyProof, "transaction signature"},
		"any proof":                 {Verify, lax(VerifyProof, anything), "proof"},
		"an altered signature":      {lax(Verify, altered(v["signature"])), VerifyProof, "altered transaction signature"},
		"an altered proof":          {Verify, lax(VerifyProof, altered(v["proof"])), "altered proof of possession"},
		"a proof as a signature":    {lax(Verify, exactly(v["proof"])), VerifyProof, "proof of possession as a transaction signature"},
		"a signature as a proof":    {Verify, lax(VerifyProof, exactly(v["signature"])), "transaction signature as a proof of possession"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			err := selfTest(selfTestVector, c.verify, c.verifyProof)
			require.ErrorIs(t, err, ErrSelfTestFailed)
			assert.ErrorIs(t, err, errBadSignatureAccepted)
			assert.ErrorContains(t, err, c.names)
		})
	}
}

func TestModuleHint_BlamesOnlyTheModuleWithoutMLDSA(t *testing.T) {
	assert.Contains(t, moduleHint("v1.0.0"), "has no ML-DSA, rebuild")
	assert.Equal(t, "latest", moduleHint("latest"))
	assert.Equal(t, "v1.26.0", moduleHint("v1.26.0"))
}
