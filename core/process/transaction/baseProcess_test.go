package transaction_test

import (
	"bytes"
	"fmt"
	"math"
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/core/process/transaction"
	"github.com/klever-io/klever-go/crypto"
	"github.com/klever-io/klever-go/crypto/signing"
	"github.com/klever-io/klever-go/crypto/signing/ed25519"
	edsig "github.com/klever-io/klever-go/crypto/signing/ed25519/singlesig"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/crypto/signing/mcl"
	"github.com/klever-io/klever-go/crypto/signing/mcl/singlesig"
	"github.com/klever-io/klever-go/data/state"
	dt "github.com/klever-io/klever-go/data/transaction"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// validBLSKey deterministically derives a well-formed BLS12-381 G2 public key
// from a seed. Runtime validator registration validates the BLS key once the
// FixAuditChangesV3 fork is active, so tests that register validators must use
// real keys instead of placeholder bytes.
func validBLSKey(seed string) []byte {
	_, pk := blsKeyPairFromSeed(seed)
	return pk
}

// blsKeyPairFromSeed deterministically derives a BLS12-381 key pair from a seed.
func blsKeyPairFromSeed(seed string) (crypto.PrivateKey, []byte) {
	kg := signing.NewKeyGenerator(mcl.NewSuiteBLS12())
	s := make([]byte, 32)
	copy(s, seed)
	sk, err := kg.PrivateKeyFromByteArray(s)
	if err != nil {
		panic(err)
	}
	pk, err := sk.GeneratePublic().ToByteArray()
	if err != nil {
		panic(err)
	}
	return sk, pk
}

// validBLSKeyProof returns the BLS proof of possession of the key derived from seed,
// bound to owner. From FixAuditChangesV6 on, registering or rotating to a BLS key
// needs this proof, signed by the key over BLSKeyProofMessage(owner, key).
func validBLSKeyProof(seed string, owner []byte) []byte {
	sk, pk := blsKeyPairFromSeed(seed)
	sig, err := singlesig.NewBlsSigner().Sign(sk, dt.BLSKeyProofMessage(owner, pk))
	if err != nil {
		panic(err)
	}
	return sig
}

func mockProcessor(economicHandlerStub *mock.EconomicsHandlerStub) *transaction.TxProcessorExportTest {
	// environment setup
	scProcessor := &mock.SmartContractProcessorStub{}
	forkController := mock.NewForkControllerStub()
	accountsCacher := &mock.AccountsCacherStub{}
	maxGasLimitPerTxValue := uint64(100)
	economicsFees := &mock.EconomicsHandlerStub{
		CheckValidityTxValuesCalled: func(tx process.TransactionWithFeeHandler) (*dt.CostResponse, error) {
			cost := &dt.CostResponse{BandwidthFee: 100, KAppFee: 0, GasMultiplier: 1}
			if tx.GetBandwidthFee() < cost.BandwidthFee ||
				tx.GetKAppFee() < cost.KAppFee {
				return nil, fmt.Errorf(feeRefusalFormat, process.ErrInvalidTransactionFees,
					tx.GetBandwidthFee(), cost.BandwidthFee,
					tx.GetKAppFee(), cost.KAppFee,
				)
			}

			return cost, nil
		},
		MaxGasLimitPerTxValue: maxGasLimitPerTxValue,
	}
	if economicHandlerStub != nil {
		economicsFees = economicHandlerStub
	}

	txProc := transaction.NewTxProcessorExportTest()
	txProc.SetForkController(forkController)
	txProc.SetSCProcessor(scProcessor)
	txProc.SetAccountsCacher(accountsCacher)
	txProc.SetEconomicsFee(economicsFees)

	return txProc
}

var defaultSigner = signing.NewKeyGenerator(ed25519.NewEd25519())

func NewUserAccountHandler(address []byte, nonce uint64) state.UserAccountHandler {
	return NewUserAccountHandlerWithBalance(address, nonce, 10000)
}

func NewUserAccountHandlerWithBalance(address []byte, nonce uint64, balance int64) state.UserAccountHandler {
	data := state.NewUserAccountNoCheck(address)
	data.Nonce = nonce
	data.Balance = balance

	return data
}

// feeRefusalFormat is CheckValidityTxValues' error for fees below the computed cost
const feeRefusalFormat = "%w: (%d/%d) (%d/%d)"

func TestCheckTxValues(t *testing.T) {
	t.Parallel()

	// sign
	defaultKey, _ := defaultSigner.PrivateKeyFromByteArray(make([]byte, 32))
	defaultSender, _ := defaultKey.GeneratePublic().ToByteArray()

	signTX := func(tx *dt.Transaction, txHash []byte, singleSigner crypto.SingleSigner) {
		signature, _ := singleSigner.Sign(defaultKey, txHash)
		tx.Signature = append(tx.Signature, signature)
	}

	scenarios := []struct {
		name             string
		tx               *dt.Transaction_Raw
		txHash           []byte
		acntSender       state.UserAccountHandler
		preSetup         func(txProc *transaction.TxProcessorExportTest, tx *dt.Transaction)
		postCheck        func(t *testing.T, txProc *transaction.TxProcessorExportTest, tx *dt.Transaction)
		economicsHandler *mock.EconomicsHandlerStub
		ExpectedError    error
	}{
		{
			name:          "higher nonce",
			tx:            &dt.Transaction_Raw{Sender: defaultSender, Nonce: 3},
			acntSender:    NewUserAccountHandler(defaultSender, 2),
			txHash:        []byte{1},
			ExpectedError: process.ErrHigherNonceInTransaction,
		},
		{
			name:          "lower nonce",
			tx:            &dt.Transaction_Raw{Sender: defaultSender, Nonce: 1, BandwidthFee: 100},
			acntSender:    NewUserAccountHandler(defaultSender, 2),
			txHash:        []byte{1},
			ExpectedError: process.ErrLowerNonceInTransaction,
		},
		{
			name:          "invalid permission",
			tx:            &dt.Transaction_Raw{Sender: defaultSender, Nonce: 2, BandwidthFee: 100, PermissionID: 10},
			acntSender:    NewUserAccountHandler(defaultSender, 2),
			txHash:        []byte{1},
			ExpectedError: state.ErrInvalidPermissionID,
		},
		{
			name:       "invalid signature",
			tx:         &dt.Transaction_Raw{Sender: defaultSender, Nonce: 2, BandwidthFee: 100},
			acntSender: NewUserAccountHandler(defaultSender, 2),
			txHash:     []byte{1},
			preSetup: func(txProc *transaction.TxProcessorExportTest, tx *dt.Transaction) {
				tx.Signature = [][]byte{make([]byte, 64)}
			},
			ExpectedError: fmt.Errorf("signature verification failed: %w", common.ErrInvalidSignature),
		},
		{
			name: "signature threshold not met",
			tx:   &dt.Transaction_Raw{Sender: defaultSender, Nonce: 2, BandwidthFee: 100},
			acntSender: func() state.UserAccountHandler {
				secondKey, _ := defaultSigner.PrivateKeyFromByteArray(bytes.Repeat([]byte{1}, 32))
				secondPub, _ := secondKey.GeneratePublic().ToByteArray()
				acnt := NewUserAccountHandler(defaultSender, 2)
				acnt.SetPermissions([]*state.Permission{
					{
						ID:        0,
						Type:      state.Permission_Owner,
						Threshold: 2,
						Signers: []*state.Key{
							{Address: defaultSender, Weight: 1},
							{Address: secondPub, Weight: 1},
						},
					},
				})
				return acnt
			}(),
			txHash: []byte{1},
			preSetup: func(txProc *transaction.TxProcessorExportTest, tx *dt.Transaction) {
				signTX(tx, []byte{1}, txProc.SingleSigner())
			},
			ExpectedError: fmt.Errorf("%w: (%d/%d)", common.ErrSignatureThreshold, 1, 2),
		},
		{
			name:       "invalid tx fee values",
			tx:         &dt.Transaction_Raw{Sender: defaultSender, Nonce: 2, BandwidthFee: 10},
			acntSender: NewUserAccountHandler(defaultSender, 2),
			txHash:     []byte{1},
			preSetup: func(txProc *transaction.TxProcessorExportTest, tx *dt.Transaction) {
				signTX(tx, []byte{1}, txProc.SingleSigner())
			},
			ExpectedError: fmt.Errorf(feeRefusalFormat, process.ErrInvalidTransactionFees, 10, 100, 0, 0),
		},
		{
			name:       "an underpaid tx is refused before its signatures are verified",
			tx:         &dt.Transaction_Raw{Sender: defaultSender, Nonce: 2, BandwidthFee: 10},
			acntSender: NewUserAccountHandler(defaultSender, 2),
			txHash:     []byte{1},
			preSetup: func(txProc *transaction.TxProcessorExportTest, tx *dt.Transaction) {
				tx.Signature = [][]byte{make([]byte, 64)}
			},
			ExpectedError: fmt.Errorf(feeRefusalFormat, process.ErrInvalidTransactionFees, 10, 100, 0, 0),
		},
		{
			name:       "an underpaid signature fee is refused before the signatures are verified",
			tx:         &dt.Transaction_Raw{Sender: defaultSender, Nonce: 2, BandwidthFee: 100},
			acntSender: NewUserAccountHandler(defaultSender, 2),
			txHash:     []byte{1},
			preSetup: func(txProc *transaction.TxProcessorExportTest, tx *dt.Transaction) {
				tx.Signature = [][]byte{make([]byte, 64)}
			},
			economicsHandler: &mock.EconomicsHandlerStub{
				ComputeSignatureFeeCalled: func(*state.Permission) (int64, error) { return 150, nil },
			},
			ExpectedError: fmt.Errorf("%w: bandwidth fee 100 is below 150, of which 150 pays for post-quantum signatures", process.ErrInvalidTransactionFees),
		},
		{
			name:       "no balance to pay fees",
			tx:         &dt.Transaction_Raw{Sender: defaultSender, Nonce: 2, BandwidthFee: 100},
			acntSender: NewUserAccountHandlerWithBalance(defaultSender, 2, 10),
			txHash:     []byte{1},
			preSetup: func(txProc *transaction.TxProcessorExportTest, tx *dt.Transaction) {
				signTX(tx, []byte{1}, txProc.SingleSigner())
			},
			ExpectedError: fmt.Errorf("%w, has: %d, wanted: %d", process.ErrInsufficientFee, 10, 100),
		},
		{
			name:       "fee overflow",
			tx:         &dt.Transaction_Raw{Sender: defaultSender, Nonce: 2, BandwidthFee: math.MaxInt64 - 100, KAppFee: 200},
			acntSender: NewUserAccountHandler(defaultSender, 2),
			txHash:     []byte{1},
			preSetup: func(txProc *transaction.TxProcessorExportTest, tx *dt.Transaction) {
				signTX(tx, []byte{1}, txProc.SingleSigner())
			},
			ExpectedError: fmt.Errorf("%w: fee calculation overflow", process.ErrOverflow),
		},
		{
			name:       "valid tx zero gas limit",
			tx:         &dt.Transaction_Raw{Sender: defaultSender, Nonce: 2, BandwidthFee: 100},
			acntSender: NewUserAccountHandler(defaultSender, 2),
			txHash:     []byte{1},
			preSetup: func(txProc *transaction.TxProcessorExportTest, tx *dt.Transaction) {
				signTX(tx, []byte{1}, txProc.SingleSigner())
			},
			postCheck: func(t *testing.T, txProc *transaction.TxProcessorExportTest, tx *dt.Transaction) {
				assert.Equal(t, uint64(0), tx.GetGasLimit())
			},
			ExpectedError: nil,
		},
		{
			name:       "update gas limit higher than allowed",
			tx:         &dt.Transaction_Raw{Sender: defaultSender, Nonce: 2, BandwidthFee: 1000},
			acntSender: NewUserAccountHandlerWithBalance(defaultSender, 2, 1000),
			txHash:     []byte{1},
			preSetup: func(txProc *transaction.TxProcessorExportTest, tx *dt.Transaction) {
				signTX(tx, []byte{1}, txProc.SingleSigner())
			},
			economicsHandler: &mock.EconomicsHandlerStub{
				ComputeGasCalled: func(tx *dt.Transaction, computedCost *dt.CostResponse) (uint64, uint64, error) {
					return 0, 0, fmt.Errorf("%w, gasLimit: %d, maxGasLimit: %d", process.ErrInvalidMaxGasLimitPerTx, 900, 100)
				},
			},
			ExpectedError: fmt.Errorf("%w, gasLimit: %d, maxGasLimit: %d", process.ErrInvalidMaxGasLimitPerTx, 900, 100),
		},
		{
			name:       "valid tx valid gas limit",
			tx:         &dt.Transaction_Raw{Sender: defaultSender, Nonce: 2, BandwidthFee: 150},
			acntSender: NewUserAccountHandler(defaultSender, 2),
			txHash:     []byte{1},
			preSetup: func(txProc *transaction.TxProcessorExportTest, tx *dt.Transaction) {
				signTX(tx, []byte{1}, txProc.SingleSigner())
			},
			postCheck: func(t *testing.T, txProc *transaction.TxProcessorExportTest, tx *dt.Transaction) {
				assert.Equal(t, uint64(50), tx.GetGasLimit())
			},
			economicsHandler: &mock.EconomicsHandlerStub{
				ComputeGasCalled: func(tx *dt.Transaction, computedCost *dt.CostResponse) (uint64, uint64, error) {
					return uint64(50), 0, nil
				},
			},
			ExpectedError: nil,
		},
		{
			name:       "the post-quantum signature fee can't be priced",
			tx:         &dt.Transaction_Raw{Sender: defaultSender, Nonce: 2, BandwidthFee: 150},
			acntSender: NewUserAccountHandler(defaultSender, 2),
			txHash:     []byte{1},
			preSetup: func(txProc *transaction.TxProcessorExportTest, tx *dt.Transaction) {
				signTX(tx, []byte{1}, txProc.SingleSigner())
			},
			economicsHandler: &mock.EconomicsHandlerStub{
				ComputeSignatureFeeCalled: func(*state.Permission) (int64, error) {
					return 0, process.ErrProposalNotInitialized
				},
			},
			ExpectedError: process.ErrProposalNotInitialized,
		},
	}

	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			txProc := mockProcessor(scenario.economicsHandler)

			tx := &dt.Transaction{RawData: scenario.tx}
			// pre setup
			if scenario.preSetup != nil {
				scenario.preSetup(txProc, tx)
			}

			err := txProc.CheckTxValues(tx, scenario.acntSender, scenario.txHash)
			assert.Equal(t, scenario.ExpectedError, err)

			// post check
			if scenario.postCheck != nil {
				scenario.postCheck(t, txProc, tx)
			}
		})
	}

}

