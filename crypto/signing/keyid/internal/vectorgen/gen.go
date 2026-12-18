//go:build go1.27

// Package vectorgen builds the shared key id test vectors (testdata/keyid_vectors.json).
//
// It needs Go 1.27 for crypto/mldsa, so the build constraint keeps it out of
// builds on older toolchains. Regenerate from the repository root with:
//
//	go run ./crypto/signing/keyid/internal/vectorgen/cmd/vectorgen -o crypto/signing/keyid/testdata/keyid_vectors.json
//
// The vectors are consensus data: once published, a change to a row under
// "vectors" or "invalid" is a breaking change for every wallet and SDK. Only
// add rows there. Rows under "pending" describe the registry as it stands at
// this file's version and change when a fork extends it; such a change bumps
// the version.
package vectorgen

import (
	"bytes"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/klever-io/klever-go/crypto/pubkeyConverter"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
)

type vector struct {
	Name          string `json:"name"`
	Algorithm     uint32 `json:"algorithm"`
	AlgorithmName string `json:"algorithmName"`
	Seed          string `json:"seed,omitempty"`
	PublicKey     string `json:"publicKey"`
	KeyID         string `json:"keyId"`
	Address       string `json:"address"`
}

type invalidVector struct {
	Name      string `json:"name"`
	Algorithm uint32 `json:"algorithm"`
	PublicKey string `json:"publicKey"`
	Error     string `json:"error"`
}

type file struct {
	Description string          `json:"description"`
	Version     int             `json:"version"`
	Formula     string          `json:"formula"`
	Domain      string          `json:"domain"`
	Hash        string          `json:"hash"`
	AddressHRP  string          `json:"addressHrp"`
	SeedNote    string          `json:"seedNote"`
	ErrorNote   string          `json:"errorNote"`
	Vectors     []vector        `json:"vectors"`
	Invalid     []invalidVector `json:"invalid"`
	PendingNote string          `json:"pendingNote"`
	Pending     []invalidVector `json:"pending"`
}

