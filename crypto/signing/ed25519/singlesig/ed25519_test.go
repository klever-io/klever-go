package singlesig_test

import (
	"bytes"
	goEd25519 "crypto/ed25519"
	"encoding/hex"
	"testing"

	"github.com/klever-io/klever-go/crypto"
	"github.com/klever-io/klever-go/crypto/mock"
	"github.com/klever-io/klever-go/crypto/signing"
	"github.com/klever-io/klever-go/crypto/signing/ed25519"
	"github.com/klever-io/klever-go/crypto/signing/ed25519/singlesig"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEd25519SignerSign_NilPrivateKeyShoudErr(t *testing.T) {
	message := []byte("message to sign")
	signer := &singlesig.Ed25519Signer{}

	_, err := signer.Sign(nil, message)
	assert.Equal(t, crypto.ErrNilPrivateKey, err)
}

func TestEd25519SignerSign_InvalidPrivateKeyTypeShoudErr(t *testing.T) {
	message := []byte("message to sign")
	signer := &singlesig.Ed25519Signer{}

	scalar := &mock.ScalarMock{
		GetUnderlyingObjStub: func() interface{} {
			return "this is not a byte array"
		},
	}

	privateKey := &mock.PrivateKeyStub{
		ScalarStub: func() crypto.Scalar {
			return scalar
		},
	}

	_, err := signer.Sign(privateKey, message)
	assert.Equal(t, crypto.ErrInvalidPrivateKey, err)
}

func TestEd25519SignerSign_InvalidPrivateKeyLengthShoudErr(t *testing.T) {
	message := []byte("message to sign")
	signer := &singlesig.Ed25519Signer{}

	scalar := &mock.ScalarMock{
		GetUnderlyingObjStub: func() interface{} {
			return goEd25519.PrivateKey("incorrect length")
		},
	}

	privateKey := &mock.PrivateKeyStub{
		ScalarStub: func() crypto.Scalar {
			return scalar
		},
	}

	_, err := signer.Sign(privateKey, message)
	assert.Equal(t, crypto.ErrInvalidPrivateKey, err)
}

func TestEd25519SignerSign_CorrectParamsShouldNotError(t *testing.T) {
	suite := ed25519.NewEd25519()
	keyGenerator := signing.NewKeyGenerator(suite)
	privateKey, _ := keyGenerator.GeneratePair()
	message := []byte("message to sign")
	signer := &singlesig.Ed25519Signer{}
	_, err := signer.Sign(privateKey, message)
	assert.Nil(t, err)
}

func TestEd25519SignerVerify_NilPublicKeyShouldErr(t *testing.T) {
	signer := &singlesig.Ed25519Signer{}

	err := signer.Verify(nil, []byte(""), []byte(""))
	assert.Equal(t, crypto.ErrNilPublicKey, err)
}

func TestEd25519SignerVerify_InvalidPublicKeyTypeShouldErr(t *testing.T) {
	signer := &singlesig.Ed25519Signer{}

	publicKey := &mock.PublicKeyStub{
		PointStub: func() crypto.Point {
			return &mock.PointMock{
				GetUnderlyingObjStub: func() interface{} {
					return "this is not a byte array"
				},
			}
		},
	}

	err := signer.Verify(publicKey, []byte(""), []byte(""))
	assert.Equal(t, crypto.ErrInvalidPublicKey, err)
}

func TestEd25519SignerVerify_InvalidPublicKeyLengthShouldErr(t *testing.T) {
	signer := &singlesig.Ed25519Signer{}

	publicKey := &mock.PublicKeyStub{
		PointStub: func() crypto.Point {
			return &mock.PointMock{
				GetUnderlyingObjStub: func() interface{} {
					return goEd25519.PublicKey("incorrect length")
				},
			}
		},
	}

	err := signer.Verify(publicKey, []byte(""), []byte(""))
	assert.Equal(t, crypto.ErrInvalidPublicKey, err)
}

func TestEd25519SignerVerify_InvalidSigError(t *testing.T) {
	suite := ed25519.NewEd25519()
	keyGenerator := signing.NewKeyGenerator(suite)
	privateKey, publicKey := keyGenerator.GeneratePair()
	message := []byte("message to sign")
	alteredMessage := []byte("message to sign altered")
	signer := &singlesig.Ed25519Signer{}
	sig, _ := signer.Sign(privateKey, message)
	err := signer.Verify(publicKey, alteredMessage, sig)
	assert.Equal(t, crypto.ErrEd25519InvalidSignature, err)
}

func TestEd25519SignerVerify_InvalidSigErrorForDifferentPubKey(t *testing.T) {
	suite := ed25519.NewEd25519()
	keyGenerator := signing.NewKeyGenerator(suite)
	privateKey, _ := keyGenerator.GeneratePair()
	_, publicKey2 := keyGenerator.GeneratePair()
	message := []byte("message to sign")
	alteredMessage := []byte("message to sign altered")
	signer := &singlesig.Ed25519Signer{}
	sig, _ := signer.Sign(privateKey, message)
	err := signer.Verify(publicKey2, alteredMessage, sig)
	assert.Equal(t, crypto.ErrEd25519InvalidSignature, err)
}

func TestEd25519SignerVerify_CorrectSignature(t *testing.T) {
	suite := ed25519.NewEd25519()
	keyGenerator := signing.NewKeyGenerator(suite)
	privateKey, publicKey := keyGenerator.GeneratePair()
	message := []byte("message to sign")
	signer := &singlesig.Ed25519Signer{}
	sig, _ := signer.Sign(privateKey, message)
	err := signer.Verify(publicKey, message, sig)
	assert.Nil(t, err)
}

const (
	knownSeedPublicKey = "ea4a6c63e29c520abef5507b132ec5f9954776aebebe7b92421eea691446d22c"
	knownSeedSignature = "359a315920d9541c3cc2a1dd1839f3e40bf23358a1d93a6ebd8303c0310ceb5025e679222ab016b4d822c5001e787e00c0ceaa6ac3c6e80248a944bd47104f0c"
)

func publicKeyFromHex(t *testing.T, pubHex string) crypto.PublicKey {
	t.Helper()
	pub, err := hex.DecodeString(pubHex)
	require.NoError(t, err)
	publicKey, err := signing.NewKeyGenerator(ed25519.NewEd25519()).PublicKeyFromByteArray(pub)
	require.NoError(t, err)
	return publicKey
}

func TestEd25519SignerSign_KnownSeedGivesTheKnownSignature(t *testing.T) {
	keyGenerator := signing.NewKeyGenerator(ed25519.NewEd25519())
	privateKey, err := keyGenerator.PrivateKeyFromByteArray(bytes.Repeat([]byte{7}, 32))
	require.NoError(t, err)
	pub, err := privateKey.GeneratePublic().ToByteArray()
	require.NoError(t, err)
	signer := &singlesig.Ed25519Signer{}

	sig, err := signer.Sign(privateKey, []byte("hello"))
	require.NoError(t, err)
	assert.Equal(t, knownSeedPublicKey, hex.EncodeToString(pub))
	assert.Equal(t, knownSeedSignature, hex.EncodeToString(sig))
	assert.Nil(t, signer.Verify(publicKeyFromHex(t, knownSeedPublicKey), []byte("hello"), sig))
}

func TestEd25519SignerVerify_NonCanonicalScalarShouldErr(t *testing.T) {
	signer := &singlesig.Ed25519Signer{}
	publicKey := publicKeyFromHex(t, knownSeedPublicKey)

	for name, sigHex := range map[string]string{
		"scalar plus group order": "359a315920d9541c3cc2a1dd1839f3e40bf23358a1d93a6ebd8303c0310ceb5012ba6f7f4413290cafbfbca3fc715d15c0ceaa6ac3c6e80248a944bd47104f1c",
		"scalar high bits set":    "359a315920d9541c3cc2a1dd1839f3e40bf23358a1d93a6ebd8303c0310ceb5025e679222ab016b4d822c5001e787e00c0ceaa6ac3c6e80248a944bd47104fec",
	} {
		sig, err := hex.DecodeString(sigHex)
		require.NoError(t, err)
		assert.Equal(t, crypto.ErrEd25519InvalidSignature, signer.Verify(publicKey, []byte("hello"), sig), name)
	}
}

func TestEd25519SignerVerify_SmallOrderPointsWithZeroScalar(t *testing.T) {
	signer := &singlesig.Ed25519Signer{}
	points := []string{
		"0100000000000000000000000000000000000000000000000000000000000000",
		"ecffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f",
		"0000000000000000000000000000000000000000000000000000000000000080",
		"c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac037a",
		"edffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f",
		"eeffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f",
		"0100000000000000000000000000000000000000000000000000000000000080",
	}
	accepted := map[[2]int]bool{
		{0, 0}: true,
		{1, 0}: true,
		{1, 1}: true,
		{2, 0}: true,
		{4, 1}: true,
		{5, 0}: true,
		{6, 0}: true,
	}

	for a, pointA := range points {
		publicKey := publicKeyFromHex(t, pointA)
		for r, pointR := range points {
			sig := make([]byte, goEd25519.SignatureSize)
			pointRBytes, err := hex.DecodeString(pointR)
			require.NoError(t, err)
			copy(sig, pointRBytes)

			err = signer.Verify(publicKey, []byte("hello"), sig)
			if accepted[[2]int{a, r}] {
				assert.Nil(t, err, "A%d R%d", a, r)
			} else {
				assert.Equal(t, crypto.ErrEd25519InvalidSignature, err, "A%d R%d", a, r)
			}
		}
	}
}
