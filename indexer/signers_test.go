package indexer

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"math"
	"testing"

	"github.com/klever-io/klever-go/common/mock"
	nodeData "github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/block"
	indexerPool "github.com/klever-io/klever-go/data/indexer"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/indexer/data"
	imock "github.com/klever-io/klever-go/indexer/mock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAlgorithmName(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "Ed25519", AlgorithmName(0))
	assert.Equal(t, "MLDSA44", AlgorithmName(1))
	assert.Equal(t, "Falcon512Round3", AlgorithmName(8))
	assert.Equal(t, "200", AlgorithmName(200), "an id the proto doesn't know is its number")
	assert.Equal(t, "4294967295", AlgorithmName(math.MaxUint32), "a negative id read as uint32 is the same number")
}

func TestTransactionSignatures(t *testing.T) {
	t.Parallel()

	converter := mock.NewPubkeyConverterMock(32)

	legacy, envelope := TransactionSignatures(converter, &transaction.Transaction{})
	assert.Nil(t, legacy, "no legacy signature, no field")
	assert.Nil(t, envelope, "no envelope, no field")

	legacy, envelope = TransactionSignatures(converter, &transaction.Transaction{Signature: [][]byte{{5}, {6}}})
	assert.Equal(t, []string{"05", "06"}, legacy)
	assert.Nil(t, envelope)

	keyID := bytes.Repeat([]byte{7}, 32)
	ed25519Key := bytes.Repeat([]byte{1}, 32)
	legacy, envelope = TransactionSignatures(converter, &transaction.Transaction{Signatures: []*transaction.TxSignature{
		nil,
		{Algorithm: transaction.SignatureAlgorithm_SigMLDSA44, KeyId: keyID, Signature: []byte{9}, PublicKey: []byte{0x0b}},
		{KeyId: ed25519Key, Signature: []byte{5}},
		{KeyId: ed25519Key[:2], Signature: []byte{6}},
	}})
	assert.Nil(t, legacy)
	require.Len(t, envelope, 3, "a nil entry is skipped")

	pq, err := json.Marshal(envelope[0])
	require.NoError(t, err)
	assert.JSONEq(t, `{"address":"","algorithm":1,"algorithmName":"MLDSA44","keyId":"`+hex.EncodeToString(keyID)+
		`","signature":"09","publicKey":"0b"}`, string(pq), "a post-quantum signer is named by its key id")

	ed25519, err := json.Marshal(envelope[1])
	require.NoError(t, err)
	assert.JSONEq(t, `{"address":"`+converter.Encode(ed25519Key)+`","signature":"05"}`, string(ed25519),
		"an ed25519 signer is named by its address, as in the permission it signs for")

	wrongSize, err := json.Marshal(envelope[2])
	require.NoError(t, err)
	assert.JSONEq(t, `{"address":"","algorithm":0,"algorithmName":"Ed25519","keyId":"0101","signature":"06"}`, string(wrongSize),
		"an ed25519 key id that names no account is shown as sent")
}

// KLC-3131: an UpdateAccountPermission's signer is shown as the chain stores it. Before
// PQSignaturesV1 the chain ignores a signer's algorithm and public key, so every signer is ed25519;
// after, one that isn't ed25519 is named by its key id with the public key it registers. An ed25519
// signer never shows a public key, which the chain never registers for it.
func TestPermissionSigner(t *testing.T) {
	t.Parallel()

	converter := mock.NewPubkeyConverterMock(32)
	address := bytes.Repeat([]byte{1}, 32)
	publicKey := []byte{0x0b, 0x0c}
	ed25519Shown := `{"address":"` + converter.Encode(address) + `","weight":2}`

	for _, tc := range []struct {
		name      string
		signer    *transaction.AccKey
		pqSigners bool
		expected  string
	}{
		{
			name:      "an ed25519 signer",
			signer:    &transaction.AccKey{Address: address, Weight: 2},
			pqSigners: true,
			expected:  ed25519Shown,
		},
		{
			name:      "an ed25519 signer carrying public key bytes the chain doesn't register",
			signer:    &transaction.AccKey{Address: address, Weight: 2, PublicKey: publicKey},
			pqSigners: true,
			expected:  ed25519Shown,
		},
		{
			name:      "an ML-DSA-44 signer after the fork",
			signer:    &transaction.AccKey{Address: address, Weight: 2, Algorithm: transaction.SignatureAlgorithm_SigMLDSA44, PublicKey: publicKey},
			pqSigners: true,
			expected: `{"address":"","weight":2,"algorithm":1,"algorithmName":"MLDSA44","keyId":"` +
				hex.EncodeToString(address) + `","publicKey":"0b0c"}`,
		},
		{
			name:      "a signer naming ML-DSA-44 before the fork, stored as ed25519",
			signer:    &transaction.AccKey{Address: address, Weight: 2, Algorithm: transaction.SignatureAlgorithm_SigMLDSA44, PublicKey: publicKey},
			pqSigners: false,
			expected:  ed25519Shown,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			shown, err := json.Marshal(permissionSigner(converter, tc.signer, tc.pqSigners))
			require.NoError(t, err)
			assert.JSONEq(t, tc.expected, string(shown))
		})
	}
}

