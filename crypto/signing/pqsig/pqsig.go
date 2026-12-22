// Package pqsig holds the non-ed25519 permission key algorithms a node supports: how each verifies
// and the fork that enables it. Account registration (the proof of possession, VerifyProof) and the
// transaction signature envelope (Verify) read the same table, so an account can't register a
// signer it can't sign with. Each signs under its own context, so a proof never verifies as a
// transaction signature or the reverse.
package pqsig

import (
	"errors"
	"fmt"

	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/crypto/signing/mldsa44"
)

// ErrUnsupportedAlgorithm signals an algorithm this node cannot verify
var ErrUnsupportedAlgorithm = errors.New("unsupported signature algorithm")

// Forks is the part of core.ForkController that enables algorithms
type Forks interface {
	PQSignaturesV1() bool
}

type verifier func(publicKey, message, signature []byte) error

type algorithm struct {
	// enabled is the algorithm's own fork. A node that upgrades early must refuse the algorithm
	// until then, so a new one needs a new fork flag, never one that may already be active.
	enabled       func(Forks) bool
	signatureSize int
	verify        verifier
	verifyProof   verifier // under the algorithm's proof context
}

var algorithms = map[keyid.Algorithm]algorithm{
	keyid.MLDSA44: {
		enabled:       Forks.PQSignaturesV1,
		signatureSize: mldsa44.SignatureSize,
		verify:        mldsa44.Verify,
		verifyProof:   mldsa44.VerifyProof,
	},
}

// Supported reports whether this node can verify alg, enabled or not. Ed25519 is not listed: it
// keeps its own verifier, through the node's key generator and single signer.
func Supported(alg keyid.Algorithm) bool {
	_, ok := algorithms[alg]
	return ok
}

// Enabled reports whether alg's fork is active, for registration and for transaction signatures
func Enabled(alg keyid.Algorithm, forks Forks) bool {
	info, ok := algorithms[alg]
	return ok && info.enabled(forks)
}

// SignatureSize is the exact length of alg's signatures, or 0 when it is not supported
func SignatureSize(alg keyid.Algorithm) int {
	return algorithms[alg].signatureSize
}

// Verify checks a transaction signature by publicKey over message under alg
func Verify(alg keyid.Algorithm, publicKey, message, signature []byte) error {
	info, ok := algorithms[alg]
	if !ok {
		return unsupported(alg)
	}
	return info.verify(publicKey, message, signature)
}

// VerifyProof checks a proof of possession by publicKey over message under alg. A proof is
// signed with its own context, never the transaction one.
func VerifyProof(alg keyid.Algorithm, publicKey, message, proof []byte) error {
	info, ok := algorithms[alg]
	if !ok {
		return unsupported(alg)
	}
	return info.verifyProof(publicKey, message, proof)
}

func unsupported(alg keyid.Algorithm) error {
	return fmt.Errorf("%w: %s", ErrUnsupportedAlgorithm, alg)
}
