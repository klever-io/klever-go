package process_test

import (
	"bytes"
	"crypto/mldsa"
	"math"
	"strconv"
	"testing"

	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/crypto/signing"
	"github.com/klever-io/klever-go/crypto/signing/ed25519"
	"github.com/klever-io/klever-go/crypto/signing/ed25519/singlesig"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/crypto/signing/mldsa44"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// KLC-3132: fuzz targets for the signature envelope. The seed corpus runs with every `go test`; the
// fuzzing job in CI runs each target for a while on top of it.

// FuzzCheckSignatureEnvelope decodes arbitrary bytes as a transaction, as the interceptor does,
// and runs the envelope's structural checks on whatever decodes: they must never panic, and an
// envelope they pass must have the shape they promise.
func FuzzCheckSignatureEnvelope(f *testing.F) {
	pool := newFuzzKeyPool(f)
	for _, seed := range envelopeSeedTransactions(pool) {
		raw, err := proto.Marshal(seed)
		require.NoError(f, err)
		f.Add(raw)
	}

	f.Fuzz(func(t *testing.T, raw []byte) {
		tx := &transaction.Transaction{}
		if proto.Unmarshal(raw, tx) != nil {
			return
		}

		for _, enabled := range []bool{false, true} {
			err := process.CheckSignatureFields(tx.Signature, tx.Signatures, enabled)
			if len(tx.Signatures) == 0 {
				continue
			}
			allowed := enabled && len(tx.Signature) == 0
			require.Equal(t, allowed, err == nil,
				"an envelope passes after the fork, without legacy signatures, and only then: %v", err)
		}

		if process.CheckSignatureEnvelope(tx.Signatures) != nil {
			return
		}
		require.NotEmpty(t, tx.Signatures)
		require.LessOrEqual(t, len(tx.Signatures), core.MaxPermissionSigners)
		seen := make(map[string]bool, len(tx.Signatures))
		for _, entry := range tx.Signatures {
			require.NotNil(t, entry)
			require.True(t, process.EnvelopeAlgorithmEnabled(keyid.Algorithm(entry.Algorithm)))
			require.Len(t, entry.KeyId, keyid.Size)
			require.Len(t, entry.Signature, fuzzSignatureSizes[entry.Algorithm], "the algorithm's exact signature size")
			require.Empty(t, entry.PublicKey)
			require.Empty(t, entry.ProtoReflect().GetUnknown())
			require.False(t, seen[string(entry.KeyId)], "one entry per key id")
			seen[string(entry.KeyId)] = true
		}
	})
}

// FuzzVerifyPermissionEnvelope builds a permission and an envelope from the fuzzer's bytes, out of a
// fixed pool of real ed25519 and ML-DSA-44 keys, with valid, corrupted, truncated, mislabelled and
// unknown-algorithm signatures, and compares the verifier with a reference written from the rules:
//   - an envelope is accepted only when every entry is a valid signature of a distinct signer of the
//     permission, under the algorithm it was registered with, the weights reach the threshold, and
//     no signer is surplus (the others alone still reach it), with wrapping int64 sums;
//   - an accepted envelope reports each entry's signer and weight, in order, and their total;
//   - the fee charged for the permission (process.PQSignerCount) covers every post-quantum signature
//     an accepted envelope makes the node verify.
func FuzzVerifyPermissionEnvelope(f *testing.F) {
	pool := newFuzzKeyPool(f)

	// threshold, then pairs of (signer key, weight), then one byte per envelope entry
	f.Add(int64(1), []byte{0, 1}, []byte{0})                                    // one ed25519 signer
	f.Add(int64(2), []byte{0, 1, 3, 1}, []byte{0, 3})                           // hybrid, threshold 2
	f.Add(int64(2), []byte{0, 1, 3, 1}, []byte{3})                              // ML-DSA alone, below the threshold
	f.Add(int64(2), []byte{0, 1, 3, 1, 4, 1}, []byte{0, 3, 4})                  // a surplus signer
	f.Add(int64(2), []byte{3, 1, 4, 1, 5, 1}, []byte{3, 4})                     // two of three ML-DSA
	f.Add(int64(1), []byte{3, 1}, []byte{3, 3})                                 // the same signer twice
	f.Add(int64(1), []byte{3, 1}, []byte{3 + 4*fuzzKeyCount})                   // a corrupted signature
	f.Add(int64(1), []byte{3, 1}, []byte{3 + 6*fuzzKeyCount})                   // labelled with the other algorithm
	f.Add(int64(1), []byte{0 | 0x40, 1}, []byte{0})                             // registered under the other algorithm
	f.Add(int64(1), []byte{3, 1}, []byte{3 + 7*fuzzKeyCount})                   // an algorithm not enabled
	f.Add(int64(1), []byte{0, 1}, []byte{6})                                    // a key outside the permission
	f.Add(int64(math.MinInt64), []byte{0 | 0x80, 1, 3 | 0x80, 2}, []byte{0, 3}) // weights that wrap
	f.Add(int64(0), []byte{0, 0x80, 3, 0x7f}, []byte{0, 3})                     // a zero threshold, a negative weight

	keyGen := signing.NewKeyGenerator(ed25519.NewEd25519())
	singleSigner := &singlesig.Ed25519Signer{}

	f.Fuzz(func(t *testing.T, threshold int64, signerSpec []byte, envelopeSpec []byte) {
		permission := pool.permission(threshold, signerSpec)
		envelope, entries := pool.envelope(envelopeSpec)

		signedBy, weight, err := process.VerifyPermissionEnvelope(keyGen, singleSigner, pool.stored, permission, envelope, fuzzTxHash)
		accepted := err == nil && process.CheckPermissionThreshold(permission, weight) == nil

		require.Equal(t, referenceAccepts(permission, entries), accepted,
			"threshold %d, signers %x, envelope %x: verifier error %v", threshold, signerSpec, envelopeSpec, err)
		if !accepted {
			return
		}

		wantSignedBy, wantWeight := referenceSigners(permission, entries)
		require.Equal(t, wantSignedBy, signedBy, "the receipt's signers, in the envelope's order")
		parsed, err := process.ParseSignedBy(signedBy)
		require.NoError(t, err)
		require.Len(t, parsed, len(entries))
		for i, signer := range parsed {
			require.Equal(t, entries[i].key.id, signer.Address)
			require.Equal(t, uint32(entries[i].key.algorithm), signer.Algorithm) // #nosec G115
		}
		require.Equal(t, wantWeight, weight)

		pqEntries := 0
		for _, entry := range envelope {
			if keyid.Algorithm(entry.Algorithm) != keyid.Ed25519 {
				pqEntries++
			}
		}
		require.LessOrEqual(t, pqEntries, process.PQSignerCount(permission),
			"the fee covers every post-quantum signature verified")
	})
}

// fuzzSignatureSizes are the enabled algorithms' signature sizes
var fuzzSignatureSizes = map[transaction.SignatureAlgorithm]int{
	transaction.SignatureAlgorithm_SigEd25519: 64, // RFC 8032
	transaction.SignatureAlgorithm_SigMLDSA44: mldsa44.SignatureSize,
}

const fuzzKeyCount = 7 // 3 ed25519 keys, 3 ML-DSA-44 keys, and an ed25519 key no permission lists

var fuzzTxHash = bytes.Repeat([]byte{0x42}, 32)

// fuzzKey is one key of the pool, with its signature over fuzzTxHash and corrupted forms of it
type fuzzKey struct {
	algorithm transaction.SignatureAlgorithm
	id        []byte
	signature []byte
}

type fuzzKeyPool struct {
	keys   []fuzzKey
	stored storedKeys
}

func newFuzzKeyPool(tb testing.TB) *fuzzKeyPool {
	tb.Helper()
	pool := &fuzzKeyPool{stored: storedKeys{}}
	keyGen := signing.NewKeyGenerator(ed25519.NewEd25519())
	signer := &singlesig.Ed25519Signer{}

	addEd25519 := func(seed byte) {
		private, err := keyGen.PrivateKeyFromByteArray(bytes.Repeat([]byte{seed}, 32))
		require.NoError(tb, err)
		public, err := private.GeneratePublic().ToByteArray()
		require.NoError(tb, err)
		signature, err := signer.Sign(private, fuzzTxHash)
		require.NoError(tb, err)
		pool.keys = append(pool.keys, fuzzKey{algorithm: transaction.SignatureAlgorithm_SigEd25519, id: public, signature: signature})
	}
	addMLDSA := func(seed byte) {
		private, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), bytes.Repeat([]byte{seed}, 32))
		require.NoError(tb, err)
		public := private.PublicKey().Bytes()
		id, err := keyid.KeyID(keyid.MLDSA44, public)
		require.NoError(tb, err)
		signature, err := private.Sign(nil, fuzzTxHash, &mldsa.Options{Context: mldsa44.Context})
		require.NoError(tb, err)
		pool.stored.store(id, public)
		pool.keys = append(pool.keys, fuzzKey{algorithm: transaction.SignatureAlgorithm_SigMLDSA44, id: id, signature: signature})
	}

	for seed := byte(1); seed <= 3; seed++ {
		addEd25519(seed)
	}
	for seed := byte(11); seed <= 13; seed++ {
		addMLDSA(seed)
	}
	addEd25519(21)
	require.Len(tb, pool.keys, fuzzKeyCount)

	return pool
}