func TestValidatePermission(t *testing.T) {
	t.Parallel()

	defaultSigner := signing.NewKeyGenerator(ed25519.NewEd25519())
	defaultKey, _ := defaultSigner.PrivateKeyFromByteArray(make([]byte, 32))
	defaultSenderPubKey, _ := defaultKey.GeneratePublic().ToByteArray()

	secondSenderKey, _ := defaultSigner.PrivateKeyFromByteArray(bytes.Repeat([]byte{1}, 32))
	secondSenderPubKey, _ := secondSenderKey.GeneratePublic().ToByteArray()

	signTX := func(tx *dt.Transaction, txHash []byte, singleSigner crypto.SingleSigner, signers ...crypto.PrivateKey) {
		for _, key := range signers {
			signature, _ := singleSigner.Sign(key, txHash)
			tx.Signature = append(tx.Signature, signature)
		}
	}

	transferContract := &dt.TXContract{Type: dt.TXContract_TransferContractType}
	assetContract := &dt.TXContract{Type: dt.TXContract_AssetTriggerContractType}

	scenarios := []struct {
		name          string
		tx            *dt.Transaction
		permission    *state.Permission
		txHash        []byte
		preSetup      func(txProc *transaction.TxProcessorExportTest, tx *dt.Transaction)
		ExpectedError error
	}{
		{
			name: "valid owner permission",
			tx:   &dt.Transaction{RawData: &dt.Transaction_Raw{Sender: defaultSenderPubKey}},
			permission: &state.Permission{
				Type:      state.Permission_Owner,
				Threshold: 1,
				Signers:   []*state.Key{{Address: defaultSenderPubKey, Weight: 1}},
			},
			txHash: []byte{1},
			preSetup: func(txProc *transaction.TxProcessorExportTest, tx *dt.Transaction) {
				signTX(tx, []byte{1}, txProc.SingleSigner(), defaultKey)
			},
			ExpectedError: nil,
		},
		{
			name: "invalid signers public key",
			tx:   &dt.Transaction{RawData: &dt.Transaction_Raw{Sender: defaultSenderPubKey}},
			permission: &state.Permission{
				Type:      state.Permission_Owner,
				Threshold: 1,
				Signers:   []*state.Key{{Address: make([]byte, 30), Weight: 1}},
			},
			txHash: []byte{1},
			preSetup: func(txProc *transaction.TxProcessorExportTest, tx *dt.Transaction) {
				signTX(tx, []byte{1}, txProc.SingleSigner(), defaultKey)
			},
			ExpectedError: fmt.Errorf("failed to load signer public keys: %w", fmt.Errorf("invalid signer address: %w", crypto.ErrInvalidParam)),
		},
		{
			name: "invalid signature for owner permission",
			tx:   &dt.Transaction{RawData: &dt.Transaction_Raw{Sender: defaultSenderPubKey}},
			permission: &state.Permission{
				Type:      state.Permission_Owner,
				Threshold: 1,
				Signers:   []*state.Key{{Address: defaultSenderPubKey, Weight: 1}},
			},
			txHash: []byte{1},
			preSetup: func(txProc *transaction.TxProcessorExportTest, tx *dt.Transaction) {
				tx.Signature = [][]byte{make([]byte, 64)} // Invalid signature
			},
			ExpectedError: fmt.Errorf("signature verification failed: %w", common.ErrInvalidSignature),
		},
		{
			name: "insufficient weight for threshold",
			tx:   &dt.Transaction{RawData: &dt.Transaction_Raw{Sender: defaultSenderPubKey}},
			permission: &state.Permission{
				Type:      state.Permission_Owner,
				Threshold: 2,
				Signers:   []*state.Key{{Address: defaultSenderPubKey, Weight: 1}},
			},
			txHash: []byte{1},
			preSetup: func(txProc *transaction.TxProcessorExportTest, tx *dt.Transaction) {
				signTX(tx, []byte{1}, txProc.SingleSigner(), defaultKey)
			},
			ExpectedError: fmt.Errorf("%w: (%d/%d)", common.ErrSignatureThreshold, 1, 2),
		},
		{
			name: "valid custom permission",
			tx:   &dt.Transaction{RawData: &dt.Transaction_Raw{Sender: defaultSenderPubKey, Contract: []*dt.TXContract{transferContract}}},
			permission: &state.Permission{
				Type:       state.Permission_User,
				Threshold:  1,
				Signers:    []*state.Key{{Address: defaultSenderPubKey, Weight: 1}},
				Operations: dt.EncodeContractPermissions(dt.TXContract_TransferContractType),
			},
			txHash: []byte{1},
			preSetup: func(txProc *transaction.TxProcessorExportTest, tx *dt.Transaction) {
				signTX(tx, []byte{1}, txProc.SingleSigner(), defaultKey)
			},
			ExpectedError: nil,
		},
		{
			name: "invalid operation for user permission",
			tx:   &dt.Transaction{RawData: &dt.Transaction_Raw{Sender: defaultSenderPubKey, Contract: []*dt.TXContract{assetContract}}},
			permission: &state.Permission{
				Type:       state.Permission_User,
				Threshold:  1,
				Signers:    []*state.Key{{Address: defaultSenderPubKey, Weight: 1}},
				Operations: dt.EncodeContractPermissions(dt.TXContract_TransferContractType),
			},
			txHash: []byte{1},
			preSetup: func(txProc *transaction.TxProcessorExportTest, tx *dt.Transaction) {
				signTX(tx, []byte{1}, txProc.SingleSigner(), defaultKey)
			},
			ExpectedError: common.ErrNoPermission,
		},
		{
			name: "multiple signers valid",
			tx:   &dt.Transaction{RawData: &dt.Transaction_Raw{Sender: defaultSenderPubKey}},
			permission: &state.Permission{
				Type:      state.Permission_Owner,
				Threshold: 2,
				Signers: []*state.Key{
					{Address: defaultSenderPubKey, Weight: 1},
					{Address: secondSenderPubKey, Weight: 1}, // Another signer
				},
			},
			txHash: []byte{1},
			preSetup: func(txProc *transaction.TxProcessorExportTest, tx *dt.Transaction) {
				signTX(tx, []byte{1}, txProc.SingleSigner(), defaultKey, secondSenderKey)
			},
			ExpectedError: nil,
		},
		{
			name: "no valid signers",
			tx:   &dt.Transaction{RawData: &dt.Transaction_Raw{Sender: defaultSenderPubKey}},
			permission: &state.Permission{
				Type:      state.Permission_Owner,
				Threshold: 1,
				Signers:   []*state.Key{{Address: make([]byte, 32), Weight: 1}}, // Different signer
			},
			txHash: []byte{1},
			preSetup: func(txProc *transaction.TxProcessorExportTest, tx *dt.Transaction) {
				signTX(tx, []byte{1}, txProc.SingleSigner(), defaultKey)
			},
			ExpectedError: fmt.Errorf("signature verification failed: %w", common.ErrInvalidSignature),
		},
		{
			name: "duplicated signers",
			tx:   &dt.Transaction{RawData: &dt.Transaction_Raw{Sender: defaultSenderPubKey}},
			permission: &state.Permission{
				Type:      state.Permission_Owner,
				Threshold: 2,
				Signers: []*state.Key{
					{Address: defaultSenderPubKey, Weight: 1},
					{Address: secondSenderPubKey, Weight: 1}, // Another signer
				},
			},
			txHash: []byte{1},
			preSetup: func(txProc *transaction.TxProcessorExportTest, tx *dt.Transaction) {
				signTX(tx, []byte{1}, txProc.SingleSigner(), defaultKey, defaultKey)
			},
			ExpectedError: fmt.Errorf("signature verification failed: %w", common.ErrInvalidSignature),
		},
	}

	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			txProc := mockProcessor(nil)

			// pre setup
			if scenario.preSetup != nil {
				scenario.preSetup(txProc, scenario.tx)
			}

			_, err := txProc.ValidatePermissionOperation(scenario.tx, scenario.permission, scenario.txHash)
			assert.Equal(t, scenario.ExpectedError, err)
		})
	}
}

