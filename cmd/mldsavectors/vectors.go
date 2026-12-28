package main

import (
	"bytes"
	"crypto"
	"crypto/mldsa"
	"crypto/sha3"
	"crypto/sha512"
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
	KeyID     string `json:"keyId,omitempty"`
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
	PossessNote  string   `json:"possessionNote"`
	ProofContext string   `json:"possessionContext"`
	Possession   []vector `json:"possession"`
	PossessBad   []vector `json:"possessionInvalid"`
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
// still verifies. It makes one only when there is no existing file.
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
		return nil, fmt.Errorf("existing vectors have no row %q: published rows are append-only", randomizedRow)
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

	preHashed, err := signHashMLDSA(k, message, mldsa44.Context, good)
	if err != nil {
		return nil, err
	}

	malformed, err := malformedRows(k, message, good)
	if err != nil {
		return nil, err
	}

	return append([]vector{
		row("signed with the empty context", k, message, noContext, errSignature),
		row("signed with another context (\"klever-tx-v2\")", k, message, otherContext, errSignature),
		row("one bit of the signature flipped", k, message, flippedSignature, errSignature),
		row("one bit of the message flipped", k, flippedMessage, good, errSignature),
		row("signature one byte short (2,419 bytes)", k, message, good[:mldsa44.SignatureSize-1], errSignature),
		row("signature one byte long (2,421 bytes)", k, message, append(bytes.Clone(good), 0), errSignature),
		row("verified against another seed's public key", other, message, good, errSignature),
		row("public key one byte short (1,311 bytes)", shortKey, message, good, errPublicKey),
		row("HashML-DSA (SHA-512) signature, same key, message and context", k, message, preHashed, errSignature),
	}, malformed...), nil
}

// An ML-DSA-44 signature is the 32-byte challenge hash, the response z (4 polynomials of 256
// coefficients, 18 bits each) and the hint: 80 slots that list the hint's indices in increasing
// order for each of 4 polynomials, unused ones zero, then the running count after each polynomial.
const (
	responseStart = 32
	hintStart     = responseStart + 4*256*18/8
	hintSlots     = 80
	hintCounts    = hintStart + hintSlots
)

// malformedRows are signatures of the right size that hold a response above FIPS 204's bound or a hint
// it refuses to decode, each made from a good signature. The response and hint count rows also fail
// the challenge hash, so they don't prove that a verifier checks those two bounds.
func malformedRows(k key, message, good []byte) ([]vector, error) {
	first, used := int(good[hintCounts]), int(good[mldsa44.SignatureSize-1])
	if first < 2 || used == int(good[mldsa44.SignatureSize-2]) || used >= hintSlots {
		return nil, fmt.Errorf("row %q: the signature's hint has no two indices to swap, none to repeat or no free slot", k.row)
	}

	largeResponse := bytes.Clone(good)
	largeResponse[responseStart], largeResponse[responseStart+1] = 0, 0
	largeResponse[responseStart+2] &^= 0x03 // the first 18 bits: z = 2^17, above the bound

	unordered := bytes.Clone(good)
	unordered[hintStart], unordered[hintStart+1] = good[hintStart+1], good[hintStart]

	usedPadding := bytes.Clone(good)
	usedPadding[hintStart+used] = 1

	overCount := bytes.Clone(good)
	overCount[mldsa44.SignatureSize-1] = hintSlots + 1

	repeated := bytes.Clone(good)
	repeated[hintStart+used] = good[hintStart+used-1]
	repeated[mldsa44.SignatureSize-1]++

	return []vector{
		row("malformed: a response coefficient out of range", k, message, largeResponse, errSignature),
		row("malformed: hint indices out of order", k, message, unordered, errSignature),
		row("malformed: an unused hint slot is not zero", k, message, usedPadding, errSignature),
		row("malformed: hint count above 80", k, message, overCount, errSignature),
		row("malformed: a hint index repeated", k, message, repeated, errSignature),
	}, nil
}

// possessionRows signs each key's possession message, and makes proofs that must fail: by another
// key, over another key's message, without a context, and with the transaction context
func possessionRows(keys []key) ([]vector, []vector, error) {
	valid := make([]vector, 0, len(keys))
	messages := make([][]byte, 0, len(keys))
	for _, k := range keys {
		row, message, err := possessionRow(k)
		if err != nil {
			return nil, nil, err
		}
		valid = append(valid, row)
		messages = append(messages, message)
	}

	k, other := keys[1], keys[2]
	byOther, err := sign(other, messages[1], mldsa44.ProofContext)
	if err != nil {
		return nil, nil, err
	}
	otherMessage, err := sign(k, messages[2], mldsa44.ProofContext)
	if err != nil {
		return nil, nil, err
	}
	noContext, err := sign(k, messages[1], "")
	if err != nil {
		return nil, nil, err
	}
	txContext, err := sign(k, messages[1], mldsa44.Context)
	if err != nil {
		return nil, nil, err
	}

	keyID := valid[1].KeyID
	invalid := []vector{
		possessionInvalid("proof made by another seed's key", k, keyID, messages[1], byOther),
		possessionInvalid("proof over another key's possession message", k, keyID, messages[1], otherMessage),
		possessionInvalid("proof signed with the empty context", k, keyID, messages[1], noContext),
		possessionInvalid("proof signed with the transaction context", k, keyID, messages[1], txContext),
	}
	return valid, invalid, nil
}

