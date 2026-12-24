package process_test

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/crypto/signing"
	"github.com/klever-io/klever-go/crypto/signing/ed25519"
	"github.com/klever-io/klever-go/crypto/signing/ed25519/singlesig"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/crypto/signing/mldsa44"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const keyIDVectorsPath = "../../crypto/signing/keyid/testdata/keyid_vectors.json"

// envelopeEntries signs txHash with each signer and wraps the signatures in ed25519 envelope entries
func envelopeEntries(t *testing.T, txHash []byte, signers ...permissionSigner) []*transaction.TxSignature {
	signatures := signAll(t, txHash, signers...)
	entries := make([]*transaction.TxSignature, 0, len(signers))
	for i, s := range signers {
		entries = append(entries, &transaction.TxSignature{
			Algorithm: transaction.SignatureAlgorithm_SigEd25519,
			KeyId:     s.address,
			Signature: signatures[i],
		})
	}

	return entries
}

// forksOn enables every algorithm the envelope knows
const forksOn = process.EnvelopeForks(true)

func TestCheckSignatureFields(t *testing.T) {
	t.Parallel()

	legacy := [][]byte{make([]byte, 64)}
	envelope := []*transaction.TxSignature{{}}

	cases := []struct {
		name     string
		legacy   [][]byte
		envelope []*transaction.TxSignature
		enabled  bool
		want     error
	}{
		{name: "legacy, flag off", legacy: legacy},
		{name: "legacy, flag on", legacy: legacy, enabled: true},
		{name: "nothing, flag off"},
		{name: "envelope, flag on", envelope: envelope, enabled: true},
		{name: "envelope, flag off", envelope: envelope, want: process.ErrSignatureEnvelopeNotEnabled},
		{name: "both, flag off", legacy: legacy, envelope: envelope, want: process.ErrSignatureEnvelopeNotEnabled},
		{name: "both, flag on", legacy: legacy, envelope: envelope, enabled: true, want: process.ErrMixedSignatureFields},
	}

	for _, tc := range cases {
		err := process.CheckSignatureFields(tc.legacy, tc.envelope, tc.enabled)
		assert.ErrorIs(t, err, tc.want, tc.name)
		if tc.want == nil {
			assert.NoError(t, err, tc.name)
		}
	}
}

func TestCheckSignatureEnvelope(t *testing.T) {
	t.Parallel()

	keyA := make([]byte, keyid.Size)
	valid := func() *transaction.TxSignature {
		return &transaction.TxSignature{KeyId: keyA, Signature: make([]byte, 64)}
	}

	tooMany := make([]*transaction.TxSignature, 0, core.MaxPermissionSigners+1)
	for i := 0; i <= core.MaxPermissionSigners; i++ {
		entry := valid()
		entry.KeyId = append([]byte{byte(i)}, make([]byte, keyid.Size-1)...)
		tooMany = append(tooMany, entry)
	}

	withUnknown := valid()
	withUnknown.ProtoReflect().SetUnknown([]byte{0x2a, 0x01, 0x00})

	cases := []struct {
		name     string
		envelope []*transaction.TxSignature
		want     error
	}{
		{name: "empty", want: common.ErrNoSignatures},
		{name: "too many", envelope: tooMany, want: common.ErrExceedsMaxSignatures},
		{name: "nil entry", envelope: []*transaction.TxSignature{nil}, want: process.ErrInvalidSignatureEnvelope},
		{name: "unknown field", envelope: []*transaction.TxSignature{withUnknown}, want: process.ErrInvalidSignatureEnvelope},
		{name: "negative algorithm", envelope: []*transaction.TxSignature{{Algorithm: -1, KeyId: keyA, Signature: make([]byte, 64)}}, want: process.ErrSignatureAlgorithmNotEnabled},
		{name: "unknown algorithm", envelope: []*transaction.TxSignature{{Algorithm: 99, KeyId: keyA, Signature: make([]byte, 64)}}, want: process.ErrSignatureAlgorithmNotEnabled},
		{name: "known, not enabled", envelope: []*transaction.TxSignature{{Algorithm: transaction.SignatureAlgorithm_SigFalcon512Round3, KeyId: keyA, Signature: make([]byte, 64)}}, want: process.ErrSignatureAlgorithmNotEnabled},
		{name: "short key id", envelope: []*transaction.TxSignature{{KeyId: keyA[:31], Signature: make([]byte, 64)}}, want: process.ErrInvalidSignatureEnvelope},
		{name: "long signature", envelope: []*transaction.TxSignature{{KeyId: keyA, Signature: make([]byte, 65)}}, want: common.ErrInvalidSignatureLength},
		{name: "public key", envelope: []*transaction.TxSignature{{KeyId: keyA, Signature: make([]byte, 64), PublicKey: keyA}}, want: process.ErrEnvelopePublicKeyNotAccepted},
		{name: "duplicate key id", envelope: []*transaction.TxSignature{valid(), valid()}, want: common.ErrDupSignature},
		{name: "valid", envelope: []*transaction.TxSignature{valid()}},
	}

	for _, tc := range cases {
		err := process.CheckSignatureEnvelope(tc.envelope, forksOn)
		if tc.want == nil {
			assert.NoError(t, err, tc.name)
			continue
		}
		assert.ErrorIs(t, err, tc.want, tc.name)
	}
}

