package main

import (
	"bytes"
	"crypto/mldsa"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/crypto/signing/mldsa44"
)

// The key id vector rows whose seeds the signatures are made with
var seedRows = []string{
	"ML-DSA-44, all-zero seed",
	"ML-DSA-44, seed 00..1f",
	"ML-DSA-44, seed SHA-256(\"klever keyid vector ML-DSA-44 #3\")",
}

const randomizedRow = "randomized signature, seed 00..1f, message 00..1f"

// Error classes an invalid row expects
const (
	errSignature = "invalid_signature"
	errPublicKey = "invalid_public_key"
)

type keyIDFile struct {
	Vectors []struct {
		Name      string `json:"name"`
		Algorithm uint32 `json:"algorithm"`
		Seed      string `json:"seed"`
		PublicKey string `json:"publicKey"`
	} `json:"vectors"`
}

type vector struct {
	Name      string `json:"name"`
	KeyIDRow  string `json:"keyIdRow,omitempty"`
	PublicKey string `json:"publicKey"`
	Message   string `json:"message"`
	Signature string `json:"signature"`
	Error     string `json:"error,omitempty"`
}

type file struct {
	Description  string   `json:"description"`
	Version      int      `json:"version"`
	Algorithm    uint32   `json:"algorithm"`
	Context      string   `json:"context"`
	SigningNote  string   `json:"signingNote"`
	ValidNote    string   `json:"validNote"`
	Valid        []vector `json:"valid"`
	RandomNote   string   `json:"randomizedNote"`
	Randomized   []vector `json:"randomized"`
	InvalidNote  string   `json:"invalidNote"`
	Invalid      []vector `json:"invalid"`
	PendingNote  string   `json:"pendingNote"`
	IndependNote string   `json:"independentCheckNote"`
}

// messages stand in for 32-byte transaction hashes, one per seed
var messages = [][]byte{
	make([]byte, 32),
	counting(32),
	bytes.Repeat([]byte{0xff}, 32),
}

func counting(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i)
	}
	return b
}

type key struct {
	row     string
	private *mldsa.PrivateKey
	public  []byte
}

func loadKeys(path string) ([]key, error) {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	var f keyIDFile
	if err = json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}

	keys := make([]key, 0, len(seedRows))
	for _, name := range seedRows {
		k, err := keyFromRows(f, name)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		keys = append(keys, k)
	}
	return keys, nil
}

func keyFromRows(f keyIDFile, name string) (key, error) {
	for _, v := range f.Vectors {
		if v.Name != name {
			continue
		}
		if keyid.Algorithm(v.Algorithm) != keyid.MLDSA44 {
			return key{}, fmt.Errorf("row %q is not ML-DSA-44", name)
		}
		seed, err := hex.DecodeString(v.Seed)
		if err != nil {
			return key{}, fmt.Errorf("row %q seed: %w", name, err)
		}
		private, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), seed)
		if err != nil {
			return key{}, fmt.Errorf("row %q seed: %w", name, err)
		}
		public := private.PublicKey().Bytes()
		if hex.EncodeToString(public) != v.PublicKey {
			return key{}, fmt.Errorf("row %q: the seed does not generate the listed public key", name)
		}
		return key{row: name, private: private, public: public}, nil
	}
	return key{}, fmt.Errorf("row %q is required", name)
}

func sign(k key, message []byte, context string) ([]byte, error) {
	return k.private.SignDeterministic(message, &mldsa.Options{Context: context})
}

func row(name string, k key, message, signature []byte, errClass string) vector {
	return vector{
		Name:      name,
		KeyIDRow:  k.row,
		PublicKey: hex.EncodeToString(k.public),
		Message:   hex.EncodeToString(message),
		Signature: hex.EncodeToString(signature),
		Error:     errClass,
	}
}

func validRows(keys []key) ([]vector, error) {
	rows := make([]vector, 0, len(keys))
	for i, k := range keys {
		signature, err := sign(k, messages[i], mldsa44.Context)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row(fmt.Sprintf("deterministic, %s", k.row), k, messages[i], signature, ""))
	}
	return rows, nil
}