func possessionRow(k key) (vector, []byte, error) {
	id, err := keyid.KeyID(keyid.MLDSA44, k.public)
	if err != nil {
		return vector{}, nil, err
	}
	message, err := keyid.PossessionMessage(id)
	if err != nil {
		return vector{}, nil, err
	}
	proof, err := sign(k, message, mldsa44.ProofContext)
	if err != nil {
		return vector{}, nil, err
	}
	row := row("proof of possession, "+k.row, k, message, proof, "")
	row.KeyID = hex.EncodeToString(id)
	return row, message, nil
}

func possessionInvalid(name string, k key, keyID string, message, signature []byte) vector {
	r := row(name, k, message, signature, errSignature)
	r.KeyID = keyID
	return r
}

// sha512OID is the DER encoding of SHA-512's object identifier, as HashML-DSA puts it in M'
var sha512OID = []byte{0x06, 0x09, 0x60, 0x86, 0x48, 0x01, 0x65, 0x03, 0x04, 0x02, 0x03}

// externalMu is FIPS 204's message representative mu = SHAKE256(SHAKE256(pk, 64) || M', 64)
func externalMu(publicKey, mPrime []byte) []byte {
	h := sha3.NewSHAKE256()
	_, _ = h.Write(sha3.SumSHAKE256(publicKey, 64))
	_, _ = h.Write(mPrime)
	mu := make([]byte, 64)
	_, _ = h.Read(mu)
	return mu
}

// signHashMLDSA makes a deterministic HashML-DSA signature with SHA-512 (FIPS 204 Algorithm 4),
// through crypto/mldsa's external-mu signing. To show the mu is built right, it first rebuilds the
// pure signature, M' = 0 || len(ctx) || ctx || M, and checks it matches pure.
func signHashMLDSA(k key, message []byte, context string, pure []byte) ([]byte, error) {
	if len(context) > 255 {
		return nil, fmt.Errorf("context is %d bytes, FIPS 204 allows 255", len(context))
	}
	header := []byte{0, byte(len(context))} //nolint:gosec // G115: bounded to 255 just above
	header = append(header, context...)

	rebuilt, err := k.private.SignDeterministic(externalMu(k.public, append(bytes.Clone(header), message...)), crypto.MLDSAMu)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(rebuilt, pure) {
		return nil, fmt.Errorf("external mu does not reproduce the pure signature")
	}

	digest := sha512.Sum512(message)
	header[0] = 1
	mPrime := append(append(header, sha512OID...), digest[:]...)
	return k.private.SignDeterministic(externalMu(k.public, mPrime), crypto.MLDSAMu)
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
	possession, possessionBad, err := possessionRows(keys)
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
			"wrong size, wrong key, HashML-DSA, malformed signature) or invalid_public_key (wrong size). The HashML-DSA row " +
			"signs SHA-512 of the message (FIPS 204 Algorithm 4); a verifier must never accept it. The malformed rows have " +
			"the right size but hold a response above FIPS 204's bound or a hint it refuses to decode. The response and " +
			"hint count rows also fail the challenge hash, so refusing them doesn't prove that a verifier checks those bounds.",
		Invalid: invalid,
		PossessNote: "Proofs of possession, carried in AccKey.proof when an UpdateAccountPermission adds the key. " +
			"message is keyid.PossessionMessage(keyId) = BLAKE2b-256(\"" + keyid.PossessionDomain + "\" ‖ keyId); " +
			"the key signs it as pure ML-DSA-44 with possessionContext as the FIPS 204 context, never the transaction " +
			"context above, so a proof can never pass as a transaction signature or the reverse. possession rows " +
			"must verify, possessionInvalid rows must fail as invalid_signature.",
		ProofContext: mldsa44.ProofContext,
		Possession:   possession,
		PossessBad:   possessionBad,
		IndependNote: "Checked by hand with github.com/cloudflare/circl whenever the file changes (cmd/sigbench, " +
			"TestMLDSA44Vectors_*): it accepts every valid, randomized and possession row, rejects every invalid and " +
			"possessionInvalid row, finds each " +
			"invalid row but the HashML-DSA one a single defect away from a good signature, and re-signs each " +
			"deterministic row to the same bytes. Neither CIRCL nor liboqs offers HashML-DSA, so that row has no " +
			"second-implementation check: it is made by Go's external-mu signing, whose message representative is " +
			"checked by rebuilding the pure signature the same way. " +
			"crypto/signing/mldsa44 pins the file's SHA-256, so a change can't land unnoticed.",
	}

	out, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}