// TestFindEnvelopeSigner_SharedKeyIDVectors runs every KLC-3127 vector through the signer lookup:
// a signer registered under keyid.KeyID(alg, pk) is found by that key id and algorithm, and by no
// other algorithm.
func TestFindEnvelopeSigner_SharedKeyIDVectors(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile(keyIDVectorsPath)
	require.NoError(t, err)

	var file struct {
		Vectors []struct {
			Name      string `json:"name"`
			Algorithm uint32 `json:"algorithm"`
			PublicKey string `json:"publicKey"`
			KeyID     string `json:"keyId"`
		} `json:"vectors"`
	}
	require.NoError(t, json.Unmarshal(raw, &file))
	require.NotEmpty(t, file.Vectors)

	signers := make([]*state.Key, 0, len(file.Vectors))
	for _, row := range file.Vectors {
		publicKey, err := hex.DecodeString(row.PublicKey)
		require.NoError(t, err, row.Name)

		id, err := keyid.KeyID(keyid.Algorithm(row.Algorithm), publicKey)
		require.NoError(t, err, row.Name)
		require.Equal(t, row.KeyID, hex.EncodeToString(id), row.Name)

		signers = append(signers, &state.Key{Address: id, Weight: 1, Algorithm: row.Algorithm})
	}

	for i, signer := range signers {
		alg := keyid.Algorithm(signer.Algorithm)
		assert.Equal(t, i, process.FindEnvelopeSigner(signers, alg, signer.Address), file.Vectors[i].Name)

		other := keyid.MLDSA44
		if alg == keyid.MLDSA44 {
			other = keyid.Ed25519
		}
		assert.Equal(t, -1, process.FindEnvelopeSigner(signers, other, signer.Address),
			"%s must not be found under %s", file.Vectors[i].Name, other)
	}
}

