package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"

	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/crypto/signing/pqsig"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/tools/marshal"
)

// Signature sizes the vectors use. They are the sizes the fork A rules will require, but
// the bytes are filler: these rows pin the encoding, not a valid signature.
const (
	ed25519SignatureSize = 64
	mldsa44SignatureSize = 2420
)

// Public keys come from these key id vector rows, so the two files describe the same keys.
const (
	ed25519Row = "Ed25519, RFC 8032 test 1"
	mldsa44Row = "ML-DSA-44, seed 00..1f"
)

// The proof of possession comes from this row of the ML-DSA-44 signature vectors
const mldsa44ProofRow = "proof of possession, " + mldsa44Row

type keyIDFile struct {
	Vectors []struct {
		Name      string `json:"name"`
		Algorithm uint32 `json:"algorithm"`
		PublicKey string `json:"publicKey"`
		KeyID     string `json:"keyId"`
	} `json:"vectors"`
}

type signatureFile struct {
	Possession []struct {
		Name      string `json:"name"`
		Signature string `json:"signature"`
	} `json:"possession"`
}

type signer struct {
	algorithm keyid.Algorithm
	publicKey []byte
	keyID     []byte
}

type txSignatureVector struct {
	Name          string `json:"name"`
	Algorithm     uint32 `json:"algorithm"`
	AlgorithmName string `json:"algorithmName"`
	KeyID         string `json:"keyId"`
	Signature     string `json:"signature"`
	Encoded       string `json:"encoded"`
}

type envelopeVector struct {
	Name    string   `json:"name"`
	Signers []string `json:"signers"`
	Encoded string   `json:"encoded"`
}

type accKeyVector struct {
	Name          string `json:"name"`
	Address       string `json:"address"`
	Weight        int64  `json:"weight"`
	Algorithm     uint32 `json:"algorithm"`
	AlgorithmName string `json:"algorithmName"`
	PublicKey     string `json:"publicKey"`
	Proof         string `json:"proof"`
	Encoded       string `json:"encoded"`
}

type file struct {
	Description   string              `json:"description"`
	Version       int                 `json:"version"`
	EncodingNote  string              `json:"encodingNote"`
	SignatureNote string              `json:"signatureNote"`
	TxSignatures  []txSignatureVector `json:"txSignatures"`
	EnvelopeNote  string              `json:"envelopeNote"`
	Envelopes     []envelopeVector    `json:"envelopes"`
	AccKeyNote    string              `json:"accKeyNote"`
	AccKeys       []accKeyVector      `json:"accKeys"`
}

// filler returns n bytes counting up from 0 (mod 256), so a truncated or shifted
// signature is easy to spot in a hex dump.
func filler(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i)
	}
	return b
}

func loadSigners(path string) (ed, ml signer, err error) {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return ed, ml, err
	}
	var f keyIDFile
	if err = json.Unmarshal(data, &f); err != nil {
		return ed, ml, at(path, err)
	}

	found := map[string]signer{}
	for _, v := range f.Vectors {
		if v.Name != ed25519Row && v.Name != mldsa44Row {
			continue
		}
		s, err := signerFromRow(v.Algorithm, v.PublicKey, v.KeyID)
		if err != nil {
			return ed, ml, at(v.Name, err)
		}
		found[v.Name] = s
	}
	var ok1, ok2 bool
	ed, ok1 = found[ed25519Row]
	ml, ok2 = found[mldsa44Row]
	if !ok1 || !ok2 {
		return ed, ml, fmt.Errorf("%s: rows %q and %q are required", path, ed25519Row, mldsa44Row)
	}
	return ed, ml, nil
}

