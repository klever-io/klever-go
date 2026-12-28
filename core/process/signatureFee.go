package process

import (
	"bytes"

	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/crypto/signing/pqsig"
	"github.com/klever-io/klever-go/data/state"
)

// PQSignerCount is how many post-quantum signatures a new transaction under the permission can
// carry: the most non-ed25519 signers in any set of the permission's signers that reaches the
// threshold with no surplus signature, which admission requires (CheckNoSurplusSignatures). A block
// may run a transaction with more, up to core.MaxPermissionSigners: the permission may have changed
// since it was admitted, and only the admission of a new transaction refuses a copy with more. It
// still pays for this count. The fee for those signatures depends only on this count, so it comes
// from the tx's PermissionID and state, never from the signature fields: those sit outside the tx
// hash, and two nodes may hold copies of one tx signed by different signers, or in field 2 and
// field 9.
//
// So a tx pays for the post-quantum signatures its permission can need, even when it is signed by
// ed25519 alone: an Owner of ed25519 weight 1 plus an ML-DSA backup key of weight 1, threshold 1,
// pays for one ML-DSA signature on every tx. A wallet that wants a backup key without that cost
// puts it in its own permission (PermissionID), since the fee is counted per permission.
//
// ed25519 signers count 0, so a permission without post-quantum signers gives 0 and pays
// nothing extra. Only signers an envelope can name are considered: a signer whose algorithm the
// envelope doesn't verify can't sign, and of two signers with one key id and algorithm the
// envelope only ever finds the first. A permission has at most core.MaxPermissionSigners signers
// once it holds a post-quantum one, so there are at most 1,024 sets to try; one that holds more
// is answered with an upper bound instead.
func PQSignerCount(permission *state.Permission) int {
	if permission == nil {
		return 0
	}

	candidates, pqCandidates := envelopeCandidates(permission.Signers)
	if pqCandidates == 0 {
		return 0
	}
	if len(candidates) > core.MaxPermissionSigners {
		return min(pqCandidates, core.MaxPermissionSigners)
	}

	best := 0
	weights := make([]int64, 0, len(candidates))
	for set := 1; set < 1<<len(candidates); set++ {
		weights = weights[:0]
		pq := 0
		for i, candidate := range candidates {
			if set&(1<<i) == 0 {
				continue
			}
			weights = append(weights, candidate.Weight)
			if keyid.Algorithm(candidate.Algorithm) != keyid.Ed25519 {
				pq++
			}
		}
		if pq <= best || !reachesThresholdWithNoSurplus(weights, permission.Threshold) {
			continue
		}
		best = pq
	}

	return best
}

// envelopeCandidates returns the signers an envelope can name, and how many of them are not
// ed25519. It needs no fork: a permission only holds algorithms enabled when it was written. A key id
// under two algorithms would count twice, but an update that lists one twice in a permission is refused.
func envelopeCandidates(signers []*state.Key) ([]*state.Key, int) {
	candidates := make([]*state.Key, 0, len(signers))
	pq := 0
	for i, signer := range signers {
		if signer == nil {
			continue
		}
		alg := keyid.Algorithm(signer.Algorithm)
		known := alg == keyid.Ed25519 || pqsig.Supported(alg)
		if !known || listedEarlier(signers[:i], alg, signer.Address) {
			continue
		}
		candidates = append(candidates, signer)
		if alg != keyid.Ed25519 {
			pq++
		}
	}

	return candidates, pq
}

// listedEarlier reports whether one of signers has the algorithm and key id: FindEnvelopeSigner
// only ever finds the first of them
func listedEarlier(signers []*state.Key, alg keyid.Algorithm, keyID []byte) bool {
	for _, signer := range signers {
		if signer != nil && keyid.Algorithm(signer.Algorithm) == alg && bytes.Equal(signer.Address, keyID) {
			return true
		}
	}

	return false
}

func reachesThresholdWithNoSurplus(weights []int64, threshold int64) bool {
	index, total := surplusSigner(weights, threshold)
	return index < 0 && total >= threshold
}