// permission lists the pool keys the spec names, each once, with its weight. The last key is never
// listed. A key byte with bit 0x80 set gets the weight math.MaxInt64 - w, which for a negative w
// wraps to near math.MinInt64, so sums wrap; one with bit 0x40 set lists the key under the other
// enabled algorithm than its own.
func (p *fuzzKeyPool) permission(threshold int64, spec []byte) *state.Permission {
	permission := &state.Permission{Threshold: threshold}
	listed := make(map[int]bool)
	for i := 0; i+1 < len(spec) && len(permission.Signers) < core.MaxPermissionSigners; i += 2 {
		index := int(spec[i]&0x3f) % (fuzzKeyCount - 1)
		if listed[index] {
			continue
		}
		listed[index] = true

		weight := int64(int8(spec[i+1]))
		if spec[i]&0x80 != 0 {
			weight = math.MaxInt64 - weight
		}
		key := p.keys[index]
		algorithm := key.algorithm
		if spec[i]&0x40 != 0 {
			algorithm = otherAlgorithm(algorithm)
		}
		permission.Signers = append(permission.Signers, &state.Key{
			Address: key.id, Weight: weight, Algorithm: uint32(algorithm), // #nosec G115 -- small enum
		})
	}

	return permission
}

// otherAlgorithm is the enabled algorithm that is not the given one
func otherAlgorithm(algorithm transaction.SignatureAlgorithm) transaction.SignatureAlgorithm {
	if algorithm == transaction.SignatureAlgorithm_SigEd25519 {
		return transaction.SignatureAlgorithm_SigMLDSA44
	}
	return transaction.SignatureAlgorithm_SigEd25519
}