func TestVerifyPermissionEnvelope(t *testing.T) {
	t.Parallel()

	keyGen := signing.NewKeyGenerator(ed25519.NewEd25519())
	signer := &singlesig.Ed25519Signer{}
	txHash := []byte("tx hash")
	first := newPermissionSigner(t, 1)
	second := newPermissionSigner(t, 2)
	outsider := newPermissionSigner(t, 3)

	permission := &state.Permission{
		Threshold: 3,
		Signers: []*state.Key{
			{Address: first.address, Weight: 1},
			{Address: second.address, Weight: 2},
		},
	}

	t.Run("each signer verified and weighed", func(t *testing.T) {
		t.Parallel()

		signedBy, weight, err := process.VerifyPermissionEnvelope(keyGen, signer, nil, permission, envelopeEntries(t, txHash, second, first), txHash, forksOn)
		require.NoError(t, err)
		assert.Equal(t, int64(3), weight)
		assert.Equal(t, [][]byte{second.address, []byte("2"), first.address, []byte("1")}, signedBy)
	})

	t.Run("same signer twice", func(t *testing.T) {
		t.Parallel()

		_, _, err := process.VerifyPermissionEnvelope(keyGen, signer, nil, permission, envelopeEntries(t, txHash, first, first), txHash, forksOn)
		assert.ErrorIs(t, err, common.ErrDupSignature)
	})

	t.Run("signer outside the permission", func(t *testing.T) {
		t.Parallel()

		_, _, err := process.VerifyPermissionEnvelope(keyGen, signer, nil, permission, envelopeEntries(t, txHash, outsider), txHash, forksOn)
		assert.ErrorIs(t, err, common.ErrInvalidSignature)
	})

	t.Run("signature by another key", func(t *testing.T) {
		t.Parallel()

		entries := envelopeEntries(t, txHash, outsider)
		entries[0].KeyId = first.address
		_, _, err := process.VerifyPermissionEnvelope(keyGen, signer, nil, permission, entries, txHash, forksOn)
		assert.ErrorIs(t, err, common.ErrInvalidSignature)
	})

	t.Run("signature over another hash", func(t *testing.T) {
		t.Parallel()

		_, _, err := process.VerifyPermissionEnvelope(keyGen, signer, nil, permission, envelopeEntries(t, []byte("other"), first), txHash, forksOn)
		assert.ErrorIs(t, err, common.ErrInvalidSignature)
	})

	t.Run("wrong algorithm", func(t *testing.T) {
		t.Parallel()

		entries := envelopeEntries(t, txHash, first)
		entries[0].Algorithm = transaction.SignatureAlgorithm_SigMLDSA65
		_, _, err := process.VerifyPermissionEnvelope(keyGen, signer, nil, permission, entries, txHash, forksOn)
		assert.ErrorIs(t, err, process.ErrSignatureAlgorithmNotEnabled)
	})

	t.Run("wrong size", func(t *testing.T) {
		t.Parallel()

		entries := envelopeEntries(t, txHash, first)
		entries[0].Signature = entries[0].Signature[:63]
		_, _, err := process.VerifyPermissionEnvelope(keyGen, signer, nil, permission, entries, txHash, forksOn)
		assert.ErrorIs(t, err, common.ErrInvalidSignatureLength)
	})

	t.Run("signer registered under another algorithm", func(t *testing.T) {
		t.Parallel()

		pqPermission := &state.Permission{Threshold: 1, Signers: []*state.Key{
			{Address: first.address, Weight: 1, Algorithm: uint32(keyid.MLDSA44)},
		}}
		_, _, err := process.VerifyPermissionEnvelope(keyGen, signer, nil, pqPermission, envelopeEntries(t, txHash, first), txHash, forksOn)
		assert.ErrorIs(t, err, common.ErrInvalidSignature)
	})
}

