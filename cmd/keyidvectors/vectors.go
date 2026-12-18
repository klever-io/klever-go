//go:build go1.27

package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/crypto/pubkeyConverter"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
)

// Error classes, as SDKs see them in the vector file.
const (
	errUnknownAlgorithm     = "unknown_algorithm"
	errFormatNotPinned      = "format_not_pinned"
	errInvalidPublicKeySize = "invalid_public_key_size"
)

// rfc8032Test1PK is the RFC 8032 section 7.1 test 1 public key. Besides its own row it is
// reused as filler bytes for the domain-separation and the rejected rows.
const rfc8032Test1PK = "d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a"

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
	Name          string `json:"name"`
	Algorithm     uint32 `json:"algorithm"`
	AlgorithmName string `json:"algorithmName,omitempty"`
	PublicKey     string `json:"publicKey"`
	Error         string `json:"error"`
}

// errorClasses maps each error class to the error KeyID must return for it.
var errorClasses = map[string]error{
	errUnknownAlgorithm:     keyid.ErrUnknownAlgorithm,
	errFormatNotPinned:      keyid.ErrPublicKeyFormatNotPinned,
	errInvalidPublicKeySize: keyid.ErrInvalidPublicKeySize,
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

// vectorBuilder computes rows and collects them in order.
type vectorBuilder struct {
	converter core.PubkeyConverter
	vectors   []vector
}

func (b *vectorBuilder) add(name string, alg keyid.Algorithm, seed, pk []byte) error {
	id, err := keyid.KeyID(alg, pk)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	v := vector{
		Name:          name,
		Algorithm:     uint32(alg),
		AlgorithmName: alg.String(),
		PublicKey:     hex.EncodeToString(pk),
		KeyID:         hex.EncodeToString(id),
		Address:       b.converter.Encode(id),
	}
	if seed != nil {
		v.Seed = hex.EncodeToString(seed)
	}
	b.vectors = append(b.vectors, v)
	return nil
}

// addEd25519 adds the RFC 8032 section 7.1 test keys. The key id is the public key itself.
func (b *vectorBuilder) addEd25519() error {
	for _, tc := range []struct{ name, seed, pk string }{
		{"Ed25519, RFC 8032 test 1", "9d61b19deffd5a60ba844af492ec2cc44449c5697b326919703bac031cae7f60", rfc8032Test1PK},
		{"Ed25519, RFC 8032 test 2", "4ccd089b28ff96da9db6c346ec114e0f5b8a319f35aba624da8cf6ed4fb8a6fb", "3d4017c3e843895a92b70aa74d1b7ebc9c982ccf2ec4968cc0cd55f12af4660c"},
	} {
		seed, _ := hex.DecodeString(tc.seed)
		want, _ := hex.DecodeString(tc.pk)
		pk := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
		if !bytes.Equal(pk, want) {
			return fmt.Errorf("%s: public key does not match RFC 8032", tc.name)
		}
		if err := b.add(tc.name, keyid.Ed25519, seed, pk); err != nil {
			return err
		}
	}
	return nil
}

// addMLDSA adds ML-DSA rows. The public key comes from the 32-byte seed
// (FIPS 204 ML-DSA.KeyGen_internal, xi).
func (b *vectorBuilder) addMLDSA() error {
	seq := make([]byte, 32)
	for i := range seq {
		seq[i] = byte(i)
	}
	labelled := sha256.Sum256([]byte("klever keyid vector ML-DSA-44 #3"))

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
		sk, err := mldsa.NewPrivateKey(tc.params, tc.seed)
		if err != nil {
			return fmt.Errorf("%s: %w", tc.name, err)
		}
		if err = b.add(tc.name, tc.alg, tc.seed, sk.PublicKey().Bytes()); err != nil {
			return err
		}
	}
	return nil
}

// addDomainSeparation adds the same 32 bytes as the first Ed25519 key under SLH-DSA-SHA2-128s
// (also a 32-byte public key): they give a hashed key id instead of the identity.
func (b *vectorBuilder) addDomainSeparation() error {
	pk, _ := hex.DecodeString(rfc8032Test1PK)
	return b.add("SLH-DSA-SHA2-128s (reserved id), same bytes as Ed25519 RFC 8032 test 1: domain separation", keyid.SLHDSASHA2128s, nil, pk)
}

// invalidRows are permanent: a wrong size for an algorithm whose encoding is pinned stays wrong forever.
func invalidRows() []invalidVector {
	pk, _ := hex.DecodeString(rfc8032Test1PK)
	return []invalidVector{
		{Name: "Ed25519 public key one byte short", Algorithm: uint32(keyid.Ed25519), PublicKey: hex.EncodeToString(pk[:31]), Error: errInvalidPublicKeySize},
		{Name: "Ed25519 public key one byte long", Algorithm: uint32(keyid.Ed25519), PublicKey: rfc8032Test1PK + "00", Error: errInvalidPublicKeySize},
		{Name: "ML-DSA-44 with a 32-byte public key", Algorithm: uint32(keyid.MLDSA44), PublicKey: rfc8032Test1PK, Error: errInvalidPublicKeySize},
		{Name: "ML-DSA-44 with an empty public key", Algorithm: uint32(keyid.MLDSA44), PublicKey: "", Error: errInvalidPublicKeySize},
	}
}

