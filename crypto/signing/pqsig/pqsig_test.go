package pqsig_test

import (
	"crypto/mldsa"
	"testing"

	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/crypto/signing/mldsa44"
	"github.com/klever-io/klever-go/crypto/signing/pqsig"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSupported(t *testing.T) {
	t.Parallel()

	assert.True(t, pqsig.Supported(keyid.MLDSA44))
	for _, alg := range []keyid.Algorithm{keyid.Ed25519, keyid.MLDSA65, keyid.FNDSA512, keyid.Algorithm(99)} {
		assert.False(t, pqsig.Supported(alg), alg.String())
	}
}

func TestVerify(t *testing.T) {
	t.Parallel()

	key, err := mldsa.GenerateKey(mldsa.MLDSA44())
	require.NoError(t, err)
	message := []byte("a 32-byte message stands in here")
	signature, err := key.Sign(nil, message, &mldsa.Options{Context: mldsa44.Context})
	require.NoError(t, err)
	public := key.PublicKey().Bytes()

	assert.NoError(t, pqsig.Verify(keyid.MLDSA44, public, message, signature))
	assert.ErrorIs(t, pqsig.Verify(keyid.MLDSA44, public, []byte("another message"), signature), mldsa44.ErrInvalidSignature)
	assert.ErrorIs(t, pqsig.Verify(keyid.Ed25519, public, message, signature), pqsig.ErrUnsupportedAlgorithm)
	assert.ErrorIs(t, pqsig.Verify(keyid.MLDSA65, public, message, signature), pqsig.ErrUnsupportedAlgorithm)
}

func TestVerifyProof(t *testing.T) {
	t.Parallel()

	key, err := mldsa.GenerateKey(mldsa.MLDSA44())
	require.NoError(t, err)
	message := []byte("a 32-byte message stands in here")
	proof, err := key.Sign(nil, message, &mldsa.Options{Context: mldsa44.ProofContext})
	require.NoError(t, err)
	txSignature, err := key.Sign(nil, message, &mldsa.Options{Context: mldsa44.Context})
	require.NoError(t, err)
	public := key.PublicKey().Bytes()

	assert.NoError(t, pqsig.VerifyProof(keyid.MLDSA44, public, message, proof))
	assert.ErrorIs(t, pqsig.VerifyProof(keyid.MLDSA44, public, message, txSignature), mldsa44.ErrInvalidSignature,
		"a transaction signature is not a proof")
	assert.ErrorIs(t, pqsig.Verify(keyid.MLDSA44, public, message, proof), mldsa44.ErrInvalidSignature,
		"a proof is not a transaction signature")
	assert.ErrorIs(t, pqsig.VerifyProof(keyid.MLDSA65, public, message, proof), pqsig.ErrUnsupportedAlgorithm)
}
