package indexer

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"math"
	"testing"

	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/data/block"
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

func TestConvertSignatureEnvelope(t *testing.T) {
	t.Parallel()

	assert.Nil(t, ConvertSignatureEnvelope(nil), "no envelope, no field")

	keyID := bytes.Repeat([]byte{7}, 32)
	converted := ConvertSignatureEnvelope([]*transaction.TxSignature{
		nil,
		{Algorithm: transaction.SignatureAlgorithm_SigMLDSA44, KeyId: keyID, Signature: []byte{9}, PublicKey: []byte{0x0b}},
		{KeyId: keyID[:2], Signature: []byte{5}},
	})
	assert.Equal(t, []data.TxSignature{
		{Algorithm: 1, AlgorithmName: "MLDSA44", KeyID: hex.EncodeToString(keyID), Signature: "09", PublicKey: "0b"},
		{Algorithm: 0, AlgorithmName: "Ed25519", KeyID: "0707", Signature: "05"},
	}, converted)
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
	assert.Equal(t, []data.TxSignature{
		{Algorithm: 1, AlgorithmName: "MLDSA44", KeyID: hex.EncodeToString(keyID), Signature: "09"},
	}, built.Signatures)
}