// The indexer shows an UpdateAccountPermission's signers under the fork as it was at the block's
// own epoch, not as it is now: a block from before the activation, indexed or re-indexed by a node
// on which the fork is live, shows a signer that names ML-DSA-44 as the ed25519 signer it stored
func TestPrepareTransactionsForDatabase_ShowsSignersByTheBlockEpoch(t *testing.T) {
	t.Parallel()

	keyID := bytes.Repeat([]byte{7}, 32)
	contract := &transaction.UpdateAccountPermissionContract{Permissions: []*transaction.AccPermission{{
		PermissionName: "owner",
		Threshold:      1,
		Signers:        []*transaction.AccKey{{Address: keyID, Weight: 1, Algorithm: transaction.SignatureAlgorithm_SigMLDSA44}},
	}}}
	tx, err := createTransactionHandlerMock(contract, transaction.TXContract_UpdateAccountPermissionContractType, bytes.Repeat([]byte{1}, 32))
	require.NoError(t, err)

	activation := uint32(5)
	forkGate := &mock.ForkControllerStub{PQSignaturesV1Value: true, PQSignaturesV1Epoch: &activation}
	converter := mock.NewPubkeyConverterMock(32)
	processor := newTxDatabaseProcessor(&mock.HasherMock{}, &mock.MarshalizerMock{}, converter, converter, forkGate, false)

	shownAt := func(epoch uint32) data.AccKey {
		header := &block.Block{Header: &block.BlockHeader{Epoch: epoch}}
		txs, _, _, err := processor.prepareTransactionsForDatabase(header, &indexerPool.Pool{Txs: map[string]nodeData.TransactionHandler{"tx": tx}})
		require.NoError(t, err)
		require.Len(t, txs, 1)
		parameter, ok := txs[0].Contracts[0].Parameter.(data.UpdateAccountPermissionContract)
		require.True(t, ok)
		return parameter.Permissions[0].Signers[0]
	}

	before := shownAt(activation - 1)
	assert.Equal(t, converter.Encode(keyID), before.Address)
	assert.Nil(t, before.SignerAlgorithm, "before its activation epoch the signer is ed25519")

	after := shownAt(activation)
	assert.Empty(t, after.Address)
	require.NotNil(t, after.SignerAlgorithm)
	assert.Equal(t, hex.EncodeToString(keyID), after.KeyID)
}

// KLC-3131: the indexer's account documents name a signer that isn't ed25519 by its key id; an
// ed25519 signer's document is unchanged
func TestConvertPermissions_SignersByAlgorithm(t *testing.T) {
	t.Parallel()

	args := createMockElasticProcessorArgs()
	ep := newTestElasticSearchDatabase(&imock.DatabaseWriterStub{}, args)
	ed25519Key := bytes.Repeat([]byte{1}, ep.addressPubkeyConverter.Len())
	keyID := bytes.Repeat([]byte{7}, 32)

	result := convertPermissions(ep.addressPubkeyConverter, []*state.Permission{{Signers: []*state.Key{
		{Address: ed25519Key, Weight: 1},
		{Address: keyID, Weight: 2, Algorithm: 1},
	}}})
	require.Len(t, result[0].Signers, 2)

	legacy, err := json.Marshal(result[0].Signers[0])
	require.NoError(t, err)
	expected, err := json.Marshal(map[string]any{"address": ep.addressPubkeyConverter.Encode(ed25519Key), "weight": 1})
	require.NoError(t, err)
	assert.JSONEq(t, string(expected), string(legacy), "an ed25519 signer's document is unchanged")

	pq, err := json.Marshal(result[0].Signers[1])
	require.NoError(t, err)
	assert.JSONEq(t, `{"address":"","weight":2,"algorithm":1,"algorithmName":"MLDSA44","keyId":"`+
		hex.EncodeToString(keyID)+`"}`, string(pq))
}

// An indexed transaction carries its signature envelope (field 9), as decode shows it; a legacy
// transaction's document has none
func TestBuildTransaction_CarriesTheSignatureEnvelope(t *testing.T) {
	t.Parallel()

	cp := &commonProcessor{addressPubkeyConverter: mock.NewPubkeyConverterMock(32)}
	header := &block.Block{Header: &block.BlockHeader{}}
	keyID := bytes.Repeat([]byte{7}, 32)

	legacy := &transaction.Transaction{RawData: &transaction.Transaction_Raw{}, Signature: [][]byte{{5}}}
	built := cp.BuildTransaction(legacy, "hash", header)
	assert.Equal(t, []string{"05"}, built.Signature)
	assert.Nil(t, built.Signatures)

	envelope := &transaction.Transaction{RawData: &transaction.Transaction_Raw{}, Signatures: []*transaction.TxSignature{
		{Algorithm: transaction.SignatureAlgorithm_SigMLDSA44, KeyId: keyID, Signature: []byte{9}},
	}}
	built = cp.BuildTransaction(envelope, "hash", header)
	assert.Empty(t, built.Signature)
	assert.Equal(t, []data.TxSignature{{
		SignerAlgorithm: &data.SignerAlgorithm{Algorithm: 1, AlgorithmName: "MLDSA44", KeyID: hex.EncodeToString(keyID)},
		Signature:       "09",
	}}, built.Signatures)
}
