package node_test

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/kapp"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	indexerData "github.com/klever-io/klever-go/indexer/data"
	"github.com/klever-io/klever-go/kvm/mock/stub"
	"github.com/klever-io/klever-go/node"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/anypb"
)

// KLC-3131 fixtures: an ML-DSA-44 signer is named by its key id, never by an address
var (
	envelopeKeyID     = bytes.Repeat([]byte{0x07}, 32)
	envelopePublicKey = bytes.Repeat([]byte{0x0b}, 1312)
	envelopeSignature = bytes.Repeat([]byte{0x09}, 2420)
	legacySignature   = bytes.Repeat([]byte{0x05}, 64)
)

func permissionUpdateTx(t *testing.T, sender []byte) *transaction.Transaction {
	t.Helper()
	parameter, err := anypb.New(&transaction.UpdateAccountPermissionContract{Permissions: []*transaction.AccPermission{{
		PermissionName: "owner",
		Threshold:      1,
		Signers: []*transaction.AccKey{
			// public key bytes on an ed25519 signer are never registered, so never shown (KLC-3131)
			{Address: sender, Weight: 1, PublicKey: envelopePublicKey},
			{Address: envelopeKeyID, Weight: 1, Algorithm: transaction.SignatureAlgorithm_SigMLDSA44, PublicKey: envelopePublicKey},
		},
	}}})
	require.NoError(t, err)
	return &transaction.Transaction{RawData: &transaction.Transaction_Raw{
		Sender:   sender,
		Contract: []*transaction.TXContract{{Type: transaction.TXContract_UpdateAccountPermissionContractType, Parameter: parameter}},
	}}
}

// Decode shows both signature fields as sent, each envelope signer by algorithm and hex key id,
// and a permission signer that isn't ed25519 by its key id instead of an address derived from it
func TestDecodeTransaction_ShowsTheSignersAndTheirAlgorithms(t *testing.T) {
	t.Parallel()

	sender, err := hex.DecodeString(createDummyHexAddress(64))
	require.NoError(t, err)
	n, err := createNode(t)
	require.NoError(t, err)

	t.Run("a legacy transaction", func(t *testing.T) {
		t.Parallel()
		tx := permissionUpdateTx(t, sender)
		tx.Signature = [][]byte{legacySignature}

		decoded, err := n.DecodeTransaction(tx)
		require.NoError(t, err)
		assert.Equal(t, []string{hex.EncodeToString(legacySignature)}, decoded.Signature)
		assert.Nil(t, decoded.Signatures)
	})

	t.Run("a transaction signed through the envelope", func(t *testing.T) {
		t.Parallel()
		tx := permissionUpdateTx(t, sender)
		tx.Signatures = []*transaction.TxSignature{
			{Algorithm: transaction.SignatureAlgorithm_SigMLDSA44, KeyId: envelopeKeyID, Signature: envelopeSignature},
		}

		decoded, err := n.DecodeTransaction(tx)
		require.NoError(t, err)
		assert.Nil(t, decoded.Signature)
		assert.Equal(t, []indexerData.TxSignature{{
			SignerAlgorithm: &indexerData.SignerAlgorithm{
				Algorithm:     1,
				AlgorithmName: "MLDSA44",
				KeyID:         hex.EncodeToString(envelopeKeyID),
			},
			Signature: hex.EncodeToString(envelopeSignature),
		}}, decoded.Signatures)
	})

	t.Run("the permission's signers", func(t *testing.T) {
		t.Parallel()
		decoded, err := n.DecodeTransaction(permissionUpdateTx(t, sender))
		require.NoError(t, err)
		require.Len(t, decoded.Contracts, 1)
		contract, ok := decoded.Contracts[0].Parameter.(indexerData.UpdateAccountPermissionContract)
		require.True(t, ok)
		signers := contract.Permissions[0].Signers

		ed25519Signer, err := json.Marshal(signers[0])
		require.NoError(t, err)
		assert.JSONEq(t, `{"address":"`+decoded.Sender+`","weight":1}`, string(ed25519Signer),
			"an ed25519 signer is shown as before, without the public key bytes it carries")

		pqSigner, err := json.Marshal(signers[1])
		require.NoError(t, err)
		assert.JSONEq(t, `{"address":"","weight":1,"algorithm":1,"algorithmName":"MLDSA44",`+
			`"keyId":"`+hex.EncodeToString(envelopeKeyID)+`","publicKey":"`+hex.EncodeToString(envelopePublicKey)+`"}`,
			string(pqSigner), "no address is derived from a key id")
	})
}

// Before PQSignaturesV1 the chain ignores a permission signer's algorithm and public key and stores
// it as ed25519, so decode shows it as one: the account address of its bytes, with no key id
func TestDecodeTransaction_BeforeTheForkEverySignerIsEd25519(t *testing.T) {
	t.Parallel()

	sender, err := hex.DecodeString(createDummyHexAddress(64))
	require.NoError(t, err)
	n, err := createNode(t, node.WithForkController(&mock.ForkControllerStub{PQSignaturesV1Value: false}))
	require.NoError(t, err)

	decoded, err := n.DecodeTransaction(permissionUpdateTx(t, sender))
	require.NoError(t, err)
	contract, ok := decoded.Contracts[0].Parameter.(indexerData.UpdateAccountPermissionContract)
	require.True(t, ok)

	shown, err := json.Marshal(contract.Permissions[0].Signers[1])
	require.NoError(t, err)
	address, err := n.EncodeAddressPubkey(envelopeKeyID)
	require.NoError(t, err)
	assert.JSONEq(t, `{"address":"`+address+`","weight":1}`, string(shown))
}

