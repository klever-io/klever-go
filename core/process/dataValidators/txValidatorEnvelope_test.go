package dataValidators_test

import (
	"bytes"
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/kapp"
	kappcontroller "github.com/klever-io/klever-go/core/kapp/kappController"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/core/process/dataValidators"
	"github.com/klever-io/klever-go/crypto"
	cryptoMock "github.com/klever-io/klever-go/crypto/mock"
	"github.com/klever-io/klever-go/crypto/signing"
	"github.com/klever-io/klever-go/crypto/signing/ed25519"
	"github.com/klever-io/klever-go/crypto/signing/ed25519/singlesig"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/stretchr/testify/require"
)

// getKAppControllerWithForks returns a kApp controller whose fork controller is forks
func getKAppControllerWithForks(t *testing.T, forks *mock.ForkControllerStub) kapp.KAppController {
	accMock := &mock.AccountsStub{}
	accCacher, err := state.NewAccountsCacher(state.ArgsAcccountCacher{Accounts: accMock, Kapps: accMock, Peers: accMock})
	require.NoError(t, err)

	kAppController, err := kappcontroller.NewKappController(kappcontroller.ArgsNewKApp{
		Hasher:         &mock.HasherStub{},
		Marshalizer:    &mock.ProtoMarshalizerMock{},
		PubkeyConv:     cryptoMock.NewPubkeyConverterMock(32),
		ForkController: forks,
		AccountsCacher: accCacher,
		RatingsData:    &mock.RatingsInfoMock{},
	})
	require.NoError(t, err)

	return kAppController
}