// TestValidatePermission_SignatureEnvelope covers the field-9 envelope at block processing
func TestValidatePermission_SignatureEnvelope(t *testing.T) {
	t.Parallel()

	keyGen := signing.NewKeyGenerator(ed25519.NewEd25519())
	firstKey, _ := keyGen.PrivateKeyFromByteArray(make([]byte, 32))
	first, _ := firstKey.GeneratePublic().ToByteArray()
	secondKey, _ := keyGen.PrivateKeyFromByteArray(bytes.Repeat([]byte{1}, 32))
	second, _ := secondKey.GeneratePublic().ToByteArray()
	txHash := []byte{1}

	sign := func(key crypto.PrivateKey) []byte {
		signature, err := (&edsig.Ed25519Signer{}).Sign(key, txHash)
		require.NoError(t, err)
		return signature
	}
	entry := func(keyID []byte, key crypto.PrivateKey) *dt.TxSignature {
		return &dt.TxSignature{Algorithm: dt.SignatureAlgorithm_SigEd25519, KeyId: keyID, Signature: sign(key)}
	}
	permission := func(secondAlgorithm keyid.Algorithm) *state.Permission {
		return &state.Permission{
			Type:      state.Permission_Owner,
			Threshold: 2,
			Signers: []*state.Key{
				{Address: first, Weight: 1},
				{Address: second, Weight: 1, Algorithm: uint32(secondAlgorithm)},
			},
		}
	}
	oneOfTwo := permission(keyid.Ed25519)
	oneOfTwo.Threshold = 1
	wrongAlgorithm := entry(second, secondKey)
	wrongAlgorithm.Algorithm = dt.SignatureAlgorithm_SigMLDSA65
	wrongSize := entry(second, secondKey)
	wrongSize.Signature = wrongSize.Signature[:63]

	scenarios := []struct {
		name       string
		pq         bool
		legacy     [][]byte
		envelope   []*dt.TxSignature
		permission *state.Permission
		wantErr    error
		wantSigned [][]byte
	}{
		{name: "legacy, flag off", legacy: [][]byte{sign(firstKey), sign(secondKey)}, permission: permission(keyid.Ed25519),
			wantSigned: [][]byte{first, []byte("1"), second, []byte("1")}},
		{name: "legacy, flag on", pq: true, legacy: [][]byte{sign(firstKey), sign(secondKey)}, permission: permission(keyid.Ed25519),
			wantSigned: [][]byte{first, []byte("1"), second, []byte("1")}},
		{name: "envelope", pq: true, envelope: []*dt.TxSignature{entry(second, secondKey), entry(first, firstKey)}, permission: permission(keyid.Ed25519),
			wantSigned: [][]byte{second, []byte("1"), first, []byte("1")}},
		{name: "envelope, flag off", envelope: []*dt.TxSignature{entry(first, firstKey)}, permission: permission(keyid.Ed25519),
			wantErr: process.ErrSignatureEnvelopeNotEnabled},
		{name: "legacy and envelope", pq: true, legacy: [][]byte{sign(firstKey)}, envelope: []*dt.TxSignature{entry(second, secondKey)}, permission: permission(keyid.Ed25519),
			wantErr: process.ErrMixedSignatureFields},
		{name: "duplicate signer", pq: true, envelope: []*dt.TxSignature{entry(first, firstKey), entry(first, firstKey)}, permission: permission(keyid.Ed25519),
			wantErr: common.ErrDupSignature},
		{name: "wrong algorithm", pq: true, envelope: []*dt.TxSignature{entry(first, firstKey), wrongAlgorithm}, permission: permission(keyid.Ed25519),
			wantErr: process.ErrSignatureAlgorithmNotEnabled},
		{name: "wrong size", pq: true, envelope: []*dt.TxSignature{entry(first, firstKey), wrongSize}, permission: permission(keyid.Ed25519),
			wantErr: common.ErrInvalidSignatureLength},
		{name: "below threshold", pq: true, envelope: []*dt.TxSignature{entry(first, firstKey)}, permission: permission(keyid.Ed25519),
			wantErr: common.ErrSignatureThreshold},
		{name: "a signature the threshold doesn't need", pq: true, envelope: []*dt.TxSignature{entry(first, firstKey), entry(second, secondKey)},
			permission: oneOfTwo, wantSigned: [][]byte{first, []byte("1"), second, []byte("1")}},
		{name: "a signature the threshold doesn't need, legacy", pq: true, legacy: [][]byte{sign(firstKey), sign(secondKey)},
			permission: oneOfTwo, wantSigned: [][]byte{first, []byte("1"), second, []byte("1")}},
		{name: "signer registered under another algorithm, envelope", pq: true, envelope: []*dt.TxSignature{entry(first, firstKey), entry(second, secondKey)},
			permission: permission(keyid.MLDSA44), wantErr: common.ErrInvalidSignature},
		{name: "signer registered under another algorithm, legacy", pq: true, legacy: [][]byte{sign(firstKey), sign(secondKey)},
			permission: permission(keyid.MLDSA44), wantErr: common.ErrInvalidSignature},
		{name: "signer registered under another algorithm, legacy, before the fork", legacy: [][]byte{sign(firstKey), sign(secondKey)},
			permission: permission(keyid.MLDSA44), wantErr: common.ErrInvalidSignature},
	}

	for _, scenario := range scenarios {
		scenario := scenario
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()

			txProc := mockProcessor(nil)
			txProc.SetForkController(&mock.ForkControllerStub{PQSignaturesV1Value: scenario.pq})
			tx := &dt.Transaction{
				RawData:    &dt.Transaction_Raw{Sender: first},
				Signature:  scenario.legacy,
				Signatures: scenario.envelope,
			}

			signedBy, err := txProc.ValidatePermissionOperation(tx, scenario.permission, txHash)
			if scenario.wantErr != nil {
				require.ErrorIs(t, err, scenario.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, scenario.wantSigned, signedBy)
		})
	}
}