// keyOf is the pool's first key of an algorithm
func (p *fuzzKeyPool) keyOf(algorithm transaction.SignatureAlgorithm) fuzzKey {
	for _, key := range p.keys {
		if key.algorithm == algorithm {
			return key
		}
	}
	panic("no pool key of that algorithm")
}

// fuzzEntry is what the reference needs to know about an envelope entry
type fuzzEntry struct {
	key        fuzzKey
	valid      bool // the key's own signature, under its own algorithm
	wellFormed bool // passes the structural checks on its own
}

// envelope builds one entry for each spec byte: the low part picks the key, the high part what is
// done to its signature
func (p *fuzzKeyPool) envelope(spec []byte) ([]*transaction.TxSignature, []fuzzEntry) {
	envelope := make([]*transaction.TxSignature, 0, len(spec))
	entries := make([]fuzzEntry, 0, len(spec))
	for _, b := range spec {
		key := p.keys[int(b)%fuzzKeyCount]
		signature := bytes.Clone(key.signature)
		entry := &transaction.TxSignature{Algorithm: key.algorithm, KeyId: bytes.Clone(key.id), Signature: signature}
		info := fuzzEntry{key: key, valid: true, wellFormed: true}

		switch int(b) / fuzzKeyCount % 8 {
		case 4: // a corrupted signature
			signature[len(signature)/2] ^= 0x01
			info.valid = false
		case 5: // a truncated one
			entry.Signature = signature[:len(signature)-1]
			info.valid, info.wellFormed = false, false
		case 6: // labelled with the other enabled algorithm, carrying a signature of that size, so
			// it passes the structural checks and only the signer lookup or the verification refuses it
			entry.Algorithm = otherAlgorithm(key.algorithm)
			entry.Signature = bytes.Clone(p.keyOf(entry.Algorithm).signature)
			info.valid = false
		case 7: // an algorithm not enabled
			entry.Algorithm = transaction.SignatureAlgorithm_SigMLDSA65
			info.valid, info.wellFormed = false, false
		}

		envelope = append(envelope, entry)
		entries = append(entries, info)
	}

	return envelope, entries
}

// referenceAccepts restates the envelope rules without the verifier's code
func referenceAccepts(permission *state.Permission, entries []fuzzEntry) bool {
	if len(entries) == 0 || len(entries) > core.MaxPermissionSigners {
		return false
	}
	weights, ok := referenceWeights(permission, entries)
	if !ok {
		return false
	}

	var total int64
	for _, weight := range weights {
		total += weight // wraps, as the chain's sums do
	}
	return !hasSurplus(weights, total, permission.Threshold) && total >= permission.Threshold
}