// pendingRows describe the registry at version 1: their outcomes change when a fork pins an
// encoding or adds an id.
func pendingRows() []invalidVector {
	return []invalidVector{
		{Name: "unknown algorithm id 9", Algorithm: 9, PublicKey: rfc8032Test1PK, Error: errUnknownAlgorithm},
		{Name: "unknown algorithm id 4294967295", Algorithm: 0xffffffff, PublicKey: rfc8032Test1PK, Error: errUnknownAlgorithm},
		{Name: "FN-DSA-512: public key encoding not pinned yet", Algorithm: uint32(keyid.FNDSA512), PublicKey: rfc8032Test1PK, Error: errFormatNotPinned},
		{Name: "FN-DSA-1024: public key encoding not pinned yet", Algorithm: uint32(keyid.FNDSA1024), PublicKey: rfc8032Test1PK, Error: errFormatNotPinned},
		{Name: "WebAuthn-ES256: public key encoding not pinned yet", Algorithm: uint32(keyid.WebAuthnES256), PublicKey: rfc8032Test1PK, Error: errFormatNotPinned},
		{Name: "Falcon-512-round3: public key encoding not pinned yet", Algorithm: uint32(keyid.Falcon512Round3), PublicKey: rfc8032Test1PK, Error: errFormatNotPinned},
		{Name: "FN-DSA-512 with an empty public key: format_not_pinned is checked before the size", Algorithm: uint32(keyid.FNDSA512), PublicKey: "", Error: errFormatNotPinned},
	}
}

// labelRejected fills in the algorithm name of each row whose id is registered,
// and fails unless KeyID rejects every row with the error its class names.
func labelRejected(rows ...[]invalidVector) error {
	for _, group := range rows {
		for i := range group {
			if err := labelRow(&group[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

func labelRow(iv *invalidVector) error {
	want, ok := errorClasses[iv.Error]
	if !ok {
		return fmt.Errorf("invalid vector %q: unknown error class %q", iv.Name, iv.Error)
	}
	alg := keyid.Algorithm(iv.Algorithm)
	if alg.IsKnown() {
		iv.AlgorithmName = alg.String()
	}
	pk, _ := hex.DecodeString(iv.PublicKey)
	if _, err := keyid.KeyID(alg, pk); !errors.Is(err, want) {
		return fmt.Errorf("invalid vector %q: got %v, want %s", iv.Name, err, iv.Error)
	}
	return nil
}

// generate returns the vector file's bytes.
func generate() ([]byte, error) {
	converter, err := pubkeyConverter.NewBech32PubkeyConverter(keyid.Size)
	if err != nil {
		return nil, err
	}

	b := &vectorBuilder{converter: converter}
	for _, step := range []func() error{b.addEd25519, b.addMLDSA, b.addDomainSeparation} {
		if err = step(); err != nil {
			return nil, err
		}
	}

	invalid, pending := invalidRows(), pendingRows()
	if err = labelRejected(invalid, pending); err != nil {
		return nil, err
	}

	f := file{
		Description: "KleverChain key id test vectors (KLC-3127). Shared by klever-go, kos-rs, Klever Connect and the C# SDK. Rows under vectors and invalid are append-only; see pendingNote for pending.",
		Version:     1,
		Formula:     "keyId(alg, pk) = pk if alg = 0 (Ed25519); otherwise BLAKE2b-256(domain || uint32_be(alg) || pk), where domain is its 12 ASCII bytes with no length prefix or terminator and uint32_be(alg) is 4 bytes, big-endian. address = bech32(addressHrp, keyId), classic bech32 (not bech32m). algorithm is an unsigned 32-bit integer; read it as uint32/uint, not a signed int.",
		Domain:      keyid.Domain,
		Hash:        "BLAKE2b with digest length parameter 32, unkeyed (BLAKE2b-256). Not BLAKE2b-512 truncated to 32 bytes, which gives different values.",
		AddressHRP:  "klv",
		SeedNote:    "seed is present for every Ed25519 and ML-DSA row and absent otherwise. Ed25519 seed: the RFC 8032 secret key. ML-DSA seed: the 32-byte key-generation seed (xi) of the final FIPS 204 (August 2024), which hashes xi together with k and l; the 2023 draft and older Dilithium libraries do not, and give different public keys from the same seed. The SLH-DSA row has no seed: its publicKey is the Ed25519 RFC 8032 test 1 key, reused to show domain separation, not a generated SLH-DSA key. All byte strings are lowercase hex.",
		ErrorNote:   "error classes: unknown_algorithm (id outside the registry), format_not_pinned (registered id whose public-key encoding is not fixed yet, so no key id can be computed), invalid_public_key_size (wrong length for a pinned encoding). When several apply, the first in this order is returned: unknown_algorithm, then format_not_pinned, then invalid_public_key_size.",
		PendingNote: "pending rows describe the registry at this version. A fork that pins an encoding or adds an id changes their outcome and bumps version; key SDK fixtures on version.",
		Pending:     pending,
		Vectors:     b.vectors,
		Invalid:     invalid,
	}

	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}