// TestTxValidator_SignatureEnvelope covers the field-9 envelope at transaction admission, with
// real ed25519 keys
func TestTxValidator_SignatureEnvelope(t *testing.T) {
	t.Parallel()

	keyGen := signing.NewKeyGenerator(ed25519.NewEd25519())
	signer := &singlesig.Ed25519Signer{}
	firstKey, _ := keyGen.PrivateKeyFromByteArray(bytes.Repeat([]byte{1}, 32))
	first, _ := firstKey.GeneratePublic().ToByteArray()
	secondKey, _ := keyGen.PrivateKeyFromByteArray(bytes.Repeat([]byte{2}, 32))
	second, _ := secondKey.GeneratePublic().ToByteArray()
	txHash := []byte("tx hash")

	sign := func(key crypto.PrivateKey) []byte {
		signature, err := signer.Sign(key, txHash)
		require.NoError(t, err)
		return signature
	}
	entry := func(keyID []byte, key crypto.PrivateKey) *transaction.TxSignature {
		return &transaction.TxSignature{Algorithm: transaction.SignatureAlgorithm_SigEd25519, KeyId: keyID, Signature: sign(key)}
	}
	wrongAlgorithm := entry(second, secondKey)
	wrongAlgorithm.Algorithm = transaction.SignatureAlgorithm_SigMLDSA65
	wrongSize := entry(second, secondKey)
	wrongSize.Signature = wrongSize.Signature[:63]
	invalid := entry(second, firstKey)

	// thresholds of zero exist in permissions written before FixAuditChangesV3
	zero, one := int64(0), int64(1)
	scenarios := []struct {
		name            string
		pq              bool
		requested       bool
		secondAlgorithm keyid.Algorithm
		threshold       *int64 // 2 when nil
		legacy          [][]byte
		envelope        []*transaction.TxSignature
		wantErr         error
	}{
		{name: "legacy, flag off", legacy: [][]byte{sign(firstKey), sign(secondKey)}},
		{name: "legacy, flag on", pq: true, legacy: [][]byte{sign(firstKey), sign(secondKey)}},
		{name: "envelope", pq: true, envelope: []*transaction.TxSignature{entry(first, firstKey), entry(second, secondKey)}},
		{name: "envelope, flag off", envelope: []*transaction.TxSignature{entry(first, firstKey), entry(second, secondKey)}, wantErr: process.ErrSignatureEnvelopeNotEnabled},
		{name: "legacy and envelope", pq: true, legacy: [][]byte{sign(firstKey)}, envelope: []*transaction.TxSignature{entry(second, secondKey)}, wantErr: process.ErrMixedSignatureFields},
		{name: "duplicate signer", pq: true, envelope: []*transaction.TxSignature{entry(first, firstKey), entry(first, firstKey)}, wantErr: common.ErrDupSignature},
		{name: "wrong algorithm", pq: true, envelope: []*transaction.TxSignature{entry(first, firstKey), wrongAlgorithm}, wantErr: process.ErrSignatureAlgorithmNotEnabled},
		{name: "wrong size", pq: true, envelope: []*transaction.TxSignature{entry(first, firstKey), wrongSize}, wantErr: common.ErrInvalidSignatureLength},
		{name: "below threshold", pq: true, envelope: []*transaction.TxSignature{entry(first, firstKey)}, wantErr: common.ErrSignatureThreshold},
		{name: "a signature the threshold doesn't need", pq: true, threshold: &one, envelope: []*transaction.TxSignature{entry(first, firstKey), entry(second, secondKey)},
			wantErr: process.ErrSurplusSignatures},
		{name: "a signature the threshold doesn't need, refused before any is verified", pq: true, threshold: &one,
			envelope: []*transaction.TxSignature{entry(first, firstKey), invalid}, wantErr: process.ErrSurplusSignatures},
		{name: "a signature the threshold doesn't need, requested", pq: true, requested: true, threshold: &one,
			envelope: []*transaction.TxSignature{entry(first, firstKey), entry(second, secondKey)}},
		{name: "an invalid signature the threshold doesn't need, requested", pq: true, requested: true, threshold: &one,
			envelope: []*transaction.TxSignature{entry(first, firstKey), invalid}, wantErr: common.ErrInvalidSignature},
		{name: "below threshold, requested", pq: true, requested: true, envelope: []*transaction.TxSignature{entry(first, firstKey)},
			wantErr: common.ErrSignatureThreshold},
		{name: "a signature the threshold doesn't need, legacy", pq: true, threshold: &one, legacy: [][]byte{sign(firstKey), sign(secondKey)}},
		{name: "threshold 0, one signature", pq: true, threshold: &zero, envelope: []*transaction.TxSignature{entry(first, firstKey)}},
		{name: "threshold 0, two signatures", pq: true, threshold: &zero, envelope: []*transaction.TxSignature{entry(first, firstKey), entry(second, secondKey)},
			wantErr: process.ErrSurplusSignatures},
		{name: "signer registered under another algorithm, envelope", pq: true, secondAlgorithm: keyid.MLDSA44,
			envelope: []*transaction.TxSignature{entry(first, firstKey), entry(second, secondKey)}, wantErr: common.ErrInvalidSignature},
		{name: "signer registered under another algorithm, legacy", pq: true, secondAlgorithm: keyid.MLDSA44,
			legacy: [][]byte{sign(firstKey), sign(secondKey)}, wantErr: common.ErrInvalidSignature},
		{name: "signer registered under another algorithm, legacy, before the fork", secondAlgorithm: keyid.MLDSA44,
			legacy: [][]byte{sign(firstKey), sign(secondKey)}, wantErr: common.ErrInvalidSignature},
	}

	for _, scenario := range scenarios {
		scenario := scenario
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()

			accounts := &mock.AccountsStub{
				GetExistingAccountCalled: func(address []byte) (state.AccountHandler, error) {
					acc, _ := state.NewUserAccount(address)
					threshold := int64(2)
					if scenario.threshold != nil {
						threshold = *scenario.threshold
					}
					acc.Permissions = []*state.Permission{{
						Type:      state.Permission_Owner,
						Threshold: threshold,
						Signers: []*state.Key{
							{Address: first, Weight: 1},
							{Address: second, Weight: 1, Algorithm: uint32(scenario.secondAlgorithm)},
						},
					}}
					return acc, nil
				},
			}
			txValidator, err := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
				Accounts: accounts,
				TxStorer: storageTest,
				DataPool: getTxPoolsHolder(),
				WhiteListHandler: &mock.WhiteListHandlerStub{
					IsWhiteListedCalled: func(process.InterceptedData) bool { return scenario.requested },
				},
				PubkeyConverter:      mock.NewPubkeyConverterMock(32),
				SingleSigner:         signer,
				KeyGen:               keyGen,
				KAppController:       getKAppControllerWithForks(t, &mock.ForkControllerStub{PQSignaturesV1Value: scenario.pq}),
				FeeHandler:           &mock.FeeHandlerStub{},
				MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
			})
			require.NoError(t, err)

			handler := getTxValidatorHandler(first, 0, 0).(*mock.TxValidatorHandlerStub)
			handler.SignatureCalled = func() [][]byte { return scenario.legacy }
			handler.SignatureEnvelopeCalled = func() []*transaction.TxSignature { return scenario.envelope }
			handler.ValidatePermissionOperationCalled = func([]byte) error { return nil }

			interceptedTx := struct {
				process.InterceptedData
				process.TxValidatorHandler
			}{
				InterceptedData:    &mock.InterceptedDataStub{HashCalled: func() []byte { return txHash }},
				TxValidatorHandler: handler,
			}

			err = txValidator.CheckTxValidity(interceptedTx)
			if scenario.wantErr != nil {
				require.ErrorIs(t, err, scenario.wantErr)
				return
			}
			require.NoError(t, err)
		})
	}
}
