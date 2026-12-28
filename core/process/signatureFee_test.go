package process_test

import (
	"bytes"
	"fmt"
	"math"
	"math/rand"
	"testing"

	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/stretchr/testify/assert"
)

func feeSigner(id byte, alg keyid.Algorithm, weight int64) *state.Key {
	return &state.Key{Address: bytes.Repeat([]byte{id}, keyid.Size), Weight: weight, Algorithm: uint32(alg)}
}

func TestPQSignerCount_Examples(t *testing.T) {
	t.Parallel()

	ed := func(id byte, weight int64) *state.Key { return feeSigner(id, keyid.Ed25519, weight) }
	pq := func(id byte, weight int64) *state.Key { return feeSigner(id, keyid.MLDSA44, weight) }

	cases := []struct {
		name       string
		permission *state.Permission
		want       int
	}{
		{"no permission", nil, 0},
		{"ed25519 signers only", &state.Permission{Threshold: 2, Signers: []*state.Key{ed(1, 1), ed(2, 1), ed(3, 1)}}, 0},
		{"one ML-DSA key", &state.Permission{Threshold: 1, Signers: []*state.Key{pq(1, 1)}}, 1},
		{"hybrid: ed25519 + ML-DSA, threshold 2", &state.Permission{Threshold: 2, Signers: []*state.Key{ed(1, 1), pq(2, 1)}}, 1},
		{"hybrid where either key alone is enough", &state.Permission{Threshold: 1, Signers: []*state.Key{ed(1, 1), pq(2, 1)}}, 1},
		{"2-of-3 ML-DSA", &state.Permission{Threshold: 2, Signers: []*state.Key{pq(1, 1), pq(2, 1), pq(3, 1)}}, 2},
		{"3-of-5 mixed: three ML-DSA keys can stand in for the ed25519 ones",
			&state.Permission{Threshold: 3, Signers: []*state.Key{ed(1, 1), ed(2, 1), pq(3, 1), pq(4, 1), pq(5, 1)}}, 3},
		{"a heavy ed25519 key does not lower the worst case of the light ML-DSA keys",
			&state.Permission{Threshold: 2, Signers: []*state.Key{ed(1, 2), pq(2, 1), pq(3, 1)}}, 2},
		{"a heavy ML-DSA key alone", &state.Permission{Threshold: 2, Signers: []*state.Key{pq(1, 2), pq(2, 1)}}, 1},
		{"10-of-10 ML-DSA", &state.Permission{Threshold: 10, Signers: tenMLDSASigners()}, 10},
		{"a key the envelope can't verify can't sign",
			&state.Permission{Threshold: 1, Signers: []*state.Key{ed(1, 1), feeSigner(2, keyid.MLDSA65, 1)}}, 0},
		{"a threshold no set reaches", &state.Permission{Threshold: 5, Signers: []*state.Key{pq(1, 1), pq(2, 1)}}, 0},
		{"an envelope only ever finds the first of two listings of one key",
			&state.Permission{Threshold: 2, Signers: []*state.Key{pq(1, 1), pq(1, 1)}}, 0},
		{"a nil signer is skipped", &state.Permission{Threshold: 1, Signers: []*state.Key{nil, pq(1, 1)}}, 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, process.PQSignerCount(tc.permission))
		})
	}
}

func tenMLDSASigners() []*state.Key {
	signers := make([]*state.Key, core.MaxPermissionSigners)
	for i := range signers {
		signers[i] = feeSigner(byte(i+1), keyid.MLDSA44, 1)
	}
	return signers
}

// A permission holding more signers than an envelope can carry was not written by an update
// that registered a post-quantum key; it is answered with an upper bound, without 2^n work
func TestPQSignerCount_MoreSignersThanAnEnvelopeCarriesIsBounded(t *testing.T) {
	t.Parallel()

	signers := tenMLDSASigners()
	for i := 0; i < 20; i++ {
		signers = append(signers, feeSigner(byte(100+i), keyid.Ed25519, 1))
	}
	assert.Equal(t, core.MaxPermissionSigners, process.PQSignerCount(&state.Permission{Threshold: 1, Signers: signers}))

	signers = append(signers[core.MaxPermissionSigners:], feeSigner(1, keyid.MLDSA44, 1))
	assert.Equal(t, 1, process.PQSignerCount(&state.Permission{Threshold: 1, Signers: signers}))
}

