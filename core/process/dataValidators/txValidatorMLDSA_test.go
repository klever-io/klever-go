package dataValidators_test

import (
	"bytes"
	"crypto/mldsa"
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/core/process/dataValidators"
	"github.com/klever-io/klever-go/crypto/signing"
	"github.com/klever-io/klever-go/crypto/signing/ed25519"
	"github.com/klever-io/klever-go/crypto/signing/ed25519/singlesig"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/crypto/signing/mldsa44"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/kapps"
	"github.com/stretchr/testify/require"
)

// Admission verifies an ML-DSA-44 signer with the key stored in the sender's data trie
func TestTxValidator_MLDSA44ReadsTheSendersKey(t *testing.T) {
	t.Parallel()

	private, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), bytes.Repeat([]byte{1}, 32))
	require.NoError(t, err)
	public := private.PublicKey().Bytes()
	id, err := keyid.KeyID(keyid.MLDSA44, public)
	require.NoError(t, err)
	txHash := []byte("tx hash")
	signature, err := private.Sign(nil, txHash, &mldsa.Options{Context: mldsa44.Context})
	require.NoError(t, err)
	sender := bytes.Repeat([]byte{0x0a}, 32)

	for name, keyStored := range map[string]bool{"key stored": true, "key not stored": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			accounts := &mock.AccountsStub{
				GetExistingAccountCalled: func(address []byte) (state.AccountHandler, error) {
					acc, _ := state.NewUserAccount(address)
					acc.Permissions = []*state.Permission{{Type: state.Permission_Owner, Threshold: 1, Signers: []*state.Key{
						{Address: id, Weight: 1, Algorithm: uint32(keyid.MLDSA44)},
					}}}
					if keyStored {
						// SaveKeyValue appends to the value it is given: a full slice keeps
						// the parallel subtests off the shared key's spare capacity
						require.NoError(t, acc.SaveKeyValue(kapps.PermissionKeyStorageKey(id), public[:len(public):len(public)]))
					}
					return acc, nil
				},
			}
			txValidator, err := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
				Accounts:             accounts,
				TxStorer:             storageTest,
				DataPool:             getTxPoolsHolder(),
				WhiteListHandler:     &mock.WhiteListHandlerStub{},
				PubkeyConverter:      mock.NewPubkeyConverterMock(32),
				SingleSigner:         &singlesig.Ed25519Signer{},
				KeyGen:               signing.NewKeyGenerator(ed25519.NewEd25519()),
				KAppController:       getKAppControllerWithForks(t, &mock.ForkControllerStub{PQSignaturesV1Value: true}),
				FeeHandler:           &mock.FeeHandlerStub{},
				MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
			})
			require.NoError(t, err)

			handler := getTxValidatorHandler(sender, 0, 0).(*mock.TxValidatorHandlerStub)
			handler.SignatureCalled = func() [][]byte { return nil }
			handler.SignatureEnvelopeCalled = func() []*transaction.TxSignature {
				return []*transaction.TxSignature{{Algorithm: transaction.SignatureAlgorithm_SigMLDSA44, KeyId: id, Signature: signature}}
			}
			handler.ValidatePermissionOperationCalled = func([]byte) error { return nil }
			interceptedTx := struct {
				process.InterceptedData
				process.TxValidatorHandler
			}{
				InterceptedData:    &mock.InterceptedDataStub{HashCalled: func() []byte { return txHash }},
				TxValidatorHandler: handler,
			}

			err = txValidator.CheckTxValidity(interceptedTx)
			if keyStored {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, common.ErrInvalidSignature)
		})
	}
}