// randomizedRows keeps the randomized signature already published, after checking that it
// still verifies, or makes one when there is none
func randomizedRows(k key, existing []byte) ([]vector, error) {
	message := messages[1]
	if len(existing) > 0 {
		var f file
		if err := json.Unmarshal(existing, &f); err != nil {
			return nil, fmt.Errorf("existing vectors: %w", err)
		}
		for _, v := range f.Randomized {
			if v.Name != randomizedRow {
				continue
			}
			signature, err := hex.DecodeString(v.Signature)
			if err != nil {
				return nil, fmt.Errorf("existing randomized row: %w", err)
			}
			if err = mldsa44.Verify(k.public, message, signature); err != nil {
				return nil, fmt.Errorf("existing randomized row: %w", err)
			}
			return []vector{row(randomizedRow, k, message, signature, "")}, nil
		}
	}

	signature, err := k.private.Sign(nil, message, &mldsa.Options{Context: mldsa44.Context})
	if err != nil {
		return nil, err
	}
	return []vector{row(randomizedRow, k, message, signature, "")}, nil
}

func invalidRows(keys []key) ([]vector, error) {
	k, other := keys[1], keys[2]
	message := messages[1]

	good, err := sign(k, message, mldsa44.Context)
	if err != nil {
		return nil, err
	}
	noContext, err := sign(k, message, "")
	if err != nil {
		return nil, err
	}
	otherContext, err := sign(k, message, "klever-tx-v2")
	if err != nil {
		return nil, err
	}

	flippedSignature := bytes.Clone(good)
	flippedSignature[100] ^= 0x01
	flippedMessage := bytes.Clone(message)
	flippedMessage[0] ^= 0x01

	shortKey := key{row: k.row, public: k.public[:mldsa44.PublicKeySize-1]}

	return []vector{
		row("signed with the empty context", k, message, noContext, errSignature),
		row("signed with another context (\"klever-tx-v2\")", k, message, otherContext, errSignature),
		row("one bit of the signature flipped", k, message, flippedSignature, errSignature),
		row("one bit of the message flipped", k, flippedMessage, good, errSignature),
		row("signature one byte short (2,419 bytes)", k, message, good[:mldsa44.SignatureSize-1], errSignature),
		row("signature one byte long (2,421 bytes)", k, message, append(bytes.Clone(good), 0), errSignature),
		row("verified against another seed's public key", other, message, good, errSignature),
		row("public key one byte short (1,311 bytes)", shortKey, message, good, errPublicKey),
	}, nil
}

// generate builds the vectors from the key id vectors at keyIDPath. existing is the file being
// replaced, or nil; its randomized row is kept.
func generate(keyIDPath string, existing []byte) ([]byte, error) {
	keys, err := loadKeys(keyIDPath)
	if err != nil {
		return nil, err
	}

	valid, err := validRows(keys)
	if err != nil {
		return nil, err
	}
	randomized, err := randomizedRows(keys[1], existing)
	if err != nil {
		return nil, err
	}
	invalid, err := invalidRows(keys)
	if err != nil {
		return nil, err
	}

	f := file{
		Description: "KleverChain ML-DSA-44 transaction signature vectors (KLC-2925). Shared by klever-go, kos-rs, " +
			"Klever Connect and the C# SDK. Generated by cmd/mldsavectors from the ML-DSA-44 seeds in keyid_vectors.json. " +
			"Rows are append-only.",
		Version:   1,
		Algorithm: uint32(keyid.MLDSA44),
		Context:   mldsa44.Context,
		SigningNote: "Pure ML-DSA-44 (FIPS 204, final), never HashML-DSA. The message is the 32-byte transaction hash, " +
			"signed as is with the context string above (FIPS 204 ctx, " + fmt.Sprint(len(mldsa44.Context)) + " bytes). " +
			"Public key 1,312 bytes, signature 2,420 bytes. All byte strings are lowercase hex.",
		ValidNote: "Deterministic signatures (FIPS 204 with rnd = 0), so a signer can reproduce them byte for byte. " +
			"keyIdRow names the key id vector row the key comes from. Each must verify.",
		Valid:      valid,
		RandomNote: "A hedged (randomized) signature. Signers needn't reproduce it; verifiers must accept it.",
		Randomized: randomized,
		InvalidNote: "Each must fail. error is the class: invalid_signature (wrong context, altered bytes, " +
			"wrong size, wrong key) or invalid_public_key (wrong size).",
		Invalid: invalid,
		PendingNote: "No HashML-DSA row: Go's crypto/mldsa can't make one. A verifier must never accept HashML-DSA, " +
			"because it signs a different message representative.",
		IndependNote: "Checked with github.com/cloudflare/circl in cmd/sigbench: it accepts every valid and " +
			"randomized row, rejects every invalid row, and re-signs each deterministic row to the same bytes " +
			"(TestMLDSA44Vectors_VerifyWithCIRCL, TestMLDSA44Vectors_CIRCLSignsTheSameBytes).",
	}

	out, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}