// referenceWeights is each entry's signer weight, or false when an entry is malformed, repeated,
// unknown to the permission or wrongly signed
func referenceWeights(permission *state.Permission, entries []fuzzEntry) ([]int64, bool) {
	weights := make([]int64, 0, len(entries))
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if !entry.wellFormed || seen[string(entry.key.id)] {
			return nil, false
		}
		seen[string(entry.key.id)] = true

		signer := listedSigner(permission, entry.key)
		if signer == nil || !entry.valid {
			return nil, false
		}
		weights = append(weights, signer.Weight)
	}
	return weights, true
}

// referenceSigners is what the verifier reports for an accepted envelope: each entry's key id, weight
// and, unless it is ed25519, algorithm, in order, and the total weight
func referenceSigners(permission *state.Permission, entries []fuzzEntry) ([][]byte, int64) {
	var signedBy [][]byte
	var total int64
	for _, entry := range entries {
		weight := listedSigner(permission, entry.key).Weight
		signedBy = append(signedBy, entry.key.id, []byte(strconv.FormatInt(weight, 10)))
		if entry.key.algorithm != transaction.SignatureAlgorithm_SigEd25519 {
			signedBy = append(signedBy, []byte(strconv.FormatUint(uint64(entry.key.algorithm), 10)))
		}
		total += weight
	}
	return signedBy, total
}

// hasSurplus tells whether the threshold is still met without one of several signers
func hasSurplus(weights []int64, total, threshold int64) bool {
	if len(weights) < 2 {
		return false
	}
	for _, weight := range weights {
		if total-weight >= threshold {
			return true
		}
	}
	return false
}

func listedSigner(permission *state.Permission, key fuzzKey) *state.Key {
	for _, signer := range permission.Signers {
		if bytes.Equal(signer.Address, key.id) && signer.Algorithm == uint32(key.algorithm) { // #nosec G115
			return signer
		}
	}
	return nil
}

// envelopeSeedTransactions are the structural fuzz target's seeds: well-formed envelopes, both
// signature fields, and the malformed shapes the checks refuse
func envelopeSeedTransactions(pool *fuzzKeyPool) []*transaction.Transaction {
	entry := func(key fuzzKey) *transaction.TxSignature {
		return &transaction.TxSignature{Algorithm: key.algorithm, KeyId: key.id, Signature: key.signature}
	}
	ed, pq := pool.keys[0], pool.keys[3]
	raw := &transaction.Transaction_Raw{Nonce: 1}

	tooMany := make([]*transaction.TxSignature, 0, core.MaxPermissionSigners+1)
	for i := 0; i <= core.MaxPermissionSigners; i++ {
		tooMany = append(tooMany, entry(pool.keys[i%fuzzKeyCount]))
	}
	withKey := entry(pq)
	withKey.PublicKey = []byte{1}

	return []*transaction.Transaction{
		{RawData: raw, Signature: [][]byte{ed.signature}},
		{RawData: raw, Signatures: []*transaction.TxSignature{entry(ed)}},
		{RawData: raw, Signatures: []*transaction.TxSignature{entry(ed), entry(pq)}},
		{RawData: raw, Signature: [][]byte{ed.signature}, Signatures: []*transaction.TxSignature{entry(pq)}},
		{RawData: raw, Signatures: []*transaction.TxSignature{entry(pq), entry(pq)}},
		{RawData: raw, Signatures: []*transaction.TxSignature{{Algorithm: transaction.SignatureAlgorithm_SigMLDSA65, KeyId: pq.id, Signature: pq.signature}}},
		{RawData: raw, Signatures: []*transaction.TxSignature{{Algorithm: -1, KeyId: pq.id, Signature: pq.signature}}},
		{RawData: raw, Signatures: []*transaction.TxSignature{{Algorithm: pq.algorithm, KeyId: pq.id[:31], Signature: pq.signature}}},
		{RawData: raw, Signatures: []*transaction.TxSignature{withKey}},
		{RawData: raw, Signatures: tooMany},
		{RawData: raw, Signatures: []*transaction.TxSignature{{Algorithm: ed.algorithm, KeyId: ed.id, Signature: ed.signature[:63]}}},
		{RawData: raw, Signatures: []*transaction.TxSignature{{Algorithm: ed.algorithm, KeyId: ed.id, Signature: pq.signature}}},
		{RawData: raw, Signatures: []*transaction.TxSignature{{Algorithm: pq.algorithm, KeyId: pq.id}}},
	}
}
