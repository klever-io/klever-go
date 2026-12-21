package process

import (
	"sort"

	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
)

// EnabledEnvelopeAlgorithms returns the algorithms the envelope accepts, in ascending order
func EnabledEnvelopeAlgorithms() []keyid.Algorithm {
	ids := make([]keyid.Algorithm, 0, len(envelopeAlgorithms))
	for alg := range envelopeAlgorithms {
		ids = append(ids, alg)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// EnvelopeWouldCount tells whether an envelope with these entries names signers of the permission,
// carries no surplus signature and reaches the threshold: every check VerifyPermissionEnvelope
// makes before and after it verifies the signatures, without verifying them
func EnvelopeWouldCount(permission *state.Permission, envelope []*transaction.TxSignature) bool {
	signers, err := envelopeSigners(permission, envelope)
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