// A new transaction's envelope carries only the signatures its permission's threshold needs: the fee
// is per signature, and a relayer must not be able to pad a tx after it was signed. The verifier,
// which block processing also runs, counts every signature.
func TestCheckNoSurplusSignatures(t *testing.T) {
	t.Parallel()

	keyGen := signing.NewKeyGenerator(ed25519.NewEd25519())
	signer := &singlesig.Ed25519Signer{}
	txHash := []byte("tx hash")
	first := newPermissionSigner(t, 1)
	second := newPermissionSigner(t, 2)
	third := newPermissionSigner(t, 3)

	permission := func(threshold int64, weights ...int64) *state.Permission {
		p := &state.Permission{Threshold: threshold}
		for i, s := range []permissionSigner{first, second, third}[:len(weights)] {
			p.Signers = append(p.Signers, &state.Key{Address: s.address, Weight: weights[i]})
		}
		return p
	}

	tests := []struct {
		name       string
		permission *state.Permission
		signers    []permissionSigner
		wantWeight int64
		wantErr    error
	}{
		{name: "2-of-3 signed by two", permission: permission(2, 1, 1, 1), signers: []permissionSigner{first, third}, wantWeight: 2},
		{name: "2-of-3 signed by all three", permission: permission(2, 1, 1, 1), signers: []permissionSigner{first, second, third}, wantWeight: 3, wantErr: process.ErrSurplusSignatures},
		{name: "a heavy signer alone", permission: permission(2, 2, 1, 1), signers: []permissionSigner{first}, wantWeight: 2},
		{name: "two light signers instead of the heavy one", permission: permission(2, 2, 1, 1), signers: []permissionSigner{second, third}, wantWeight: 2},
		{name: "a light signer next to the heavy one", permission: permission(2, 2, 1, 1), signers: []permissionSigner{third, first}, wantWeight: 3, wantErr: process.ErrSurplusSignatures},
		{name: "a zero-weight signer adds nothing", permission: permission(1, 1, 0), signers: []permissionSigner{first, second}, wantWeight: 1, wantErr: process.ErrSurplusSignatures},
		{name: "below the threshold is left to the threshold check", permission: permission(3, 1, 1, 1), signers: []permissionSigner{first, second}, wantWeight: 2},
		{name: "every signature needed past the threshold", permission: permission(3, 2, 2, 2), signers: []permissionSigner{first, second}, wantWeight: 4},
		// permissions written before FixAuditChangesV3 may hold a threshold of zero or below
		{name: "threshold 0, one signature", permission: permission(0, 1, 1), signers: []permissionSigner{first}, wantWeight: 1},
		{name: "threshold 0, two signatures", permission: permission(0, 1, 1), signers: []permissionSigner{first, second}, wantWeight: 2, wantErr: process.ErrSurplusSignatures},
		{name: "one zero-weight signature is left to the threshold check", permission: permission(1, 0), signers: []permissionSigner{first}, wantWeight: 0},
		{name: "a negative-weight signer is never needed", permission: permission(1, 2, -1), signers: []permissionSigner{first, second}, wantWeight: 1, wantErr: process.ErrSurplusSignatures},
		// pre-FixAuditChangesV3 weight sums could wrap: removing the weight-1 signer still leaves
		// MaxInt64 - 1, even though dropping the lightest (-1) wraps below the threshold
		{name: "a surplus signer hidden by an int64 wrap", permission: permission(5, math.MaxInt64, 1, -1), signers: []permissionSigner{first, second, third},
			wantWeight: math.MaxInt64, wantErr: process.ErrSurplusSignatures},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			entries := envelopeEntries(t, txHash, tc.signers...)
			require.ErrorIs(t, process.CheckNoSurplusSignatures(tc.permission, entries, forksOn), tc.wantErr)

			_, weight, err := process.VerifyPermissionEnvelope(keyGen, signer, nil, tc.permission, entries, txHash, forksOn)
			require.NoError(t, err)
			assert.Equal(t, tc.wantWeight, weight)
		})
	}

	t.Run("a malformed envelope and an unknown signer keep the verifier's errors", func(t *testing.T) {
		t.Parallel()

		assert.ErrorIs(t, process.CheckNoSurplusSignatures(permission(1, 1), []*transaction.TxSignature{nil}, forksOn),
			process.ErrInvalidSignatureEnvelope)
		assert.ErrorIs(t, process.CheckNoSurplusSignatures(permission(1, 1), envelopeEntries(t, txHash, second), forksOn),
			common.ErrInvalidSignature)
	})
}

