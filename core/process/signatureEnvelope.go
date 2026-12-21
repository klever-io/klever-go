package process

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/crypto"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/crypto/signing/mldsa44"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/kapps"
)

// The checks below cover the field-9 signature envelope (PQSignaturesV1, design doc §4.3 and §4.4).
// The interceptor runs the structure checks; transaction admission and block processing run the
// same structure checks again and then verify, so the three sites can't drift apart.

// ErrSignatureEnvelopeNotEnabled signals a field-9 signature envelope before PQSignaturesV1
var ErrSignatureEnvelopeNotEnabled = errors.New("signature envelope not enabled")

// ErrMixedSignatureFields signals a transaction that carries both the legacy signatures and the envelope
var ErrMixedSignatureFields = errors.New("transaction carries both legacy signatures and a signature envelope")

// ErrSignatureAlgorithmNotEnabled signals an envelope entry whose algorithm is unknown or not enabled
var ErrSignatureAlgorithmNotEnabled = errors.New("signature algorithm not enabled")

// ErrInvalidSignatureEnvelope signals an envelope entry with a malformed field
var ErrInvalidSignatureEnvelope = errors.New("invalid signature envelope")

// ErrEnvelopePublicKeyNotAccepted signals an envelope entry that reveals a public key, which only
// a PQ-native account's first spend may do, from fork B on
var ErrEnvelopePublicKeyNotAccepted = errors.New("signature envelope public key not accepted")

// ErrSurplusSignatures signals an envelope that still reaches the permission's threshold without
// one of its signatures: an envelope carries only the signatures the threshold needs
var ErrSurplusSignatures = errors.New("signature envelope carries a signature the threshold doesn't need")

// ed25519SignatureSize is the exact length of an ed25519 signature (RFC 8032)
const ed25519SignatureSize = 64

// PermissionKeyReader reads a permission signer's stored public key: the sending account's data
// trie, where registration wrote it (KLC-2925). state.UserAccountHandler implements it.
type PermissionKeyReader interface {
	RetrieveValue(key []byte) ([]byte, error)
}

// envelopeVerifyFunc verifies one envelope signature over message against the permission signer
// it names. Any error it returns is reported as common.ErrInvalidSignature.
type envelopeVerifyFunc func(
	keyGen crypto.KeyGenerator,
	singleSigner crypto.SingleSigner,
	keys PermissionKeyReader,
	signer *state.Key,
	message []byte,
	signature []byte,
) error

// envelopeAlgorithm is an algorithm the envelope accepts: its exact signature size and its verifier
type envelopeAlgorithm struct {
	signatureSize int
	verify        envelopeVerifyFunc
}

// envelopeAlgorithms lists the algorithms enabled in the envelope under PQSignaturesV1. It is a
// subset of the closed keyid registry, so an id that isn't listed here is refused whether it is
// unknown, reserved or not enabled yet. Account registration accepts exactly these algorithms
// (EnvelopeAlgorithmEnabled), so an account can't register a signer it can't sign with.
var envelopeAlgorithms = map[keyid.Algorithm]envelopeAlgorithm{
	keyid.Ed25519: {signatureSize: ed25519SignatureSize, verify: verifyEd25519Signer},
	keyid.MLDSA44: {signatureSize: mldsa44.SignatureSize, verify: verifyMLDSA44Signer},
}

// errStoredKeyMismatch signals a stored public key whose key id is not the signer's address
var errStoredKeyMismatch = errors.New("stored public key does not match the signer's key id")

// EnvelopeAlgorithmEnabled reports whether the envelope verifies an algorithm once PQSignaturesV1
// is active. Ed25519 is always enabled.
func EnvelopeAlgorithmEnabled(alg keyid.Algorithm) bool {
	_, ok := envelopeAlgorithms[alg]
	return ok
}

// verifyEd25519Signer verifies an ed25519 signature: an ed25519 signer's key id is its public key
func verifyEd25519Signer(
	keyGen crypto.KeyGenerator,
	singleSigner crypto.SingleSigner,
	_ PermissionKeyReader,
	signer *state.Key,
	message []byte,
	signature []byte,
) error {
	publicKey, err := keyGen.PublicKeyFromByteArray(signer.Address)
	if err != nil {
		return err
	}

	return singleSigner.Verify(publicKey, message, signature)
}