// signerFromRow decodes a key id vector row and checks its key id against keyid.KeyID,
// so the envelope vectors can never carry a key id the reference would not produce.
func signerFromRow(alg uint32, pkHex, idHex string) (signer, error) {
	pk, err := hex.DecodeString(pkHex)
	if err != nil {
		return signer{}, err
	}
	want, err := hex.DecodeString(idHex)
	if err != nil {
		return signer{}, err
	}
	id, err := keyid.KeyID(keyid.Algorithm(alg), pk)
	if err != nil {
		return signer{}, err
	}
	if !bytes.Equal(id, want) {
		return signer{}, fmt.Errorf("key id %x does not match keyid.KeyID %x", want, id)
	}
	return signer{algorithm: keyid.Algorithm(alg), publicKey: pk, keyID: id}, nil
}

// at says which file or row an error comes from
func at(where string, err error) error {
	return fmt.Errorf("%s: %w", where, err)
}

// loadProof reads the signer's proof of possession and checks it as registration does, so the
// account key row can never carry a proof the chain would refuse.
func loadProof(path string, s signer) ([]byte, error) {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	var f signatureFile
	if err = json.Unmarshal(data, &f); err != nil {
		return nil, at(path, err)
	}

	for _, v := range f.Possession {
		if v.Name != mldsa44ProofRow {
			continue
		}
		proof, err := hex.DecodeString(v.Signature)
		if err != nil {
			return nil, at(v.Name, err)
		}
		message, err := keyid.PossessionMessage(s.keyID)
		if err != nil {
			return nil, err
		}
		if err = pqsig.VerifyProof(s.algorithm, s.publicKey, message, proof); err != nil {
			return nil, at(v.Name, err)
		}
		return proof, nil
	}
	return nil, fmt.Errorf("%s: row %q is required", path, mldsa44ProofRow)
}

func (s signer) name() string {
	return s.algorithm.String()
}

// wireAlgorithm is the signer's algorithm as the proto enum. Only registry ids reach it
// (signerFromRow checks them with keyid.KeyID), and those fit an int32.
func (s signer) wireAlgorithm() transaction.SignatureAlgorithm {
	if s.algorithm > math.MaxInt32 {
		panic(fmt.Sprintf("algorithm %d does not fit the proto enum", uint32(s.algorithm)))
	}
	return transaction.SignatureAlgorithm(s.algorithm)
}

// rowName is the name of the signer's txSignatures row, which envelope rows refer to.
func (s signer) rowName() string {
	return s.name() + " signer"
}

func (s signer) txSignature(sigSize int) *transaction.TxSignature {
	return &transaction.TxSignature{Algorithm: s.wireAlgorithm(), KeyId: s.keyID, Signature: filler(sigSize)}
}

func encode(m *marshal.ProtoMarshalizer, msg interface{}) (string, error) {
	data, err := m.Marshal(msg)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(data), nil
}

