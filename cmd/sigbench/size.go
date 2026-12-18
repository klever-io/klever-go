package main

import (
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/data/transaction"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

// Chain limits the models use, from the node's code and shipped config.
//
// A block carries only transaction hashes (block.Block.TxHashes), and the
// transactions travel separately in gossip bulks, so signature size doesn't
// change how many transactions a block holds. The node records block sizes
// in its BlockSizeThrottle, but nothing reads GetCurrentMaxSize, so no byte
// limit applies. Plain transfers paying the exact fee carry no gas
// (economicsData.ComputeGas), so the gas limit doesn't bind either. What
// limits a block is the transaction cap and the proposer's time window.
const (
	// core.MaxBulkTransactionSize: one gossip bulk of transactions.
	bulkBytes = 1 << 18
	// core/process.MaxNumOfTxsToSelect.
	maxTxsPerBlock = 12_000
	// config/node/nodesSetup.json slotInterval, in milliseconds.
	slotMillis = 4000
	// The proposer selects and executes transactions until slot start +
	// srBlockEndTime (0.3, core/consensus/slot/bls/constants.go) of the
	// slot. Execution is sequential, and each transaction's signatures are
	// verified again in it (PreProcessTransaction > validatePermission).
	blockWindowMillis = slotMillis * 3 / 10
	// kapps InitialProposalParameters FeePerDataByte, in KLV minimum units.
	feePerDataByte = 4000
	// KLV has 6 decimals.
	klvUnit = 1_000_000

	// Field numbers of the envelope in the design doc, section 4.3.
	txFieldSignature     = 2
	txFieldSignatures    = 9
	sigFieldAlgorithm    = 1
	sigFieldKeyID        = 2
	sigFieldSignature    = 3
	sigFieldPublicKey    = 4
	ed25519SignatureSize = 64
	mldsa44SignatureSize = 2420
	mldsa44PublicKeySize = 1312
	falconPaddedSigSize  = 666
	falconMaxCompressed  = 752
)

// signer is one entry of a field-9 envelope.
type signer struct {
	alg          keyid.Algorithm
	signature    int
	revealPubKey int // fork B first spend of a PQ-native account
}

// sizeCase is one transaction shape the size model prices.
type sizeCase struct {
	Name    string   `json:"name"`
	signers []signer // nil means the legacy field-2 ed25519 signature
}

// sizeRow is the size model's answer for one shape.
type sizeRow struct {
	Name          string  `json:"name"`
	TxBytes       int     `json:"txBytes"`
	EnvelopeBytes int     `json:"envelopeBytes"`
	VsLegacy      float64 `json:"vsLegacy"`
	TxsPerBulk    int     `json:"txsPerBulk"`
	// GossipMBPerSec is the transaction bytes a node receives per second
	// when every block is full, before any gossip fan-out.
	GossipMBPerSec float64 `json:"gossipMBPerSecAtFullBlocks"`
	EnvelopeFeeKLV float64 `json:"envelopeFeeKlvAtFeePerDataByte"`
}

func sizeCases() []sizeCase {
	ed := signer{alg: keyid.Ed25519, signature: ed25519SignatureSize}
	ml := signer{alg: keyid.MLDSA44, signature: mldsa44SignatureSize}
	fa := signer{alg: keyid.Falcon512Round3, signature: falconPaddedSigSize}
	ten := make([]signer, 10)
	for i := range ten {
		ten[i] = ml
	}

	return []sizeCase{
		{Name: "ed25519, legacy field 2 (today)"},
		{Name: "ed25519 in the envelope", signers: []signer{ed}},
		{Name: "ML-DSA-44", signers: []signer{ml}},
		{Name: "hybrid ed25519 + ML-DSA-44", signers: []signer{ed, ml}},
		{Name: "Falcon-512 padded", signers: []signer{fa}},
		{Name: "Falcon-512 compressed, worst case", signers: []signer{{alg: keyid.Falcon512Round3, signature: falconMaxCompressed}}},
		{Name: "hybrid ed25519 + Falcon-512", signers: []signer{ed, fa}},
		{Name: "PQ-native first spend, ML-DSA-44 (fork B)", signers: []signer{{alg: keyid.MLDSA44, signature: mldsa44SignatureSize, revealPubKey: mldsa44PublicKeySize}}},
		{Name: "10 ML-DSA-44 signers (multisig cap)", signers: ten},
	}
}

// transferRaw is a one-contract KLV transfer with realistic field sizes.
func transferRaw() (*transaction.Transaction_Raw, error) {
	param, err := anypb.New(&transaction.TransferContract{
		ToAddress: make([]byte, 32),
		Amount:    1_000_000_000,
	})
	if err != nil {
		return nil, err
	}

	return &transaction.Transaction_Raw{
		Nonce:        123_456,
		Sender:       make([]byte, 32),
		Contract:     []*transaction.TXContract{{Type: transaction.TXContract_TransferContractType, Parameter: param}},
		KAppFee:      500_000,
		BandwidthFee: 1_000_000,
		Version:      1,
		ChainID:      []byte("100"),
	}, nil
}

func sizeModel() ([]sizeRow, error) {
	raw, err := transferRaw()
	if err != nil {
		return nil, err
	}
	unsigned, err := proto.Marshal(&transaction.Transaction{RawData: raw})
	if err != nil {
		return nil, err
	}

	cases := sizeCases()
	rows := make([]sizeRow, 0, len(cases))
	var legacy int
	for _, c := range cases {
		envelope := encodeSignatures(c.signers)
		row := priceShape(c.Name, len(unsigned)+len(envelope), len(envelope))
		if c.signers == nil {
			legacy = row.TxBytes
		}
		row.VsLegacy = float64(row.TxBytes) / float64(legacy)
		rows = append(rows, row)
	}

	return rows, nil
}

func priceShape(name string, txBytes, envelopeBytes int) sizeRow {
	// The node packs bulks with SimpleDataPacker, which caps the sum of raw tx
	// lengths below bulkBytes and then compresses the batch: framing is not counted.
	return sizeRow{
		Name:           name,
		TxBytes:        txBytes,
		EnvelopeBytes:  envelopeBytes,
		TxsPerBulk:     (bulkBytes - 1) / txBytes,
		GossipMBPerSec: float64(maxTxsPerBlock*txBytes) / 1e6 * 1000 / slotMillis,
		EnvelopeFeeKLV: float64(envelopeBytes*feePerDataByte) / klvUnit,
	}
}

// encodeSignatures encodes the legacy field 2 (nil signers) or the field-9
// envelope, as it would sit inside the Transaction message.
func encodeSignatures(signers []signer) []byte {
	if signers == nil {
		return appendBytesField(nil, txFieldSignature, ed25519SignatureSize)
	}
	var out []byte
	for _, s := range signers {
		var entry []byte
		if s.alg != keyid.Ed25519 {
			entry = protowire.AppendTag(entry, sigFieldAlgorithm, protowire.VarintType)
			entry = protowire.AppendVarint(entry, uint64(s.alg))
		}
		entry = appendBytesField(entry, sigFieldKeyID, keyid.Size)
		entry = appendBytesField(entry, sigFieldSignature, s.signature)
		if s.revealPubKey > 0 {
			entry = appendBytesField(entry, sigFieldPublicKey, s.revealPubKey)
		}
		out = protowire.AppendTag(out, txFieldSignatures, protowire.BytesType)
		out = protowire.AppendBytes(out, entry)
	}

	return out
}

func appendBytesField(b []byte, field protowire.Number, size int) []byte {
	b = protowire.AppendTag(b, field, protowire.BytesType)

	return protowire.AppendBytes(b, make([]byte, size))
}