// TestLegacySignatures_IgnoreNonEd25519Signers covers the KLC-2928 finding: a post-quantum signer
// whose key id happens to be a valid ed25519 point must add no weight through the legacy field,
// even when someone holds the matching ed25519 private key.
func TestLegacySignatures_IgnoreNonEd25519Signers(t *testing.T) {
	t.Parallel()

	keyGen := signing.NewKeyGenerator(ed25519.NewEd25519())
	signer := &singlesig.Ed25519Signer{}
	txHash := []byte("tx hash")
	classic := newPermissionSigner(t, 1)
	// pointKey's address is a valid ed25519 public key, registered as if it were an ML-DSA-44 key id
	pointKey := newPermissionSigner(t, 2)

	hybrid := &state.Permission{
		Threshold: 2,
		Signers: []*state.Key{
			{Address: classic.address, Weight: 1},
			{Address: pointKey.address, Weight: 1, Algorithm: uint32(keyid.MLDSA44)},
		},
	}

	signerKeys, err := process.LoadPermissionSignerKeys(keyGen, hybrid.Signers)
	require.NoError(t, err)
	assert.Len(t, signerKeys, 1, "only the ed25519 signer gets an ed25519 key")
	assert.Contains(t, signerKeys, string(classic.address))

	_, _, err = process.VerifyPermissionSignatures(signer, hybrid, signerKeys, signAll(t, txHash, classic, pointKey), txHash)
	assert.ErrorIs(t, err, common.ErrInvalidSignature, "the PQ signer's ed25519 signature matches no signer")

	signerKeys, err = process.LoadPermissionSignerKeys(keyGen, hybrid.Signers)
	require.NoError(t, err)
	_, weight, err := process.VerifyPermissionSignatures(signer, hybrid, signerKeys, signAll(t, txHash, classic), txHash)
	require.NoError(t, err)
	assert.Equal(t, int64(1), weight, "the classic key alone stays below the hybrid threshold")
	assert.ErrorIs(t, process.CheckPermissionThreshold(hybrid, weight), common.ErrSignatureThreshold)
}

func ExampleVerifyPermissionEnvelope() {
	keyGen := signing.NewKeyGenerator(ed25519.NewEd25519())
	private, public := keyGen.GeneratePair()
	address, _ := public.ToByteArray()
	txHash := []byte("tx hash")
	signature, _ := (&singlesig.Ed25519Signer{}).Sign(private, txHash)

	permission := &state.Permission{Threshold: 1, Signers: []*state.Key{{Address: address, Weight: 1}}}
	envelope := []*transaction.TxSignature{{
		Algorithm: transaction.SignatureAlgorithm_SigEd25519,
		KeyId:     address,
		Signature: signature,
	}}

	_, weight, err := process.VerifyPermissionEnvelope(keyGen, &singlesig.Ed25519Signer{}, nil, permission, envelope, txHash, forksOn)
	fmt.Println(weight, err)
	// Output: 1 <nil>
}

// KLC-3240: the envelope takes ed25519 and, once its own fork is active, each algorithm of pqsig
func TestEnvelopeAlgorithms_WaitForTheirFork(t *testing.T) {
	t.Parallel()

	assert.Equal(t, []keyid.Algorithm{keyid.Ed25519}, process.EnabledEnvelopeAlgorithms(false))
	assert.Equal(t, []keyid.Algorithm{keyid.Ed25519, keyid.MLDSA44}, process.EnabledEnvelopeAlgorithms(true), "KLC-2925 adds ML-DSA-44")

	envelope := []*transaction.TxSignature{mldsaEntry(make([]byte, keyid.Size), make([]byte, mldsa44.SignatureSize))}
	require.NoError(t, process.CheckSignatureEnvelope(envelope, forksOn))
	require.ErrorIs(t, process.CheckSignatureEnvelope(envelope, process.EnvelopeForks(false)), process.ErrSignatureAlgorithmNotEnabled)
	_, _, err := process.VerifyPermissionEnvelope(nil, nil, nil, mldsaPermission(1, mldsaSigner(envelope[0].KeyId)), envelope, nil, process.EnvelopeForks(false))
	require.ErrorIs(t, err, process.ErrSignatureAlgorithmNotEnabled)
}
