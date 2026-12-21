package mldsa44_test

import (
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/crypto/signing/mldsa44"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const vectorsPath = "../keyid/testdata/mldsa44_signature_vectors.json"

// vectorFileSHA256 pins the shared vector file: its rows are append-only once published, and
// the generator test keeps the randomized row as it finds it. After regenerating the file on
// purpose, run the CIRCL checks (cd cmd/sigbench && go test -run MLDSA44Vectors .) and update
// this value in the same change.
const vectorFileSHA256 = "fd984d24f7a4d85fe7d37793162151bde8f114759c95f63024474162e79c4270"

func TestVerify_VectorFileIsPinned(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile(vectorsPath)
	require.NoError(t, err)
	sum := sha256.Sum256(data)
	assert.Equal(t, vectorFileSHA256, hex.EncodeToString(sum[:]),
		"mldsa44_signature_vectors.json changed: regenerate it with cmd/mldsavectors, run the CIRCL check "+
			"in cmd/sigbench and update vectorFileSHA256 together")
}

type vector struct {
	Name      string `json:"name"`
	KeyID     string `json:"keyId"`
	PublicKey string `json:"publicKey"`
	Message   string `json:"message"`
	Signature string `json:"signature"`
	Error     string `json:"error"`
}

type vectorFile struct {
	Algorithm    uint32   `json:"algorithm"`
	Context      string   `json:"context"`
	Valid        []vector `json:"valid"`
	Randomized   []vector `json:"randomized"`
	Invalid      []vector `json:"invalid"`
	Possession   []vector `json:"possession"`
	ProofContext string   `json:"possessionContext"`
	BadProofs    []vector `json:"possessionInvalid"`
}

func loadVectors(t *testing.T) vectorFile {
	t.Helper()

	data, err := os.ReadFile(vectorsPath)
	require.NoError(t, err)
	var f vectorFile
	require.NoError(t, json.Unmarshal(data, &f))
	return f
}

func decode(t *testing.T, s string) []byte {
	t.Helper()

	b, err := hex.DecodeString(s)
	require.NoError(t, err)
	return b
}

func TestSizes_MatchTheStandardLibraryAndTheKeyIDRegistry(t *testing.T) {
	t.Parallel()

	assert.Equal(t, mldsa.MLDSA44().PublicKeySize(), mldsa44.PublicKeySize)
	assert.Equal(t, mldsa.MLDSA44().SignatureSize(), mldsa44.SignatureSize)

	size, ok := keyid.MLDSA44.PublicKeySize()
	require.True(t, ok)
	assert.Equal(t, size, mldsa44.PublicKeySize)
}

func TestVerify_SharedVectors(t *testing.T) {
	t.Parallel()

	f := loadVectors(t)
	require.Equal(t, uint32(keyid.MLDSA44), f.Algorithm)
	require.Equal(t, mldsa44.Context, f.Context)
	require.NotEmpty(t, f.Valid)
	require.NotEmpty(t, f.Randomized)
	require.NotEmpty(t, f.Invalid)

	for _, v := range append(append([]vector{}, f.Valid...), f.Randomized...) {
		t.Run(v.Name, func(t *testing.T) {
			t.Parallel()
			assert.NoError(t, mldsa44.Verify(decode(t, v.PublicKey), decode(t, v.Message), decode(t, v.Signature)))
		})
	}

	wantErr := map[string]error{
		"invalid_signature":  mldsa44.ErrInvalidSignature,
		"invalid_public_key": mldsa44.ErrInvalidPublicKey,
	}
	for _, v := range f.Invalid {
		t.Run(v.Name, func(t *testing.T) {
			t.Parallel()
			want, ok := wantErr[v.Error]
			require.True(t, ok, "unknown error class %q", v.Error)
			assert.ErrorIs(t, mldsa44.Verify(decode(t, v.PublicKey), decode(t, v.Message), decode(t, v.Signature)), want)
		})
	}
}

func TestVerify_FreshKey(t *testing.T) {
	t.Parallel()

	key, err := mldsa.GenerateKey(mldsa.MLDSA44())
	require.NoError(t, err)
	publicKey := key.PublicKey().Bytes()
	txHash := make([]byte, 32)

	signature, err := key.Sign(nil, txHash, &mldsa.Options{Context: mldsa44.Context})
	require.NoError(t, err)
	assert.NoError(t, mldsa44.Verify(publicKey, txHash, signature))

	t.Run("without the context", func(t *testing.T) {
		t.Parallel()
		withoutContext, err := key.Sign(nil, txHash, nil)
		require.NoError(t, err)
		assert.ErrorIs(t, mldsa44.Verify(publicKey, txHash, withoutContext), mldsa44.ErrInvalidSignature)
	})
	t.Run("another message", func(t *testing.T) {
		t.Parallel()
		assert.ErrorIs(t, mldsa44.Verify(publicKey, []byte("another hash"), signature), mldsa44.ErrInvalidSignature)
	})
	t.Run("no public key", func(t *testing.T) {
		t.Parallel()
		assert.ErrorIs(t, mldsa44.Verify(nil, txHash, signature), mldsa44.ErrInvalidPublicKey)
	})
	t.Run("no signature", func(t *testing.T) {
		t.Parallel()
		assert.ErrorIs(t, mldsa44.Verify(publicKey, txHash, nil), mldsa44.ErrInvalidSignature)
	})
}

func ExampleVerify() {
	key, _ := mldsa.NewPrivateKey(mldsa.MLDSA44(), make([]byte, mldsa.PrivateKeySize))
	txHash := make([]byte, 32)

	// wallets sign the transaction hash as is, with the context string
	signature, _ := key.SignDeterministic(txHash, &mldsa.Options{Context: mldsa44.Context})

	fmt.Println(mldsa44.Verify(key.PublicKey().Bytes(), txHash, signature))
	// Output: <nil>
}

// TestVerify_PossessionVectors checks the proof rows against the key id and possession message
// functions, so an SDK that passes them builds AccKey.proof the way registration checks it.
func TestVerify_PossessionVectors(t *testing.T) {
	t.Parallel()

	f := loadVectors(t)
	require.NotEmpty(t, f.Possession)
	require.NotEmpty(t, f.BadProofs)
	require.Equal(t, mldsa44.ProofContext, f.ProofContext)

	for _, v := range f.Possession {
		t.Run(v.Name, func(t *testing.T) {
			t.Parallel()
			public := decode(t, v.PublicKey)
			id, err := keyid.KeyID(keyid.MLDSA44, public)
			require.NoError(t, err)
			assert.Equal(t, v.KeyID, hex.EncodeToString(id))
			message, err := keyid.PossessionMessage(id)
			require.NoError(t, err)
			assert.Equal(t, v.Message, hex.EncodeToString(message))
			assert.NoError(t, mldsa44.VerifyProof(public, message, decode(t, v.Signature)))
			assert.ErrorIs(t, mldsa44.Verify(public, message, decode(t, v.Signature)), mldsa44.ErrInvalidSignature,
				"a proof is never a transaction signature")
		})
	}
	for _, v := range f.BadProofs {
		t.Run(v.Name, func(t *testing.T) {
			t.Parallel()
			message, err := keyid.PossessionMessage(decode(t, v.KeyID))
			require.NoError(t, err)
			assert.Equal(t, v.Message, hex.EncodeToString(message))
			assert.ErrorIs(t, mldsa44.VerifyProof(decode(t, v.PublicKey), message, decode(t, v.Signature)), mldsa44.ErrInvalidSignature)
		})
	}
}

// TestVerify_TheProofAndTransactionContextsDoNotMix checks that a signature made under one
// context never verifies under the other, whatever the signed bytes
func TestVerify_TheProofAndTransactionContextsDoNotMix(t *testing.T) {
	t.Parallel()

	key, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), make([]byte, 32))
	require.NoError(t, err)
	public := key.PublicKey().Bytes()
	message := make([]byte, 32)

	txSignature, err := key.SignDeterministic(message, &mldsa.Options{Context: mldsa44.Context})
	require.NoError(t, err)
	proof, err := key.SignDeterministic(message, &mldsa.Options{Context: mldsa44.ProofContext})
	require.NoError(t, err)

	assert.NoError(t, mldsa44.Verify(public, message, txSignature))
	assert.NoError(t, mldsa44.VerifyProof(public, message, proof))
	assert.ErrorIs(t, mldsa44.Verify(public, message, proof), mldsa44.ErrInvalidSignature)
	assert.ErrorIs(t, mldsa44.VerifyProof(public, message, txSignature), mldsa44.ErrInvalidSignature)
	assert.NotEqual(t, mldsa44.Context, mldsa44.ProofContext)
}
