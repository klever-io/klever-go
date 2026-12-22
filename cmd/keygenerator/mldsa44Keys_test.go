package main

import (
	"bytes"
	"crypto/mldsa"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/crypto/signing/mldsa44"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const vectorsDir = "../../crypto/signing/keyid/testdata"

func readVectors(t *testing.T, name string, to any) {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(vectorsDir, name))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, to))
}

// saveMLDSA44Keys writes the keys into one mldsa44Key.pem and returns its path and what was printed
func saveMLDSA44Keys(t *testing.T, password string, keys ...mldsa44Key) (string, string) {
	t.Helper()

	dir := t.TempDir()
	t.Chdir(dir)
	var out bytes.Buffer
	require.NoError(t, outputMLDSA44Keys(&out, keys, false, true, password))

	return filepath.Join(dir, "mldsa44Key.pem"), out.String()
}

// The pinned vectors, which wallets and SDKs share: a seed gives their key id and public key, and
// the key loaded back from its PEM signs their proof
func TestMLDSA44Key_MatchesTheSharedVectors(t *testing.T) {
	var keyIDs struct {
		Vectors []struct{ Name, Seed string }
	}
	readVectors(t, "keyid_vectors.json", &keyIDs)
	seeds := make(map[string]string)
	for _, v := range keyIDs.Vectors {
		seeds[v.Name] = v.Seed
	}
	var proofs struct {
		Possession []struct{ KeyIDRow, KeyID, PublicKey, Signature string }
	}
	readVectors(t, "mldsa44_signature_vectors.json", &proofs)
	require.NotEmpty(t, proofs.Possession)

	for _, v := range proofs.Possession {
		t.Run(v.KeyIDRow, func(t *testing.T) {
			seed, err := hex.DecodeString(seeds[v.KeyIDRow])
			require.NoError(t, err)
			private, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), seed)
			require.NoError(t, err)
			k, err := newMLDSA44Key(private)
			require.NoError(t, err)

			pemFile, printed := saveMLDSA44Keys(t, "secret", k)
			assert.Equal(t, fmt.Sprintf("Key id: %s\nPublic key: %s\n", v.KeyID, v.PublicKey), printed)

			loaded, err := loadMLDSA44Key(pemFile, 0, "secret")
			require.NoError(t, err)
			assert.Equal(t, v.KeyID, hex.EncodeToString(loaded.id))
			assert.Equal(t, v.PublicKey, hex.EncodeToString(loaded.private.PublicKey().Bytes()))
			proof, err := loaded.proof()
			require.NoError(t, err)
			assert.Equal(t, v.Signature, hex.EncodeToString(proof))
		})
	}
}

func TestMLDSA44Key_AFreshKeysProofIsNotATransactionSignature(t *testing.T) {
	keys, err := generateMLDSA44Keys(2)
	require.NoError(t, err)
	require.Len(t, keys, 2)
	assert.NotEqual(t, keys[0].id, keys[1].id)

	proof, err := keys[0].proof()
	require.NoError(t, err)
	message, err := keyid.PossessionMessage(keys[0].id)
	require.NoError(t, err)
	publicKey := keys[0].private.PublicKey().Bytes()
	assert.NoError(t, mldsa44.VerifyProof(publicKey, message, proof))
	assert.ErrorIs(t, mldsa44.Verify(publicKey, message, proof), mldsa44.ErrInvalidSignature)
}

func TestMLDSA44Key_ThePEMHoldsTheSeedEncrypted(t *testing.T) {
	keys, err := generateMLDSA44Keys(1)
	require.NoError(t, err)
	seed := hex.EncodeToString(keys[0].private.Bytes())

	pemFile, printed := saveMLDSA44Keys(t, "secret", keys...)
	assert.NotContains(t, printed, seed)
	content, err := os.ReadFile(pemFile)
	require.NoError(t, err)
	assert.Contains(t, string(content), "PRIVATE KEY for "+hex.EncodeToString(keys[0].id))
	info, err := os.Stat(pemFile)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0600), info.Mode().Perm())

	_, err = loadMLDSA44Key(pemFile, 0, "")
	assert.ErrorContains(t, err, "must provide password")
	_, err = loadMLDSA44Key(pemFile, 0, "wrong")
	assert.Error(t, err)
}

func TestLoadMLDSA44Key_UsesTheRequestedIndex(t *testing.T) {
	keys, err := generateMLDSA44Keys(2)
	require.NoError(t, err)
	pemFile, _ := saveMLDSA44Keys(t, "", keys...)

	for i, k := range keys {
		loaded, err := loadMLDSA44Key(pemFile, i, "")
		require.NoError(t, err)
		assert.Equal(t, k.id, loaded.id)
	}
	_, err = loadMLDSA44Key(pemFile, 2, "")
	assert.Error(t, err)
}

func TestLoadMLDSA44Key_RefusesAnotherKindOfFile(t *testing.T) {
	keys, err := generateMLDSA44Keys(2)
	require.NoError(t, err)
	id, seed := hex.EncodeToString(keys[0].id), hex.EncodeToString(keys[0].private.Bytes())
	_, walletKeys, err := generateKeys(walletType, 1)
	require.NoError(t, err)
	wallet := walletPubKeyConverter.Encode(walletKeys[0].pkBytes)

	cases := map[string]struct{ label, body, want string }{
		"a wallet key":         {wallet, hex.EncodeToString(walletKeys[0].skBytes), "is not an ML-DSA-44 key file"},
		"a key that isn't hex": {id, "zz" + seed[2:], "holds a secret key that is not hex"},
		"a short seed":         {id, seed[2:], "31 bytes, want a 32-byte seed"},
		"another key's id":     {hex.EncodeToString(keys[1].id), seed, "does not match its private key"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			content := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY for " + c.label, Bytes: []byte(c.body)})
			pemFile := filepath.Join(t.TempDir(), "key.pem")
			require.NoError(t, os.WriteFile(pemFile, content, 0600))

			_, err := loadMLDSA44Key(pemFile, 0, "")
			require.ErrorContains(t, err, c.want)
			assert.NotContains(t, err.Error(), c.body, "the error must not carry the private key")
		})
	}
}

func TestGenerateMLDSA44Keys_InvalidCount(t *testing.T) {
	_, err := generateMLDSA44Keys(0)
	assert.Error(t, err)
}
