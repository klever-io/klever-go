package dataValidators_test

import (
	"bytes"
	"testing"

	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/bootstrap/disabled"
	"github.com/klever-io/klever-go/core/kapp"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/core/process/dataValidators"
	"github.com/klever-io/klever-go/core/process/interceptors"
	"github.com/klever-io/klever-go/crypto"
	cryptoMock "github.com/klever-io/klever-go/crypto/mock"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/tools/check"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/anypb"
)

func permissionUpdate(t *testing.T, signers ...*transaction.AccKey) *transaction.TXContract {
	t.Helper()
	parameter, err := anypb.New(&transaction.UpdateAccountPermissionContract{Permissions: []*transaction.AccPermission{
		{Type: transaction.AccPermission_User, Threshold: 1, Signers: []*transaction.AccKey{{Address: make([]byte, 32), Weight: 1}}},
		{Type: transaction.AccPermission_Owner, Threshold: 1, Signers: signers},
	}})
	require.NoError(t, err)
	return &transaction.TXContract{Type: transaction.TXContract_UpdateAccountPermissionContractType, Parameter: parameter}
}

type admittedTx struct {
	process.InterceptedData
	process.TxValidatorHandler
}

func txWithContracts(hash []byte, contracts ...*transaction.TXContract) admittedTx {
	handler := getTxValidatorHandler(bytes.Repeat([]byte{0x0a}, 32), 0, 0).(*mock.TxValidatorHandlerStub)
	handler.FeeTransactionCalled = func() *transaction.Transaction {
		return &transaction.Transaction{RawData: &transaction.Transaction_Raw{Contract: contracts}}
	}
	return admittedTx{
		InterceptedData: &mock.InterceptedDataStub{
			HashCalled:        func() []byte { return hash },
			IdentifiersCalled: func() [][]byte { return [][]byte{hash} },
		},
		TxValidatorHandler: handler,
	}
}

// newRequestingValidator returns a validator with a real list of requested hashes
func newRequestingValidator(t *testing.T, controller kapp.KAppController, requested ...[]byte) process.TxValidator {
	t.Helper()
	whiteList, err := interceptors.NewWhiteListDataVerifier(generateTestCache())
	require.NoError(t, err)
	whiteList.Add(requested)

	accounts := getAccAdapter(1_000_000)
	if check.IfNil(controller.GetForkController()) {
		// the bootstrap's accounts adapter finds no account either
		accounts.GetExistingAccountCalled = func([]byte) (state.AccountHandler, error) { return nil, nil }
	}
	v, err := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts:         accounts,
		TxStorer:         storageTest,
		DataPool:         getTxPoolsHolder(),
		WhiteListHandler: whiteList,
		PubkeyConverter:  mock.NewPubkeyConverterMock(32),
		SingleSigner:     &cryptoMock.SingleSignerStub{},
		KeyGen: &cryptoMock.KeyGenMock{
			PublicKeyFromByteArrayMock: func([]byte) (crypto.PublicKey, error) { return &cryptoMock.PublicKeyMock{}, nil },
		},
		KAppController:       controller,
		FeeHandler:           &mock.FeeHandlerStub{},
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})
	require.NoError(t, err)
	return v
}

// Before PQSignaturesV1 the chain stores a post-quantum key id as an ed25519 signer, which can't
// sign, so admission refuses a new transaction that lists one. A requested one is in a block already.
func TestTxValidator_RefusesPostQuantumSignersOnlyInNewTransactionsBeforeTheFork(t *testing.T) {
	t.Parallel()

	hash := bytes.Repeat([]byte{0x01}, 32)
	address := bytes.Repeat([]byte{0x0b}, 32)
	ed25519 := &transaction.AccKey{Address: address, Weight: 1}
	forksWith := func(active bool) kapp.KAppController {
		forks := mock.NewForkControllerStub()
		forks.PQSignaturesV1Value = active
		return getKAppControllerWithForks(t, forks)
	}

	refused := map[string]*transaction.AccKey{
		"an algorithm":          {Address: address, Weight: 1, Algorithm: transaction.SignatureAlgorithm_SigMLDSA44},
		"a reserved algorithm":  {Address: address, Weight: 1, Algorithm: transaction.SignatureAlgorithm_SigMLDSA65},
		"a negative algorithm":  {Address: address, Weight: 1, Algorithm: -1},
		"a public key alone":    {Address: address, Weight: 1, PublicKey: []byte{1}},
		"a proof alone":         {Address: address, Weight: 1, Proof: []byte{1}},
		"a complete new signer": {Address: address, Weight: 1, Algorithm: transaction.SignatureAlgorithm_SigMLDSA44, PublicKey: []byte{1}, Proof: []byte{1}},
	}
	for name, signer := range refused {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// in the second signer of the second permission of the second contract
			tx := txWithContracts(hash, permissionUpdate(t, ed25519), permissionUpdate(t, ed25519, signer))

			require.ErrorIs(t, newRequestingValidator(t, forksWith(false)).CheckTxValidity(tx), process.ErrPostQuantumSignersNotEnabled)
			require.ErrorIs(t, newRequestingValidator(t, forksWith(false), bytes.Repeat([]byte{0x02}, 32)).CheckTxValidity(tx),
				process.ErrPostQuantumSignersNotEnabled, "another transaction was requested")
			require.NoError(t, newRequestingValidator(t, forksWith(false), hash).CheckTxValidity(tx), "requested")
			require.NoError(t, newRequestingValidator(t, forksWith(true)).CheckTxValidity(tx), "from the fork on")
			require.NoError(t, newRequestingValidator(t, disabled.NewKAppsController()).CheckTxValidity(tx),
				"the epoch-start bootstrap has no fork controller")
		})
	}

	accepted := map[string][]*transaction.TXContract{
		"ed25519 signers":     {permissionUpdate(t, ed25519)},
		"another contract":    {{Type: transaction.TXContract_TransferContractType, Parameter: permissionUpdate(t, refused["an algorithm"]).Parameter}},
		"no parameter":        {{Type: transaction.TXContract_UpdateAccountPermissionContractType}},
		"a broken parameter":  {{Type: transaction.TXContract_UpdateAccountPermissionContractType, Parameter: &anypb.Any{TypeUrl: "x", Value: []byte{0xff}}}},
		"a nil contract":      {nil},
		"an empty signer":     {permissionUpdate(t, ed25519, nil)},
		"no contracts at all": nil,
	}
	for name, contracts := range accepted {
		t.Run("accepts "+name, func(t *testing.T) {
			t.Parallel()
			require.NoError(t, newRequestingValidator(t, forksWith(false)).CheckTxValidity(txWithContracts(hash, contracts...)))
		})
	}
}