// The count is the most post-quantum entries of any envelope a new transaction may carry under the
// permission: never fewer, so no admitted envelope carries a signature that wasn't paid for, and
// never more, so nobody pays for a signature no envelope can carry. Random permissions include
// weights and thresholds of zero or below and sums that overflow, as written before
// FixAuditChangesV3, duplicate listings, and algorithms the envelope doesn't verify. A key id has one
// algorithm, as an update that lists it twice in a permission, or under two algorithms, is refused.
func TestPQSignerCount_IsTheMostPQEntriesOfAnyAdmittedEnvelope(t *testing.T) {
	t.Parallel()

	rng := rand.New(rand.NewSource(2924)) // #nosec G404 -- a reproducible test
	weights := []int64{-2, -1, 0, 1, 1, 2, 3, math.MaxInt64, math.MinInt64}
	algorithms := []keyid.Algorithm{keyid.Ed25519, keyid.MLDSA44, keyid.MLDSA44, keyid.MLDSA65}

	for round := 0; round < 3000; round++ {
		permission := &state.Permission{Threshold: weights[rng.Intn(len(weights))]}
		algorithmOf := map[byte]keyid.Algorithm{}
		for i, n := 0, 1+rng.Intn(6); i < n; i++ {
			// ids from a small range, so the same key id is listed twice now and then
			id := byte(1 + rng.Intn(5)) // #nosec G115
			if _, listed := algorithmOf[id]; !listed {
				algorithmOf[id] = algorithms[rng.Intn(len(algorithms))]
			}
			permission.Signers = append(permission.Signers,
				feeSigner(id, algorithmOf[id], weights[rng.Intn(len(weights))]))
		}

		want := mostPQEntriesOfAnAdmittedEnvelope(permission)
		assert.Equal(t, want, process.PQSignerCount(permission), "round %d: %s", round, describe(permission))
	}
}

// KLC-3293: the envelopes the test above counts are ones admission takes, so two entries for one key
// id don't count, whatever their algorithms
func TestEnvelopeWouldCount_OneEntryPerKeyID(t *testing.T) {
	t.Parallel()

	entry := func(id byte, alg keyid.Algorithm) *transaction.TxSignature {
		return &transaction.TxSignature{Algorithm: transaction.SignatureAlgorithm(alg), KeyId: bytes.Repeat([]byte{id}, keyid.Size)}
	}
	permission := &state.Permission{Threshold: 2, Signers: []*state.Key{
		feeSigner(1, keyid.Ed25519, 1), feeSigner(1, keyid.MLDSA44, 1), feeSigner(2, keyid.MLDSA44, 1),
	}}

	assert.True(t, process.EnvelopeWouldCount(permission, []*transaction.TxSignature{entry(1, keyid.MLDSA44), entry(2, keyid.MLDSA44)}))
	assert.False(t, process.EnvelopeWouldCount(permission, []*transaction.TxSignature{entry(1, keyid.Ed25519), entry(1, keyid.MLDSA44)}))
}

// mostPQEntriesOfAnAdmittedEnvelope tries every envelope that names each signer's key id under its
// algorithm at most once
func mostPQEntriesOfAnAdmittedEnvelope(permission *state.Permission) int {
	type entry struct {
		alg keyid.Algorithm
		id  []byte
	}
	var entries []entry
	seen := map[string]bool{}
	for _, signer := range permission.Signers {
		key := fmt.Sprintf("%d/%x", signer.Algorithm, signer.Address)
		if !seen[key] {
			seen[key] = true
			entries = append(entries, entry{keyid.Algorithm(signer.Algorithm), signer.Address})
		}
	}

	best := 0
	for set := 1; set < 1<<len(entries); set++ {
		var envelope []*transaction.TxSignature
		pq := 0
		for i, e := range entries {
			if set&(1<<i) == 0 {
				continue
			}
			envelope = append(envelope, &transaction.TxSignature{Algorithm: transaction.SignatureAlgorithm(e.alg), KeyId: e.id})
			if e.alg != keyid.Ed25519 {
				pq++
			}
		}
		if pq > best && process.EnvelopeWouldCount(permission, envelope) {
			best = pq
		}
	}

	return best
}

func describe(permission *state.Permission) string {
	text := fmt.Sprintf("threshold %d:", permission.Threshold)
	for _, signer := range permission.Signers {
		text += fmt.Sprintf(" {id %d, alg %d, weight %d}", signer.Address[0], signer.Algorithm, signer.Weight)
	}
	return text
}
