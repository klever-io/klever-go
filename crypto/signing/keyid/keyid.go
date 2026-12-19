// Package keyid holds the account-signature algorithm registry and the key id
// function that maps a signer's public key to the 32-byte value stored in a
// permission and encoded as a klv1 address.
//
// The definition is a consensus rule shared with every wallet and SDK, so it
// must never change once fork A (PQSignaturesV1) is active:
//
//	keyId(alg, pk) = pk                                          if alg = Ed25519 (0)
//	keyId(alg, pk) = BLAKE2b-256("KLV-KEYID-v1" ‖ uint32_be(alg) ‖ pk)  otherwise
//
// The hash is hard-coded here and is never taken from the node's configurable
// hasher. The shared test vectors in testdata/keyid_vectors.json are the
// reference for the Rust, TypeScript and C# implementations.
//
// Whether an algorithm is enabled at a given epoch is a fork-gated question
// answered elsewhere; this package only knows which ids exist and how their
// public keys are encoded.
package keyid

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sort"

	"golang.org/x/crypto/blake2b"
)

// Algorithm identifies a signature algorithm and parameter set. The registry is
// closed: every id is a consensus constant, never a configuration value.
type Algorithm uint32

// The algorithm registry, as decided in KLC-2878 (design doc §9).
const (
	Ed25519         Algorithm = 0 // live
	MLDSA44         Algorithm = 1 // fork A
	MLDSA65         Algorithm = 2 // reserved
	MLDSA87         Algorithm = 3 // reserved
	FNDSA512        Algorithm = 4 // FIPS 206; fork B if final, else later
	FNDSA1024       Algorithm = 5 // reserved
	SLHDSASHA2128s  Algorithm = 6 // reserved
	WebAuthnES256   Algorithm = 7 // reserved, phase 4
	Falcon512Round3 Algorithm = 8 // fork B if FIPS 206 is not final
)

// Size is the length in bytes of every key id.
const Size = 32

// Domain is the domain-separation prefix hashed in front of every non-ed25519 key id.
const Domain = "KLV-KEYID-v1"

// ErrUnknownAlgorithm is returned for an id outside the registry.
var ErrUnknownAlgorithm = errors.New("unknown signature algorithm")

// ErrPublicKeyFormatNotPinned is returned for a registered algorithm whose
// public-key encoding has not been fixed yet. Its key ids can't be computed
// until a fork pins that encoding, because the encoding is part of the hash.
var ErrPublicKeyFormatNotPinned = errors.New("public key format not pinned for signature algorithm")

// ErrInvalidPublicKeySize is returned when a public key has the wrong length for its algorithm.
var ErrInvalidPublicKeySize = errors.New("invalid public key size for signature algorithm")

type algorithmInfo struct {
	name string
	// publicKeySize is the exact encoded public-key length, or 0 when the
	// encoding is not pinned yet.
	publicKeySize int
}

var registry = map[Algorithm]algorithmInfo{
	Ed25519:         {name: "Ed25519", publicKeySize: 32},
	MLDSA44:         {name: "ML-DSA-44", publicKeySize: 1312},
	MLDSA65:         {name: "ML-DSA-65", publicKeySize: 1952},
	MLDSA87:         {name: "ML-DSA-87", publicKeySize: 2592},
	FNDSA512:        {name: "FN-DSA-512"},
	FNDSA1024:       {name: "FN-DSA-1024"},
	SLHDSASHA2128s:  {name: "SLH-DSA-SHA2-128s", publicKeySize: 32},
	WebAuthnES256:   {name: "WebAuthn-ES256"},
	Falcon512Round3: {name: "Falcon-512-round3"},
}

// Known returns every registered algorithm id in ascending order. The slice is a
// fresh copy on each call.
func Known() []Algorithm {
	ids := make([]Algorithm, 0, len(registry))
	for alg := range registry {
		ids = append(ids, alg)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// IsKnown reports whether alg is in the registry.
func (alg Algorithm) IsKnown() bool {
	_, ok := registry[alg]
	return ok
}

// String returns the algorithm's name, or a placeholder for an unknown id.
func (alg Algorithm) String() string {
	info, ok := registry[alg]
	if !ok {
		return fmt.Sprintf("Unknown(%d)", uint32(alg))
	}
	return info.name
}

// PublicKeySize returns the exact encoded public-key length for alg. The bool
// is false for an unknown algorithm and for one whose encoding is not pinned.
func (alg Algorithm) PublicKeySize() (int, bool) {
	info, ok := registry[alg]
	if !ok || info.publicKeySize == 0 {
		return 0, false
	}
	return info.publicKeySize, true
}

// KeyID returns the 32-byte key id of publicKey under alg. It checks that alg
// is registered, that its public-key encoding is pinned and that publicKey has
// exactly that length. It does not check that publicKey is a valid point or a
// well-formed key: that belongs to the algorithm's own key parser.
//
// A nil error does not mean alg is enabled. KeyID accepts every registered id
// whose encoding is pinned, at any height, including reserved ids. Callers
// must check that the algorithm is enabled at the current epoch first, and
// must not use a KeyID error as the consensus rejection rule.
//
// The returned slice never aliases publicKey.
func KeyID(alg Algorithm, publicKey []byte) ([]byte, error) {
	info, ok := registry[alg]
	if !ok {
		return nil, fmt.Errorf("%w: %d", ErrUnknownAlgorithm, uint32(alg))
	}
	if info.publicKeySize == 0 {
		return nil, fmt.Errorf("%w: %s", ErrPublicKeyFormatNotPinned, info.name)
	}
	if len(publicKey) != info.publicKeySize {
		return nil, fmt.Errorf("%w: %s wants %d bytes, got %d",
			ErrInvalidPublicKeySize, info.name, info.publicKeySize, len(publicKey))
	}

	if alg == Ed25519 {
		id := make([]byte, Size)
		copy(id, publicKey)
		return id, nil
	}

	return hashKeyID(alg, publicKey), nil
}

func hashKeyID(alg Algorithm, publicKey []byte) []byte {
	var algBytes [4]byte
	binary.BigEndian.PutUint32(algBytes[:], uint32(alg))

	h, _ := blake2b.New256(nil) // a nil key never errors
	_, _ = h.Write([]byte(Domain))
	_, _ = h.Write(algBytes[:])
	_, _ = h.Write(publicKey)
	return h.Sum(nil)
}
