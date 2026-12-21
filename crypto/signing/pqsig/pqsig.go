// Package pqsig verifies signatures from the non-ed25519 permission key algorithms a node
// supports. Account registration (the proof of possession, VerifyProof) and the transaction
// signature envelope (Verify) share it, so both accept exactly the same algorithms. Each signs
// under its own context, so a proof never verifies as a transaction signature or the reverse.
//
// Which algorithms are enabled at an epoch is a fork rule and stays with the callers:
// Supported only says this binary can verify the algorithm.
package pqsig

import (
	"errors"
	"fmt"

	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/crypto/signing/mldsa44"
)

// ErrUnsupportedAlgorithm signals an algorithm this node cannot verify
var ErrUnsupportedAlgorithm = errors.New("unsupported signature algorithm")

type verifier func(publicKey, message, signature []byte) error

var verifiers = map[keyid.Algorithm]verifier{
	keyid.MLDSA44: mldsa44.Verify,
}

// proofVerifiers check proofs of possession, under each algorithm's proof context
var proofVerifiers = map[keyid.Algorithm]verifier{
	keyid.MLDSA44: mldsa44.VerifyProof,
}

// Supported reports whether this node verifies alg. Ed25519 is not listed: it keeps its
// own verifier, through the node's key generator and single signer.
func Supported(alg keyid.Algorithm) bool {
	_, ok := verifiers[alg]
	return ok
}

// Verify checks a transaction signature by publicKey over message under alg
func Verify(alg keyid.Algorithm, publicKey, message, signature []byte) error {
	return verifyWith(verifiers, alg, publicKey, message, signature)
}

// VerifyProof checks a proof of possession by publicKey over message under alg. A proof is
// signed with its own context, never the transaction one.
func VerifyProof(alg keyid.Algorithm, publicKey, message, proof []byte) error {
	return verifyWith(proofVerifiers, alg, publicKey, message, proof)
}

func verifyWith(table map[keyid.Algorithm]verifier, alg keyid.Algorithm, publicKey, message, signature []byte) error {
	verify, ok := table[alg]
	if !ok {
		// a number, not alg's name: receipts carry this text and are consensus output
		return fmt.Errorf("%w: algorithm %d", ErrUnsupportedAlgorithm, uint32(alg))
	}
	return verify(publicKey, message, signature)
}
