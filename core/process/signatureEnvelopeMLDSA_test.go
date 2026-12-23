package process_test

import (
	"crypto/mldsa"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/crypto/signing"
	"github.com/klever-io/klever-go/crypto/signing/ed25519"
	"github.com/klever-io/klever-go/crypto/signing/ed25519/singlesig"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/crypto/signing/mldsa44"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/kapps"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// storedKeys is an account data trie holding permission public keys
type storedKeys map[string][]byte

func (s storedKeys) RetrieveValue(key []byte) ([]byte, error) {
	return s[string(key)], nil
}

func (s storedKeys) store(id, publicKey []byte) storedKeys {
	s[string(kapps.PermissionKeyStorageKey(id))] = publicKey
	return s
}

type failingKeys struct{}

var errTrieRead = errors.New("trie read failed")

func (failingKeys) RetrieveValue([]byte) ([]byte, error) { return nil, errTrieRead }

// signatureVector is a row of the shared ML-DSA-44 signature vectors
type signatureVector struct {
	Name      string `json:"name"`
	PublicKey string `json:"publicKey"`
	Message   string `json:"message"`
	Signature string `json:"signature"`
}

func loadSignatureVectors(t *testing.T) (valid, invalid []signatureVector) {
	t.Helper()
	raw, err := os.ReadFile("../../crypto/signing/keyid/testdata/mldsa44_signature_vectors.json")
	require.NoError(t, err)
	var file struct {
		Valid      []signatureVector `json:"valid"`
		Randomized []signatureVector `json:"randomized"`
		Invalid    []signatureVector `json:"invalid"`
	}
	require.NoError(t, json.Unmarshal(raw, &file))
	require.NotEmpty(t, file.Invalid)
	return append(file.Valid, file.Randomized...), file.Invalid
}

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	require.NoError(t, err)
	return b
}

func mldsaPermission(threshold int64, signers ...*state.Key) *state.Permission {
	return &state.Permission{Type: state.Permission_Owner, Threshold: threshold, Signers: signers}
}

func mldsaSigner(id []byte) *state.Key {
	return &state.Key{Address: id, Weight: 1, Algorithm: uint32(keyid.MLDSA44)}
}

func mldsaEntry(id, signature []byte) *transaction.TxSignature {
	return &transaction.TxSignature{Algorithm: transaction.SignatureAlgorithm_SigMLDSA44, KeyId: id, Signature: signature}
}

// verifyVector verifies a vector row through the envelope, with its public key stored for its id
func verifyVector(t *testing.T, row signatureVector) (weight int64, err error) {
	t.Helper()
	publicKey := unhex(t, row.PublicKey)
	id, err := keyid.KeyID(keyid.MLDSA44, publicKey)
	if err != nil {
		id = make([]byte, keyid.Size) // a key of the wrong size has no id: store it under any
	}
	_, weight, err = process.VerifyPermissionEnvelope(nil, nil, storedKeys{}.store(id, publicKey),
		mldsaPermission(1, mldsaSigner(id)), []*transaction.TxSignature{mldsaEntry(id, unhex(t, row.Signature))}, unhex(t, row.Message), forksOn)
	return weight, err
}

func TestVerifyPermissionEnvelope_MLDSA44Vectors(t *testing.T) {
	t.Parallel()

	valid, invalid := loadSignatureVectors(t)
	for _, row := range valid {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			weight, err := verifyVector(t, row)
			require.NoError(t, err)
			assert.Equal(t, int64(1), weight)
		})
	}
	for _, row := range invalid {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			_, err := verifyVector(t, row)
			if len(unhex(t, row.Signature)) != mldsa44.SignatureSize {
				assert.ErrorIs(t, err, common.ErrInvalidSignatureLength, "the structure check refuses it first")
				return
			}
			assert.Equal(t, common.ErrInvalidSignature, err, "every refusal reads the same in a receipt")
		})
	}
}

// mldsaTestKey is an ML-DSA-44 key with its key id
type mldsaTestKey struct {
	private *mldsa.PrivateKey
	public  []byte
	id      []byte
}

func newMLDSATestKey(t *testing.T, seedByte byte) mldsaTestKey {
	t.Helper()
	seed := make([]byte, 32)
	for i := range seed {
		seed[i] = seedByte
	}
	private, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), seed)
	require.NoError(t, err)
	public := private.PublicKey().Bytes()
	id, err := keyid.KeyID(keyid.MLDSA44, public)
	require.NoError(t, err)
	return mldsaTestKey{private: private, public: public, id: id}
}

func (k mldsaTestKey) sign(t *testing.T, message []byte) []byte {
	t.Helper()
	signature, err := k.private.Sign(nil, message, &mldsa.Options{Context: mldsa44.Context})
	require.NoError(t, err)
	return signature
}

