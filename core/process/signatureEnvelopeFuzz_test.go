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
	"github.com/klever-io/klever-go/kapps"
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

		if process.CheckSignatureEnvelope(tx.Signatures, forksOn) != nil {
			return
		}
		require.NotEmpty(t, tx.Signatures)
		require.LessOrEqual(t, len(tx.Signatures), core.MaxPermissionSigners)
		seen := make(map[string]bool, len(tx.Signatures))
		for _, entry := range tx.Signatures {
			require.NotNil(t, entry)
			require.Contains(t, process.EnabledEnvelopeAlgorithms(true), keyid.Algorithm(entry.Algorithm))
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
// fixed pool of real ed25519 and ML-DSA-44 keys, with valid, corrupted, resized, mislabelled,
// unknown-algorithm and other keys' signatures, signers listed twice and stored public keys that are
// not the signer's, and compares the verifier with a reference written from the rules:
//   - an envelope is accepted only when every entry is a valid signature of a distinct signer of the
//     permission, under the algorithm it was registered with and by the key its key id names, the
//     weights reach the threshold, with wrapping int64 sums. A signer listed twice counts once, with
//     its first weight;
//   - a new transaction's envelope is admitted only when it is accepted and no signer is surplus (the
//     others alone still reach the threshold);
//   - an accepted envelope reports each entry's signer and weight, in order, and their total;
//   - the fee charged for the permission (process.PQSignerCount) covers every post-quantum signature
//     an admitted envelope makes the node verify.
func FuzzVerifyPermissionEnvelope(f *testing.F) {
	pool := newFuzzKeyPool(f)

	// threshold, then pairs of (signer key, weight), then one byte per envelope entry, then the position and
	// the mask of the entries that use them
	f.Add(int64(1), []byte{0, 1}, []byte{0}, uint16(0), []byte{})                                                  // one ed25519 signer
	f.Add(int64(2), []byte{0, 1, 3, 1}, []byte{0, 3}, uint16(0), []byte{})                                         // hybrid, threshold 2
	f.Add(int64(2), []byte{0, 1, 3, 1}, []byte{3}, uint16(0), []byte{})                                            // ML-DSA alone, below the threshold
	f.Add(int64(2), []byte{0, 1, 3, 1, 4, 1}, []byte{0, 3, 4}, uint16(0), []byte{})                                // a surplus signer
	f.Add(int64(2), []byte{3, 1, 4, 1, 5, 1}, []byte{3, 4}, uint16(0), []byte{})                                   // two of three ML-DSA
	f.Add(int64(1), []byte{3, 1}, []byte{3, 3}, uint16(0), []byte{})                                               // the same signer twice
	f.Add(int64(1), []byte{3, 1}, []byte{3 + 4*fuzzKeyCount}, uint16(0), []byte{})                                 // a corrupted signature
	f.Add(int64(1), []byte{3, 1}, []byte{3 + 6*fuzzKeyCount}, uint16(0), []byte{})                                 // labelled with the other algorithm
	f.Add(int64(1), []byte{0 | 0x40, 1}, []byte{0}, uint16(0), []byte{})                                           // registered under the other algorithm
	f.Add(int64(1), []byte{3, 1}, []byte{3 + 7*fuzzKeyCount}, uint16(0), []byte{})                                 // an algorithm not enabled
	f.Add(int64(1), []byte{0, 1}, []byte{6}, uint16(0), []byte{})                                                  // a key outside the permission
	f.Add(int64(math.MinInt64), []byte{0 | 0x80, 1, 3 | 0x80, 2}, []byte{0, 3}, uint16(0), []byte{})               // weights that wrap
	f.Add(int64(0), []byte{0, 0x80, 3, 0x7f}, []byte{0, 3}, uint16(0), []byte{})                                   // a zero threshold, a negative weight
	f.Add(int64(1), []byte{3, 1}, []byte{3 + 2*fuzzKeyCount}, uint16(0), []byte{0x01})                             // a masked first byte
	f.Add(int64(1), []byte{3, 1}, []byte{3 + 2*fuzzKeyCount}, uint16(mldsa44.SignatureSize-1), []byte{0x80, 0xff}) // a mask over both ends
	f.Add(int64(1), []byte{0, 1}, []byte{0 + 2*fuzzKeyCount}, uint16(32), []byte{0xff, 0xff})                      // a masked ed25519 signature
	f.Add(int64(1), []byte{3, 1}, []byte{3 + 2*fuzzKeyCount}, uint16(9), []byte{0, 0})                             // a mask that changes nothing
	f.Add(int64(1), []byte{3, 1}, []byte{3 + 3*fuzzKeyCount}, uint16(0), []byte{})                                 // an empty signature
	f.Add(int64(1), []byte{3, 1}, []byte{3 + 3*fuzzKeyCount}, uint16(mldsa44.SignatureSize+1), []byte{})           // one byte too long
	f.Add(int64(1), []byte{0, 1}, []byte{0 + 3*fuzzKeyCount}, uint16(mldsa44.SignatureSize), []byte{})             // ed25519 with ML-DSA's size
	f.Add(int64(1), []byte{3, 1}, []byte{3 + 1*fuzzKeyCount}, uint16(0), []byte{})                                 // another key's signature
	f.Add(int64(1), []byte{3 | 0x20, 1}, []byte{3 + 1*fuzzKeyCount}, uint16(0), []byte{})                          // the same, with that key stored for the signer
	f.Add(int64(1), []byte{3 | 0x20, 1}, []byte{3}, uint16(0), []byte{})                                           // the signer's signature, with another key stored
	f.Add(int64(3), []byte{0, 1, 0, 2}, []byte{0}, uint16(0), []byte{})                                            // listed twice, enough only if both count
	f.Add(int64(1), []byte{3, 1, 3, 5}, []byte{3}, uint16(0), []byte{})                                            // listed twice, the first is enough

	keyGen := signing.NewKeyGenerator(ed25519.NewEd25519())
	singleSigner := &singlesig.Ed25519Signer{}

	f.Fuzz(func(t *testing.T, threshold int64, signerSpec []byte, envelopeSpec []byte, position uint16, mask []byte) {
		permission, stored := pool.permission(threshold, signerSpec)
		envelope, entries := pool.envelope(envelopeSpec, int(position), mask)
		for i := range entries {
			entries[i].valid = entries[i].valid && entries[i].key.isStoredIn(stored)
		}

		signedBy, weight, err := process.VerifyPermissionEnvelope(keyGen, singleSigner, stored, permission, envelope, fuzzTxHash, forksOn)
		accepted := err == nil && process.CheckPermissionThreshold(permission, weight) == nil

		require.Equal(t, referenceAccepts(permission, entries), accepted,
			"threshold %d, signers %x, envelope %x, position %d, mask %x: verifier error %v",
			threshold, signerSpec, envelopeSpec, position, mask, err)
		admitted := accepted && process.CheckNoSurplusSignatures(permission, envelope, forksOn) == nil
		require.Equal(t, accepted && !referenceHasSurplus(permission, entries), admitted,
			"threshold %d, signers %x, envelope %x: the rule for a new transaction", threshold, signerSpec, envelopeSpec)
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
		if !admitted {
			return
		}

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
	public    []byte // what the account stores for the key; empty for ed25519
	signature []byte
}

// isStoredIn tells whether the account's stored public key, if the key needs one, is the key's own
func (k fuzzKey) isStoredIn(stored storedKeys) bool {
	return k.algorithm == transaction.SignatureAlgorithm_SigEd25519 ||
		bytes.Equal(k.public, stored[string(kapps.PermissionKeyStorageKey(k.id))])
}

type fuzzKeyPool struct {
	keys []fuzzKey
}

func newFuzzKeyPool(tb testing.TB) *fuzzKeyPool {
	tb.Helper()
	pool := &fuzzKeyPool{}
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
		pool.keys = append(pool.keys, fuzzKey{algorithm: transaction.SignatureAlgorithm_SigMLDSA44, id: id, public: public, signature: signature})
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

// permission lists the pool keys the spec names, with their weights, and returns it with the public
// keys the account stores. The last key is never listed. A key byte with bit 0x80 set gets the
// weight math.MaxInt64 - w, which for a negative w wraps to near math.MinInt64, so sums wrap; one
// with bit 0x40 set lists the key under the other enabled algorithm than its own; one with bit 0x20
// set stores the public key of another ML-DSA-44 key for an ML-DSA-44 signer.
func (p *fuzzKeyPool) permission(threshold int64, spec []byte) (*state.Permission, storedKeys) {
	permission := &state.Permission{Threshold: threshold}
	stored := storedKeys{}
	for _, key := range p.keys {
		if len(key.public) > 0 {
			stored.store(key.id, key.public)
		}
	}
	for i := 0; i+1 < len(spec) && len(permission.Signers) < core.MaxPermissionSigners; i += 2 {
		index := int(spec[i]&0x1f) % (fuzzKeyCount - 1)
		weight := int64(int8(spec[i+1]))
		if spec[i]&0x80 != 0 {
			weight = math.MaxInt64 - weight
		}
		key := p.keys[index]
		algorithm := key.algorithm
		if spec[i]&0x40 != 0 {
			algorithm = otherAlgorithm(algorithm)
		}
		if spec[i]&0x20 != 0 && len(key.public) > 0 {
			stored.store(key.id, p.nextKey(index).public)
		}
		permission.Signers = append(permission.Signers, &state.Key{
			Address: key.id, Weight: weight, Algorithm: uint32(algorithm), // #nosec G115 -- small enum
		})
	}

	return permission, stored
}

// nextKey is the pool's next key of the same algorithm as the one at index, around the end
func (p *fuzzKeyPool) nextKey(index int) fuzzKey {
	for i := 1; i < len(p.keys); i++ {
		key := p.keys[(index+i)%len(p.keys)]
		if key.algorithm == p.keys[index].algorithm {
			return key
		}
	}
	panic("the pool has one key of that algorithm")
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
// done to its signature. position is where the mask is applied, around the signature's end, or the
// length a signature is cut or padded to.
func (p *fuzzKeyPool) envelope(spec []byte, position int, mask []byte) ([]*transaction.TxSignature, []fuzzEntry) {
	envelope := make([]*transaction.TxSignature, 0, len(spec))
	entries := make([]fuzzEntry, 0, len(spec))
	for _, b := range spec {
		index := int(b) % fuzzKeyCount
		key := p.keys[index]
		signature := bytes.Clone(key.signature)
		entry := &transaction.TxSignature{Algorithm: key.algorithm, KeyId: bytes.Clone(key.id), Signature: signature}
		info := fuzzEntry{key: key, valid: true, wellFormed: true}

		switch int(b) / fuzzKeyCount % 8 {
		case 1: // another key's signature, of the same algorithm
			entry.Signature = bytes.Clone(p.nextKey(index).signature)
			info.valid = false
		case 2: // the fuzzer's mask over the signature
			for i := range mask {
				signature[(position+i)%len(signature)] ^= mask[i]
			}
			info.valid = bytes.Equal(signature, key.signature)
		case 3: // the fuzzer's length
			entry.Signature = make([]byte, position)
			copy(entry.Signature, signature)
			info.wellFormed = position == len(signature)
			info.valid = info.wellFormed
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

// referenceAccepts restates the verifier's rules without its code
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
	return total >= permission.Threshold
}

// referenceHasSurplus tells whether an accepted envelope has a signer the threshold doesn't need
func referenceHasSurplus(permission *state.Permission, entries []fuzzEntry) bool {
	weights, _ := referenceWeights(permission, entries)
	var total int64
	for _, weight := range weights {
		total += weight
	}
	return hasSurplus(weights, total, permission.Threshold)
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
