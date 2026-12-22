package process

import (
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
)

// EnvelopeForks is a fork controller with PQSignaturesV1 on or off
type EnvelopeForks bool

func (f EnvelopeForks) PQSignaturesV1() bool { return bool(f) }

// EnabledEnvelopeAlgorithms returns the algorithms the envelope accepts, in ascending order
func EnabledEnvelopeAlgorithms(forks EnvelopeForks) []keyid.Algorithm {
	var enabled []keyid.Algorithm
	for _, alg := range keyid.Known() {
		if _, ok := envelopeAlgorithmFor(alg, forks); ok {
			enabled = append(enabled, alg)
		}
	}
	return enabled
}

// EnvelopeWouldCount tells whether an envelope with these entries names signers of the permission,
// carries no surplus signature and reaches the threshold: every check VerifyPermissionEnvelope
// makes before and after it verifies the signatures, without verifying them
func EnvelopeWouldCount(permission *state.Permission, envelope []*transaction.TxSignature) bool {
	signers, err := envelopeSigners(permission, envelope, EnvelopeForks(true))
	if err != nil {
		return false
	}
	if checkNoSurplusSignatures(permission, signers) != nil {
		return false
	}

	var signWeight int64
	for _, signer := range signers {
		signWeight += signer.key.Weight
	}

	return CheckPermissionThreshold(permission, signWeight) == nil
}
