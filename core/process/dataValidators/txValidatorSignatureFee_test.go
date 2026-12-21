package dataValidators_test

import (
	"bytes"
	"crypto/mldsa"
	"errors"
	"math"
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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewTxValidator_NilFeeHandler(t *testing.T) {
	t.Parallel()

	v, err := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts:             &mock.AccountsStub{},
		TxStorer:             storageTest,
		DataPool:             getTxPoolsHolder(),
		WhiteListHandler:     &mock.WhiteListHandlerStub{},
		PubkeyConverter:      mock.NewPubkeyConverterMock(32),
		SingleSigner:         &singlesig.Ed25519Signer{},
		KeyGen:               signing.NewKeyGenerator(ed25519.NewEd25519()),
		KAppController:       getKAppControllerWithForks(t, &mock.ForkControllerStub{PQSignaturesV1Value: true}),
		FeeHandler:           nil,
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})
	assert.Nil(t, v)
	assert.ErrorIs(t, err, process.ErrNilEconomicsFeeHandler)
}

// Admission refuses a tx whose bandwidth fee doesn't cover the post-quantum signatures its
// permission can need, as block processing does (KLC-2924). Block processing refuses such a tx
// before it charges anything, so without this check it would cost its sender nothing.
func TestTxValidator_ChecksTheSignatureFee(t *testing.T) {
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

	const baseFee, signatureFee = int64(100), int64(50)
	const gasMultiplier = uint64(3)
	expected := errors.New("expected")

	type setup struct {
		declared      int64
		whiteListed   bool
		noTransaction bool
		feeErr        error
		costErr       error
		gasErr        error
		baseFee       int64
		noSignatures  bool
		admitted      *transaction.Transaction
	}
	check := func(t *testing.T, s *setup) error {
		accounts := &mock.AccountsStub{
			GetExistingAccountCalled: func(address []byte) (state.AccountHandler, error) {
				acc, _ := state.NewUserAccount(address)
				acc.Permissions = []*state.Permission{{Type: state.Permission_Owner, Threshold: 1, Signers: []*state.Key{
					{Address: id, Weight: 1, Algorithm: uint32(keyid.MLDSA44)},
				}}}
				// SaveKeyValue appends to the value it is given: a full slice keeps the
				// parallel subtests off the shared key's spare capacity
				require.NoError(t, acc.SaveKeyValue(kapps.PermissionKeyStorageKey(id), public[:len(public):len(public)]))
				return acc, nil
			},
		}
		feeHandler := &mock.FeeHandlerStub{
			ComputeSignatureFeeCalled: func(p *state.Permission) (int64, error) {
				require.Len(t, p.Signers, 1)
				if s.noSignatures {
					return 0, s.feeErr
				}
				return signatureFee, s.feeErr
			},
			ComputeTransactionCostCalled: func(tx process.TransactionWithFeeHandler) (*transaction.CostResponse, error) {
				return &transaction.CostResponse{BandwidthFee: s.baseFee, GasMultiplier: gasMultiplier}, s.costErr
			},
			// as economics does: what the bandwidth fee leaves above the cost is gas
			ComputeGasCalled: func(tx *transaction.Transaction, cost *transaction.CostResponse) (uint64, uint64, error) {
				if s.gasErr != nil {
					return 0, 0, s.gasErr
				}
				return uint64(tx.GetBandwidthFee()-cost.BandwidthFee) * cost.GasMultiplier, cost.GasMultiplier, nil // #nosec G115
			},
		}
		whiteList := &mock.WhiteListHandlerStub{IsWhiteListedCalled: func(process.InterceptedData) bool { return s.whiteListed }}
		txValidator, err := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
			Accounts:             accounts,
			TxStorer:             storageTest,
			DataPool:             getTxPoolsHolder(),
			WhiteListHandler:     whiteList,
			PubkeyConverter:      mock.NewPubkeyConverterMock(32),
			SingleSigner:         &singlesig.Ed25519Signer{},
			KeyGen:               signing.NewKeyGenerator(ed25519.NewEd25519()),
			KAppController:       getKAppControllerWithForks(t, &mock.ForkControllerStub{PQSignaturesV1Value: true}),
			FeeHandler:           feeHandler,
			MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
		})
		require.NoError(t, err)

		handler := getTxValidatorHandler(sender, 0, 0).(*mock.TxValidatorHandlerStub)
		handler.SignatureCalled = func() [][]byte { return nil }
		handler.SignatureEnvelopeCalled = func() []*transaction.TxSignature {
			return []*transaction.TxSignature{{Algorithm: transaction.SignatureAlgorithm_SigMLDSA44, KeyId: id, Signature: signature}}
		}
		handler.ValidatePermissionOperationCalled = func([]byte) error { return nil }
		handler.FeeTransactionCalled = func() *transaction.Transaction {
			if s.noTransaction {
				return nil
			}
			if s.admitted == nil {
				s.admitted = &transaction.Transaction{RawData: &transaction.Transaction_Raw{BandwidthFee: s.declared}}
			}
			return s.admitted
		}

		return txValidator.CheckTxValidity(struct {
			process.InterceptedData
			process.TxValidatorHandler
		}{
			InterceptedData:    &mock.InterceptedDataStub{HashCalled: func() []byte { return txHash }},
			TxValidatorHandler: handler,
		})
	}

	t.Run("paying for the signature", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, check(t, &setup{declared: baseFee + signatureFee, baseFee: baseFee}))
	})
	t.Run("the gas is what is left after the signatures, not the interceptor's guess", func(t *testing.T) {
		t.Parallel()
		s := &setup{declared: baseFee + signatureFee + 7, baseFee: baseFee}
		require.NoError(t, check(t, s))
		assert.Equal(t, 7*gasMultiplier, s.admitted.GasLimit)
		assert.Equal(t, gasMultiplier, s.admitted.GasMultiplier)
	})
	t.Run("without post-quantum signers the whole surplus is gas, under the exact cap", func(t *testing.T) {
		t.Parallel()
		s := &setup{declared: baseFee + 7, baseFee: baseFee, noSignatures: true}
		require.NoError(t, check(t, s))
		assert.Equal(t, 7*gasMultiplier, s.admitted.GasLimit)

		err := check(t, &setup{declared: baseFee + 7, baseFee: baseFee, noSignatures: true, gasErr: process.ErrInvalidMaxGasLimitPerTx})
		require.ErrorIs(t, err, process.ErrInvalidMaxGasLimitPerTx)
	})
	t.Run("paying less", func(t *testing.T) {
		t.Parallel()
		err := check(t, &setup{declared: baseFee + signatureFee - 1, baseFee: baseFee})
		require.ErrorIs(t, err, process.ErrInvalidTransactionFees)
		assert.EqualError(t, err, process.ErrInvalidTransactionFees.Error()+
			": bandwidth fee 149 is below 150, of which 50 pays for post-quantum signatures")
	})
	t.Run("a requested tx is not checked: earlier txs of its block may change the permission", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, check(t, &setup{declared: 0, baseFee: baseFee, whiteListed: true}))
	})
	t.Run("no transaction to price", func(t *testing.T) {
		t.Parallel()
		require.ErrorIs(t, check(t, &setup{noTransaction: true, baseFee: baseFee}), process.ErrNilTransaction)
	})
	t.Run("the fee handler's errors", func(t *testing.T) {
		t.Parallel()
		require.ErrorIs(t, check(t, &setup{declared: math.MaxInt64, feeErr: expected}), expected)
		require.ErrorIs(t, check(t, &setup{declared: math.MaxInt64, costErr: expected}), expected)
	})
	t.Run("a sum that overflows", func(t *testing.T) {
		t.Parallel()
		require.ErrorIs(t, check(t, &setup{declared: math.MaxInt64, baseFee: math.MaxInt64}), common.ErrInt64Overflow)
	})
}