func TestVerifyPermissionEnvelope_MLDSA44StoredKey(t *testing.T) {
	t.Parallel()

	key, other := newMLDSATestKey(t, 1), newMLDSATestKey(t, 2)
	txHash := []byte("tx hash")
	entries := []*transaction.TxSignature{mldsaEntry(key.id, key.sign(t, txHash))}
	permission := mldsaPermission(1, mldsaSigner(key.id))
	short := key.public[:len(key.public)-1]

	cases := map[string]process.PermissionKeyReader{
		"no reader":                     nil,
		"no key stored":                 storedKeys{},
		"the read fails":                failingKeys{},
		"another key stored for the id": storedKeys{}.store(key.id, other.public),
		"a short key stored":            storedKeys{}.store(key.id, short),
	}
	for name, keys := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, _, err := process.VerifyPermissionEnvelope(nil, nil, keys, permission, entries, txHash, forksOn)
			assert.Equal(t, common.ErrInvalidSignature, err)
		})
	}

	t.Run("the stored key", func(t *testing.T) {
		t.Parallel()
		signedBy, weight, err := process.VerifyPermissionEnvelope(nil, nil, storedKeys{}.store(key.id, key.public), permission, entries, txHash, forksOn)
		require.NoError(t, err)
		assert.Equal(t, int64(1), weight)
		assert.Equal(t, [][]byte{key.id, []byte("1"), []byte("1")}, signedBy, "key id, weight, algorithm")
	})

	// only the key id check refuses this one: the signature is valid for the stored key
	t.Run("another key stored for the id, signing with it", func(t *testing.T) {
		t.Parallel()
		signedByOther := []*transaction.TxSignature{mldsaEntry(key.id, other.sign(t, txHash))}
		_, _, err := process.VerifyPermissionEnvelope(nil, nil, storedKeys{}.store(key.id, other.public), permission, signedByOther, txHash, forksOn)
		assert.Equal(t, common.ErrInvalidSignature, err)
	})

	t.Run("an ed25519 entry for the ML-DSA signer", func(t *testing.T) {
		t.Parallel()
		wrong := []*transaction.TxSignature{{KeyId: key.id, Signature: make([]byte, 64)}}
		_, _, err := process.VerifyPermissionEnvelope(nil, nil, storedKeys{}.store(key.id, key.public), permission, wrong, txHash, forksOn)
		assert.Equal(t, common.ErrInvalidSignature, err, "a signer is found by key id and algorithm")
	})
}

// A hybrid owner: the account's ed25519 key and an ML-DSA-44 key, both required
func TestVerifyPermissionEnvelope_Hybrid(t *testing.T) {
	t.Parallel()

	keyGen := signing.NewKeyGenerator(ed25519.NewEd25519())
	edPrivate, edPublic := keyGen.GeneratePair()
	edAddress, err := edPublic.ToByteArray()
	require.NoError(t, err)
	edSigner := &singlesig.Ed25519Signer{}

	key := newMLDSATestKey(t, 1)
	keys := storedKeys{}.store(key.id, key.public)
	txHash := []byte("tx hash")
	edSignature, err := edSigner.Sign(edPrivate, txHash)
	require.NoError(t, err)

	permission := mldsaPermission(2, &state.Key{Address: edAddress, Weight: 1}, mldsaSigner(key.id))
	both := []*transaction.TxSignature{
		mldsaEntry(key.id, key.sign(t, txHash)),
		{KeyId: edAddress, Signature: edSignature},
	}

	_, weight, err := process.VerifyPermissionEnvelope(keyGen, edSigner, keys, permission, both, txHash, forksOn)
	require.NoError(t, err)
	assert.Equal(t, int64(2), weight)
	require.NoError(t, process.CheckPermissionThreshold(permission, weight))

	_, weight, err = process.VerifyPermissionEnvelope(keyGen, edSigner, keys, permission, both[1:], txHash, forksOn)
	require.NoError(t, err)
	assert.ErrorIs(t, process.CheckPermissionThreshold(permission, weight), common.ErrSignatureThreshold,
		"the ed25519 key alone no longer moves funds")

	_, weight, err = process.VerifyPermissionEnvelope(keyGen, edSigner, keys, permission, both[:1], txHash, forksOn)
	require.NoError(t, err)
	assert.Equal(t, int64(1), weight)
	assert.ErrorIs(t, process.CheckPermissionThreshold(permission, weight), common.ErrSignatureThreshold,
		"the ML-DSA-44 key alone does not either")
}

// Ten ML-DSA-44 signers, the most a permission holds, fit an envelope: about 24 KB, which the
// transaction size check leaves out and a 256 KB bulk carries
func TestCheckSignatureEnvelope_TenMLDSA44Signatures(t *testing.T) {
	t.Parallel()

	envelope := make([]*transaction.TxSignature, 0, 10)
	for i := byte(0); i < 10; i++ {
		id := make([]byte, keyid.Size)
		id[0] = i
		envelope = append(envelope, mldsaEntry(id, make([]byte, mldsa44.SignatureSize)))
	}
	require.NoError(t, process.CheckSignatureEnvelope(envelope, forksOn))

	envelope[9].Signature = envelope[9].Signature[1:]
	assert.ErrorIs(t, process.CheckSignatureEnvelope(envelope, forksOn), common.ErrInvalidSignatureLength)
}