func generate(keyIDVectors, signatureVectors string) ([]byte, error) {
	ed, ml, err := loadSigners(keyIDVectors)
	if err != nil {
		return nil, err
	}
	proof, err := loadProof(signatureVectors, ml)
	if err != nil {
		return nil, err
	}
	m := &marshal.ProtoMarshalizer{}

	f := file{
		Description: "KleverChain signature envelope serialization vectors (KLC-3128). Shared by klever-go, kos-rs, " +
			"Klever Connect and the C# SDK. Rows are append-only.",
		Version: 1,
		EncodingNote: "Protobuf (proto3) as the node encodes it: fields in ascending field-number order, zero values " +
			"and empty bytes left out. algorithm 0 (Ed25519) is therefore never encoded. Transaction.Signatures is " +
			"field 9; TxSignature is {algorithm = 1 (varint), keyId = 2, signature = 3, publicKey = 4}. " +
			"Neither field 2 nor field 9 is part of the transaction hash, which covers RawData (field 1) only. " +
			"All byte strings are lowercase hex.",
		SignatureNote: "These rows pin the encoding only. Each signature is filler of the exact size its algorithm " +
			"uses (bytes 00, 01, 02, ... mod 256), not a valid signature. Public keys and key ids are the key id " +
			"vector rows '" + ed25519Row + "' and '" + mldsa44Row + "'.",
		EnvelopeNote: "encoded is a Transaction message holding only field 9. In a full transaction the same bytes " +
			"follow fields 1 to 8. A transaction uses field 2 (legacy Ed25519 signatures) or field 9, never both.",
		AccKeyNote: "AccKey in UpdateAccountPermissionContract: {address = 1, weight = 2 (varint), algorithm = 3 (varint), " +
			"publicKey = 4, proof = 5}. From PQSignaturesV1 on, a signer that is not Ed25519 carries its public key and its " +
			"proof of possession when the account doesn't store the key yet, on one of its listings in the update; any other " +
			"listing names the key by its address alone. An account that doesn't store the key can register each of these " +
			"rows as it is. The proof is the row '" + mldsa44ProofRow + "' of mldsa44_signature_vectors.json. The " +
			"account-state Key message encodes fields 1 to 3 the same way (algorithm as uint32) and a stored signer sets no " +
			"other field, so it is these bytes without the public key and the proof.",
	}

	if err = f.addTxSignatures(m, ed, ml); err != nil {
		return nil, err
	}
	if err = f.addEnvelopes(m, ed, ml); err != nil {
		return nil, err
	}
	if err = f.addAccKeys(m, ed, ml, proof); err != nil {
		return nil, err
	}

	out, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

func (f *file) addTxSignatures(m *marshal.ProtoMarshalizer, ed, ml signer) error {
	for _, tc := range []struct {
		s    signer
		size int
	}{{ed, ed25519SignatureSize}, {ml, mldsa44SignatureSize}} {
		sig := tc.s.txSignature(tc.size)
		encoded, err := encode(m, sig)
		if err != nil {
			return err
		}
		f.TxSignatures = append(f.TxSignatures, txSignatureVector{
			Name:          tc.s.rowName(),
			Algorithm:     uint32(tc.s.algorithm),
			AlgorithmName: tc.s.name(),
			KeyID:         hex.EncodeToString(sig.KeyId),
			Signature:     hex.EncodeToString(sig.Signature),
			Encoded:       encoded,
		})
	}
	return nil
}

func (f *file) addEnvelopes(m *marshal.ProtoMarshalizer, ed, ml signer) error {
	for _, tc := range []struct {
		name    string
		signers []*transaction.TxSignature
		names   []string
	}{
		{"one Ed25519 signer in the envelope", []*transaction.TxSignature{ed.txSignature(ed25519SignatureSize)},
			[]string{ed.rowName()}},
		{"hybrid: Ed25519 and ML-DSA-44 signers", []*transaction.TxSignature{
			ed.txSignature(ed25519SignatureSize), ml.txSignature(mldsa44SignatureSize),
		}, []string{ed.rowName(), ml.rowName()}},
	} {
		encoded, err := encode(m, &transaction.Transaction{Signatures: tc.signers})
		if err != nil {
			return err
		}
		f.Envelopes = append(f.Envelopes, envelopeVector{Name: tc.name, Signers: tc.names, Encoded: encoded})
	}
	return nil
}

func (f *file) addAccKeys(m *marshal.ProtoMarshalizer, ed, ml signer, proof []byte) error {
	for _, tc := range []struct {
		name string
		s    signer
		key  *transaction.AccKey
	}{
		{"Ed25519 signer, as registered today", ed, &transaction.AccKey{Address: ed.keyID, Weight: 1}},
		{"ML-DSA-44 signer with its public key and proof of possession", ml, &transaction.AccKey{
			Address: ml.keyID, Weight: 1, Algorithm: ml.wireAlgorithm(), PublicKey: ml.publicKey, Proof: proof,
		}},
	} {
		encoded, err := encode(m, tc.key)
		if err != nil {
			return err
		}
		f.AccKeys = append(f.AccKeys, accKeyVector{
			Name:          tc.name,
			Address:       hex.EncodeToString(tc.key.Address),
			Weight:        tc.key.Weight,
			Algorithm:     uint32(tc.s.algorithm),
			AlgorithmName: tc.s.name(),
			PublicKey:     hex.EncodeToString(tc.key.PublicKey),
			Proof:         hex.EncodeToString(tc.key.Proof),
			Encoded:       encoded,
		})
	}
	return nil
}