// Decode refuses more signatures than the chain accepts in either field: every entry, even an
// empty one, would add a signer to the response
func TestDecodeTransaction_RefusesMoreSignaturesThanTheChainAccepts(t *testing.T) {
	t.Parallel()

	sender, err := hex.DecodeString(createDummyHexAddress(64))
	require.NoError(t, err)
	n, err := createNode(t)
	require.NoError(t, err)

	envelope := func(count int) *transaction.Transaction {
		tx := permissionUpdateTx(t, sender)
		for range count {
			tx.Signatures = append(tx.Signatures, &transaction.TxSignature{})
		}
		return tx
	}
	legacy := func(count int) *transaction.Transaction {
		tx := permissionUpdateTx(t, sender)
		for range count {
			tx.Signature = append(tx.Signature, nil)
		}
		return tx
	}

	_, err = n.DecodeTransaction(envelope(core.MaxPermissionSigners))
	assert.NoError(t, err)
	_, err = n.DecodeTransaction(envelope(core.MaxPermissionSigners + 1))
	assert.ErrorIs(t, err, common.ErrExceedsMaxSignatures)

	_, err = n.DecodeTransaction(legacy(core.MaxPermissionSigners))
	assert.NoError(t, err)
	_, err = n.DecodeTransaction(legacy(core.MaxPermissionSigners + 1))
	assert.ErrorIs(t, err, common.ErrExceedsMaxSignatures)
}

// The fee depends on the sender's permission alone (KLC-2924), never on the signatures attached:
// a signed transaction estimates as its unsigned form, through either signature field
func TestEstimateTransactionFees_IgnoresTheAttachedSignatures(t *testing.T) {
	t.Parallel()

	sender, err := hex.DecodeString(createDummyHexAddress(64))
	require.NoError(t, err)
	feeHandler := &mock.FeeHandlerStub{
		ComputeTransactionCostCalled: func(tx process.TransactionWithFeeHandler) (*transaction.CostResponse, error) {
			return &transaction.CostResponse{BandwidthFee: 1000}, nil
		},
		ComputeSignatureFeeCalled: func(*state.Permission) (int64, error) { return 1_000_000, nil },
	}
	accounts := &mock.AccountsStub{GetExistingAccountCalled: func(address []byte) (state.AccountHandler, error) {
		return state.NewUserAccount(address)
	}}
	n, err := createNodeWithFeeHandlerAndAccounts(t, feeHandler, accounts)
	require.NoError(t, err)

	estimate := func(tx *transaction.Transaction) int64 {
		fees, err := n.EstimateTransactionFees(tx)
		require.NoError(t, err)
		return fees.BandwidthFee
	}

	unsigned := estimate(permissionUpdateTx(t, sender))
	assert.Equal(t, int64(1000+1_000_000), unsigned)

	legacy := permissionUpdateTx(t, sender)
	legacy.Signature = [][]byte{legacySignature}
	assert.Equal(t, unsigned, estimate(legacy))

	envelope := permissionUpdateTx(t, sender)
	envelope.Signatures = []*transaction.TxSignature{
		{Algorithm: transaction.SignatureAlgorithm_SigMLDSA44, KeyId: envelopeKeyID, Signature: envelopeSignature},
	}
	assert.Equal(t, unsigned, estimate(envelope))
}

// The account endpoint shows each permission signer as stored: an ML-DSA-44 signer with its
// algorithm and its key id as the address bytes, an ed25519 one as before, and no public key
func TestGetAccount_ShowsEachSignersAlgorithmAndKeyID(t *testing.T) {
	t.Parallel()

	accounts := &mock.AccountsStub{GetExistingAccountCalled: func(address []byte) (state.AccountHandler, error) {
		acc, err := state.NewUserAccount(address)
		require.NoError(t, err)
		acc.Permissions = []*state.Permission{{PermissionName: "owner", Threshold: 1, Signers: []*state.Key{
			{Address: address, Weight: 1},
			{Address: envelopeKeyID, Weight: 1, Algorithm: uint32(transaction.SignatureAlgorithm_SigMLDSA44)},
		}}}
		return acc, nil
	}}
	kappController := &stub.KAppControllerStub{GetValidatorsKAppCalled: func() kapp.ValidatorsKapp {
		return &mock.ValidatorsKAppStub{}
	}}
	n, err := createNodeWithKAppController(t, accounts, kappController)
	require.NoError(t, err)

	address := createDummyHexAddress(64)
	raw, err := hex.DecodeString(address)
	require.NoError(t, err)
	bech32, err := n.EncodeAddressPubkey(raw)
	require.NoError(t, err)
	acc, err := n.GetAccount(bech32)
	require.NoError(t, err)

	encoded, err := json.Marshal(acc)
	require.NoError(t, err)
	var shown struct {
		Permissions []struct {
			Signers []map[string]any
		}
	}
	require.NoError(t, json.Unmarshal(encoded, &shown))
	signers := shown.Permissions[0].Signers
	require.Len(t, signers, 2)
	assert.NotContains(t, signers[0], "algorithm", "an ed25519 signer is shown as before")
	assert.Equal(t, float64(1), signers[1]["algorithm"])
	assert.Equal(t, base64.StdEncoding.EncodeToString(envelopeKeyID), signers[1]["address"])
	assert.NotContains(t, signers[1], "publicKey")
}