// verifyMLDSA44Signer verifies an ML-DSA-44 signature with the public key stored for the signer.
// The stored key's id is checked against the signer's address, so verification doesn't rest on
// every data-trie writer honouring the protected prefix.
func verifyMLDSA44Signer(
	_ crypto.KeyGenerator,
	_ crypto.SingleSigner,
	keys PermissionKeyReader,
	signer *state.Key,
	message []byte,
	signature []byte,
) error {
	if keys == nil {
		return ErrNilPermissionKeyReader
	}
	publicKey, err := keys.RetrieveValue(kapps.PermissionKeyStorageKey(signer.Address))
	if err != nil {
		return err
	}
	id, err := keyid.KeyID(keyid.MLDSA44, publicKey)
	if err != nil {
		return err
	}
	if !bytes.Equal(id, signer.Address) {
		return errStoredKeyMismatch
	}

	return mldsa44.Verify(publicKey, message, signature)
}

// ErrNilPermissionKeyReader signals an envelope verified without the account's stored keys
var ErrNilPermissionKeyReader = errors.New("nil permission key reader")

// CheckSignatureFields returns an error if a transaction carries the envelope before
// PQSignaturesV1, or carries both the legacy signatures and the envelope. A transaction without
// an envelope always passes, so the legacy path is unchanged with the flag off.
func CheckSignatureFields(legacy [][]byte, envelope []*transaction.TxSignature, envelopeEnabled bool) error {
	if len(envelope) == 0 {
		return nil
	}
	if !envelopeEnabled {
		return ErrSignatureEnvelopeNotEnabled
	}
	if len(legacy) > 0 {
		return ErrMixedSignatureFields
	}

	return nil
}

// CheckSignatureEnvelope checks the envelope's structure without verifying anything: between 1 and
// core.MaxPermissionSigners entries, each with an enabled algorithm, a key id of keyid.Size bytes,
// the exact signature size for its algorithm, no public key and no unknown fields, and one entry
// per key id. The envelope is outside the transaction hash, so a relayer could otherwise pad it.
func CheckSignatureEnvelope(envelope []*transaction.TxSignature) error {
	if len(envelope) == 0 {
		return common.ErrNoSignatures
	}
	if len(envelope) > core.MaxPermissionSigners {
		return common.ErrExceedsMaxSignatures
	}

	seen := make(map[string]struct{}, len(envelope))
	for _, entry := range envelope {
		err := checkEnvelopeEntry(entry)
		if err != nil {
			return err
		}

		// a permission never holds two signers with the same address, so a key id names one
		// signer, and two entries for it are the same signer counted twice
		if _, ok := seen[string(entry.KeyId)]; ok {
			return common.ErrDupSignature
		}
		seen[string(entry.KeyId)] = struct{}{}
	}

	return nil
}

func checkEnvelopeEntry(entry *transaction.TxSignature) error {
	if entry == nil {
		return fmt.Errorf("%w: nil entry", ErrInvalidSignatureEnvelope)
	}
	if len(entry.ProtoReflect().GetUnknown()) > 0 {
		return fmt.Errorf("%w: unknown fields", ErrInvalidSignatureEnvelope)
	}

	_, info, err := envelopeAlgorithmOf(entry)
	if err != nil {
		return err
	}
	if len(entry.KeyId) != keyid.Size {
		return fmt.Errorf("%w: key id is %d bytes, want %d", ErrInvalidSignatureEnvelope, len(entry.KeyId), keyid.Size)
	}
	if len(entry.Signature) != info.signatureSize {
		return common.ErrInvalidSignatureLength
	}
	if len(entry.PublicKey) > 0 {
		return ErrEnvelopePublicKeyNotAccepted
	}

	return nil
}

func envelopeAlgorithmOf(entry *transaction.TxSignature) (keyid.Algorithm, envelopeAlgorithm, error) {
	// proto3 enums are open: a negative or unlisted number still decodes
	if entry.Algorithm < 0 {
		return 0, envelopeAlgorithm{}, fmt.Errorf("%w: %d", ErrSignatureAlgorithmNotEnabled, entry.Algorithm)
	}

	alg := keyid.Algorithm(entry.Algorithm) // #nosec G115 -- checked non-negative above
	info, ok := envelopeAlgorithms[alg]
	if !ok {
		return 0, envelopeAlgorithm{}, fmt.Errorf("%w: %s", ErrSignatureAlgorithmNotEnabled, alg)
	}

	return alg, info, nil
}

