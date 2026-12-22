// Package mldsa44 verifies ML-DSA-44 (FIPS 204) signatures over transaction hashes, as the
// field-9 signature envelope carries them under PQSignaturesV1 (keyid.MLDSA44, algorithm 1).
//
// Nodes only verify. Signatures are pure ML-DSA with the FIPS 204 context string Context;
// HashML-DSA is never accepted, and the standard library verifier has no pre-hash mode. The
// verifier is the Go standard library's crypto/mldsa (design decision 4, KLC-2878).
//
// Errors carry only this package's own text, never the standard library's, because receipts
// carry it and a Go upgrade must not change consensus output.
//
// A node must not run with GOFIPS140 set to a frozen module version that predates ML-DSA (such
// as v1.0.0): crypto/mldsa then refuses every key, and the node would reject every ML-DSA
// signature its peers accept. SelfTest detects this, and the node runs it before it starts.
package mldsa44

import (
	"crypto/mldsa"
	"errors"
	"fmt"
)

// Context is the FIPS 204 context string every ML-DSA transaction signature is made with. A
// signature made with any other context, including the empty one, does not verify.
const Context = "klever-tx-v1"

// ProofContext is the FIPS 204 context string a proof of possession is made with. It differs
// from Context, so no proof is ever a valid transaction signature and no transaction signature
// is ever a valid proof, whatever bytes a signer was asked to sign.
const ProofContext = "klever-keyproof-v1"

// PublicKeySize is the length in bytes of an encoded ML-DSA-44 public key
const PublicKeySize = 1312

// SignatureSize is the length in bytes of an ML-DSA-44 signature
const SignatureSize = 2420

// ErrInvalidPublicKey signals a public key of the wrong size or one that does not decode
var ErrInvalidPublicKey = errors.New("invalid ML-DSA-44 public key")

// ErrInvalidSignature signals a signature of the wrong size or one that does not verify
var ErrInvalidSignature = errors.New("invalid ML-DSA-44 signature")

// Verify reports whether signature is a valid ML-DSA-44 signature of message by publicKey, made
// with Context. Sizes are checked before anything is decoded.
func Verify(publicKey []byte, message []byte, signature []byte) error {
	return verify(publicKey, message, signature, Context)
}

// VerifyProof reports whether proof is a valid ML-DSA-44 proof of possession of message by
// publicKey, made with ProofContext. Sizes are checked before anything is decoded.
func VerifyProof(publicKey []byte, message []byte, proof []byte) error {
	return verify(publicKey, message, proof, ProofContext)
}

func verify(publicKey []byte, message []byte, signature []byte, context string) error {
	if len(publicKey) != PublicKeySize {
		return fmt.Errorf("%w: %d bytes, want %d", ErrInvalidPublicKey, len(publicKey), PublicKeySize)
	}
	if len(signature) != SignatureSize {
		return fmt.Errorf("%w: %d bytes, want %d", ErrInvalidSignature, len(signature), SignatureSize)
	}

	key, err := mldsa.NewPublicKey(mldsa.MLDSA44(), publicKey)
	if err != nil {
		return ErrInvalidPublicKey
	}

	err = mldsa.Verify(key, message, signature, &mldsa.Options{Context: context})
	if err != nil {
		return ErrInvalidSignature
	}

	return nil
}