// Generate returns the vector file's bytes.
func Generate() ([]byte, error) {
	converter, err := pubkeyConverter.NewBech32PubkeyConverter(keyid.Size)
	if err != nil {
		return nil, err
	}

	seq := make([]byte, 32)
	for i := range seq {
		seq[i] = byte(i)
	}
	labelled := sha256.Sum256([]byte("klever keyid vector ML-DSA-44 #3"))

	var vectors []vector
	add := func(name string, alg keyid.Algorithm, seed, pk []byte) error {
		id, errID := keyid.KeyID(alg, pk)
		if errID != nil {
			return fmt.Errorf("%s: %w", name, errID)
		}
		v := vector{
			Name:          name,
			Algorithm:     uint32(alg),
			AlgorithmName: alg.String(),
			PublicKey:     hex.EncodeToString(pk),
			KeyID:         hex.EncodeToString(id),
			Address:       converter.Encode(id),
		}
		if seed != nil {
			v.Seed = hex.EncodeToString(seed)
		}
		vectors = append(vectors, v)
		return nil
	}

	// Ed25519: the RFC 8032 section 7.1 test keys. The key id is the public key itself.
	for _, tc := range []struct{ name, seed, pk string }{
		{"Ed25519, RFC 8032 test 1", "9d61b19deffd5a60ba844af492ec2cc44449c5697b326919703bac031cae7f60", "d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a"},
		{"Ed25519, RFC 8032 test 2", "4ccd089b28ff96da9db6c346ec114e0f5b8a319f35aba624da8cf6ed4fb8a6fb", "3d4017c3e843895a92b70aa74d1b7ebc9c982ccf2ec4968cc0cd55f12af4660c"},
	} {
		seed, _ := hex.DecodeString(tc.seed)
		want, _ := hex.DecodeString(tc.pk)
		pk := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
		if !bytes.Equal(pk, want) {
			return nil, fmt.Errorf("%s: public key does not match RFC 8032", tc.name)
		}
		if err = add(tc.name, keyid.Ed25519, seed, pk); err != nil {
			return nil, err
		}
	}

	// ML-DSA: the public key comes from the 32-byte seed (FIPS 204 ML-DSA.KeyGen_internal, xi).
	for _, tc := range []struct {
		name   string
		alg    keyid.Algorithm
		params mldsa.Parameters
		seed   []byte
	}{
		{"ML-DSA-44, all-zero seed", keyid.MLDSA44, mldsa.MLDSA44(), make([]byte, 32)},
		{"ML-DSA-44, seed 00..1f", keyid.MLDSA44, mldsa.MLDSA44(), seq},
		{"ML-DSA-44, seed SHA-256(\"klever keyid vector ML-DSA-44 #3\")", keyid.MLDSA44, mldsa.MLDSA44(), labelled[:]},
		{"ML-DSA-65 (reserved id), seed 00..1f", keyid.MLDSA65, mldsa.MLDSA65(), seq},
		{"ML-DSA-87 (reserved id), seed 00..1f", keyid.MLDSA87, mldsa.MLDSA87(), seq},
	} {
		sk, errKey := mldsa.NewPrivateKey(tc.params, tc.seed)
		if errKey != nil {
			return nil, fmt.Errorf("%s: %w", tc.name, errKey)
		}
		if err = add(tc.name, tc.alg, tc.seed, sk.PublicKey().Bytes()); err != nil {
			return nil, err
		}
	}

	// Domain separation: the same 32 bytes as the first Ed25519 key, under SLH-DSA-SHA2-128s
	// (also a 32-byte public key), give a hashed key id instead of the identity.
	rfcPK, _ := hex.DecodeString("d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a")
	if err = add("SLH-DSA-SHA2-128s (reserved id), same bytes as Ed25519 RFC 8032 test 1: domain separation", keyid.SLHDSASHA2128s, nil, rfcPK); err != nil {
		return nil, err
	}

	// Permanent: a wrong size for an algorithm whose encoding is pinned stays wrong forever.
	invalid := []invalidVector{
		{Name: "Ed25519 public key one byte short", Algorithm: uint32(keyid.Ed25519), PublicKey: hex.EncodeToString(rfcPK[:31]), Error: "invalid_public_key_size"},
		{Name: "Ed25519 public key one byte long", Algorithm: uint32(keyid.Ed25519), PublicKey: hex.EncodeToString(append(append([]byte(nil), rfcPK...), 0)), Error: "invalid_public_key_size"},
		{Name: "ML-DSA-44 with a 32-byte public key", Algorithm: uint32(keyid.MLDSA44), PublicKey: hex.EncodeToString(rfcPK), Error: "invalid_public_key_size"},
		{Name: "ML-DSA-44 with an empty public key", Algorithm: uint32(keyid.MLDSA44), PublicKey: "", Error: "invalid_public_key_size"},
	}
	// Registry state at version 1: these outcomes change when a fork pins an encoding or adds an id.
	pending := []invalidVector{
		{Name: "unknown algorithm id 9", Algorithm: 9, PublicKey: hex.EncodeToString(rfcPK), Error: "unknown_algorithm"},
		{Name: "unknown algorithm id 4294967295", Algorithm: 0xffffffff, PublicKey: hex.EncodeToString(rfcPK), Error: "unknown_algorithm"},
		{Name: "FN-DSA-512: public key encoding not pinned yet", Algorithm: uint32(keyid.FNDSA512), PublicKey: hex.EncodeToString(rfcPK), Error: "format_not_pinned"},
		{Name: "FN-DSA-1024: public key encoding not pinned yet", Algorithm: uint32(keyid.FNDSA1024), PublicKey: hex.EncodeToString(rfcPK), Error: "format_not_pinned"},
		{Name: "WebAuthn-ES256: public key encoding not pinned yet", Algorithm: uint32(keyid.WebAuthnES256), PublicKey: hex.EncodeToString(rfcPK), Error: "format_not_pinned"},
		{Name: "Falcon-512-round3: public key encoding not pinned yet", Algorithm: uint32(keyid.Falcon512Round3), PublicKey: hex.EncodeToString(rfcPK), Error: "format_not_pinned"},
	}
	for _, iv := range append(append([]invalidVector(nil), invalid...), pending...) {
		pk, _ := hex.DecodeString(iv.PublicKey)
		if _, errID := keyid.KeyID(keyid.Algorithm(iv.Algorithm), pk); errID == nil {
			return nil, fmt.Errorf("invalid vector %q was accepted", iv.Name)
		}
	}

	f := file{
		Description: "KleverChain key id test vectors (KLC-3127). Shared by klever-go, kos-rs, Klever Connect and the C# SDK. Rows under vectors and invalid are append-only; see pendingNote for pending.",
		Version:     1,
		Formula:     "keyId(alg, pk) = pk if alg = 0 (Ed25519); otherwise BLAKE2b-256(domain || uint32_be(alg) || pk), where domain is its 12 ASCII bytes with no length prefix or terminator and uint32_be(alg) is 4 bytes, big-endian. address = bech32(addressHrp, keyId), classic bech32 (not bech32m). algorithm is an unsigned 32-bit integer; read it as uint32/uint, not a signed int.",
		Domain:      keyid.Domain,
		Hash:        "BLAKE2b with digest length parameter 32, unkeyed (BLAKE2b-256). Not BLAKE2b-512 truncated to 32 bytes, which gives different values.",
		AddressHRP:  "klv",
		SeedNote:    "seed is present for every Ed25519 and ML-DSA row and absent otherwise. Ed25519 seed: the RFC 8032 secret key. ML-DSA seed: the 32-byte FIPS 204 key-generation seed (xi). The SLH-DSA row has no seed: its publicKey is the Ed25519 RFC 8032 test 1 key, reused to show domain separation, not a generated SLH-DSA key. All byte strings are lowercase hex.",
		ErrorNote:   "error classes: unknown_algorithm (id outside the registry), format_not_pinned (registered id whose public-key encoding is not fixed yet, so no key id can be computed), invalid_public_key_size (wrong length for a pinned encoding).",
		PendingNote: "pending rows describe the registry at this version. A fork that pins an encoding or adds an id changes their outcome and bumps version; key SDK fixtures on version.",
		Pending:     pending,
		Vectors:     vectors,
		Invalid:     invalid,
	}

	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}
