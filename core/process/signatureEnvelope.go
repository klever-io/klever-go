package process

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/crypto"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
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

// envelopeVerifyFunc verifies one envelope signature over message against the permission signer
// it names
type envelopeVerifyFunc func(
	keyGen crypto.KeyGenerator,
	singleSigner crypto.SingleSigner,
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
// unknown, reserved or not enabled yet. KLC-2923 enables ed25519 only; ML-DSA-44 joins in KLC-2925.
var envelopeAlgorithms = map[keyid.Algorithm]envelopeAlgorithm{
	keyid.Ed25519: {signatureSize: ed25519SignatureSize, verify: verifyEd25519Signer},
}

// verifyEd25519Signer verifies an ed25519 signature: an ed25519 signer's key id is its public key
func verifyEd25519Signer(
	keyGen crypto.KeyGenerator,
	singleSigner crypto.SingleSigner,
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
// threshold is left to CheckPermissionThreshold.
func VerifyPermissionEnvelope(
	keyGen crypto.KeyGenerator,
	singleSigner crypto.SingleSigner,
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
		if signers[i].algorithm.verify(keyGen, singleSigner, signer, txHash, entry.Signature) != nil {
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
// signers. Dropping the lightest signer keeps the most weight, so it is the only one to test. The
// rule bounds an envelope, and the fee per signature, to what the threshold needs, and it runs
// before any signature is verified. One signature is never surplus: an envelope can't be empty.
// That matters for permissions written before FixAuditChangesV3, which may hold a threshold or
// weights of zero or below.
func checkNoSurplusSignatures(permission *state.Permission, signers []envelopeSigner) error {
	if len(signers) < 2 {
		return nil
	}

	var total int64
	lightest := signers[0].key.Weight
	for _, signer := range signers {
		total += signer.key.Weight
		lightest = min(lightest, signer.key.Weight)
	}

	if total-lightest >= permission.Threshold {
		return fmt.Errorf("%w: weight %d without the lightest signer (%d) still reaches the threshold %d",
			ErrSurplusSignatures, total-lightest, lightest, permission.Threshold)
	}

	return nil
}