// FindEnvelopeSigner returns the index of the signer whose key id and algorithm match, or -1.
// Matching the algorithm as well as the key id keeps a signer from being verified under an
// algorithm it was not registered with.
func FindEnvelopeSigner(signers []*state.Key, alg keyid.Algorithm, keyID []byte) int {
	for i, signer := range signers {
		if keyid.Algorithm(signer.Algorithm) == alg && bytes.Equal(signer.Address, keyID) {
			return i
		}
	}

	return -1
}

// VerifyPermissionEnvelope checks the envelope's structure, finds each entry's signer in the
// permission by key id and algorithm, refuses signatures the threshold doesn't need
// (ErrSurplusSignatures), and only then verifies each signature. Each signer counts once: the
// structure check allows one entry per key id, and an entry finds only the signer whose address is
// that key id. It returns the signers that signed, each followed by its weight, and their total
// weight, in the same form as VerifyPermissionSignatures. A signature that doesn't verify, or names
// no signer of the permission, is common.ErrInvalidSignature. Whether the weight reaches the
// threshold is left to CheckPermissionThreshold. keys reads the public keys of the account's
// non-ed25519 signers.
func VerifyPermissionEnvelope(
	keyGen crypto.KeyGenerator,
	singleSigner crypto.SingleSigner,
	keys PermissionKeyReader,
	permission *state.Permission,
	envelope []*transaction.TxSignature,
	txHash []byte,
) ([][]byte, int64, error) {
	err := CheckSignatureEnvelope(envelope)
	if err != nil {
		return nil, 0, err
	}

	signers, err := envelopeSigners(permission, envelope)
	if err != nil {
		return nil, 0, err
	}

	err = checkNoSurplusSignatures(permission, signers)
	if err != nil {
		return nil, 0, err
	}

	var signedBy [][]byte
	var signWeight int64

	for i, entry := range envelope {
		signer := signers[i].key
		if signers[i].algorithm.verify(keyGen, singleSigner, keys, signer, txHash, entry.Signature) != nil {
			return nil, 0, common.ErrInvalidSignature
		}

		signedBy = append(signedBy, signer.Address, []byte(fmt.Sprintf("%d", signer.Weight)))
		signWeight += signer.Weight
	}

	return signedBy, signWeight, nil
}

// envelopeSigner is an envelope entry's signer in the permission, with its algorithm's verifier
type envelopeSigner struct {
	key       *state.Key
	algorithm envelopeAlgorithm
}

// envelopeSigners finds each entry's signer in the permission by key id and algorithm. An entry
// that names no signer of the permission is common.ErrInvalidSignature.
func envelopeSigners(permission *state.Permission, envelope []*transaction.TxSignature) ([]envelopeSigner, error) {
	signers := make([]envelopeSigner, 0, len(envelope))
	for _, entry := range envelope {
		alg, info, err := envelopeAlgorithmOf(entry)
		if err != nil {
			return nil, err
		}

		index := FindEnvelopeSigner(permission.Signers, alg, entry.KeyId)
		if index < 0 {
			return nil, common.ErrInvalidSignature
		}
		signers = append(signers, envelopeSigner{key: permission.Signers[index], algorithm: info})
	}

	return signers, nil
}

// checkNoSurplusSignatures refuses an envelope that still reaches the threshold without one of its
// signers (see surplusSigner). The rule runs before any signature is verified.
func checkNoSurplusSignatures(permission *state.Permission, signers []envelopeSigner) error {
	weights := make([]int64, len(signers))
	for i, signer := range signers {
		weights[i] = signer.key.Weight
	}

	index, total := surplusSigner(weights, permission.Threshold)
	if index < 0 {
		return nil
	}

	return fmt.Errorf("%w: weight %d without a signer of weight %d still reaches the threshold %d",
		ErrSurplusSignatures, total-weights[index], weights[index], permission.Threshold)
}

// surplusSigner returns the index of a signer whose weight the others don't need to reach the
// threshold, or -1 when there is none, and the weights' total. Each signer is tested, with the same
// wrapping int64 sum CheckPermissionThreshold uses: permissions written before FixAuditChangesV3
// may hold weights of zero or below, and weight sums that overflowed, so shortcuts such as "drop
// the lightest" are not exact. One signature is never surplus, because an envelope can't be empty.
func surplusSigner(weights []int64, threshold int64) (int, int64) {
	var total int64
	for _, weight := range weights {
		total += weight
	}
	if len(weights) < 2 {
		return -1, total
	}

	for i, weight := range weights {
		if total-weight >= threshold {
			return i, total
		}
	}

	return -1, total
}
