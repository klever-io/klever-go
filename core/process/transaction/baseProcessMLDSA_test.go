package transaction_test

import (
	"bytes"
	"crypto/mldsa"
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/crypto/signing/mldsa44"
	"github.com/klever-io/klever-go/data/state"
	dt "github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/kapps"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Block processing verifies an ML-DSA-44 signer with the key stored in the sender's data trie
func TestValidatePermission_MLDSA44ReadsTheSendersKey(t *testing.T) {
	t.Parallel()

	private, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), bytes.Repeat([]byte{1}, 32))
	require.NoError(t, err)
	public := private.PublicKey().Bytes()
	id, err := keyid.KeyID(keyid.MLDSA44, public)
	require.NoError(t, err)
	txHash := []byte{1}
	signature, err := private.Sign(nil, txHash, &mldsa.Options{Context: mldsa44.Context})
	require.NoError(t, err)

	sender, err := state.NewUserAccount(bytes.Repeat([]byte{0x0a}, 32))
	require.NoError(t, err)
	require.NoError(t, sender.SaveKeyValue(kapps.PermissionKeyStorageKey(id), public))
	other, err := state.NewUserAccount(bytes.Repeat([]byte{0x0b}, 32))
	require.NoError(t, err)

	permission := &state.Permission{Type: state.Permission_Owner, Threshold: 1, Signers: []*state.Key{
		{Address: id, Weight: 1, Algorithm: uint32(keyid.MLDSA44)},
	}}
	tx := &dt.Transaction{
		RawData:    &dt.Transaction_Raw{Sender: sender.AddressBytes()},
		Signatures: []*dt.TxSignature{{Algorithm: dt.SignatureAlgorithm_SigMLDSA44, KeyId: id, Signature: signature}},
	}

	txProc := mockProcessor(nil)
	txProc.SetForkController(&mock.ForkControllerStub{PQSignaturesV1Value: true})

	signedBy, err := txProc.ValidateSenderPermission(tx, sender, permission, txHash)
	require.NoError(t, err)
	assert.Equal(t, [][]byte{id, []byte("1"), []byte("1")}, signedBy, "key id, weight, algorithm")

	_, err = txProc.ValidateSenderPermission(tx, other, permission, txHash)
	assert.ErrorIs(t, err, common.ErrInvalidSignature, "another account's data trie doesn't hold the key")
}
