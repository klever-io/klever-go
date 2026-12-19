package accounts

import (
	"bytes"
	"errors"
	"fmt"
	"sort"

	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/crypto/signing/pqsig"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/kapps"
)

// Non-ed25519 permission keys (PQSignaturesV1, KLC-2925).
//
// The account leaf keeps each signer as Key{Address = key id, Weight, Algorithm}. The public
// key lives once per account in the account's data trie, under pqKeyPrefix ‖ key id, for as
// long as any permission lists it. An update carries a key's bytes and its proof of
// possession only when it adds the key: the first listing of a key the account doesn't
// store carries both, and every other listing names the key by its id alone.

// pqKeyPrefix starts with the protected "KLV" prefix, so no contract can write under it
var pqKeyPrefix = []byte(kapps.ProtectedKLVKeyPrefix + "-PQKEY" + kapps.Sp)

var (
	// ErrSignerAlgorithmNotEnabled signals a signer algorithm that can't be registered at this epoch
	ErrSignerAlgorithmNotEnabled = errors.New("signer algorithm not enabled")
	// ErrSignerAlgorithmMismatch signals one key id listed under two algorithms
	ErrSignerAlgorithmMismatch = errors.New("signer listed under two algorithms")
	// ErrUnexpectedSignerKeyBytes signals a public key or proof where the key must be named by id only
	ErrUnexpectedSignerKeyBytes = errors.New("unexpected signer public key or proof")
	// ErrInvalidSignerPublicKey signals a new key whose bytes are missing, the wrong size, or not its key id
	ErrInvalidSignerPublicKey = errors.New("invalid signer public key")
	// ErrPermissionKeysTooLarge signals stored permission keys above core.MaxStoredPermissionKeyBytes
	ErrPermissionKeysTooLarge = errors.New("stored permission keys too large")
	// ErrInvalidSignerProof signals a new key whose proof of possession doesn't verify
	ErrInvalidSignerProof = errors.New("invalid signer proof of possession")
)

// signerAlgorithm is a signer's registry id. The wire enum is an int32; a negative value
// becomes an id far outside the registry (never 0, ed25519), so it is refused as unknown.
func signerAlgorithm(signer *transaction.AccKey) keyid.Algorithm {
	return keyid.Algorithm(uint32(signer.GetAlgorithm())) //nolint:gosec // G115: wraps to an unknown id, refused
}

// pqKeyStorageKey is the data-trie key a permission key is stored under
func pqKeyStorageKey(keyID []byte) []byte {
	key := make([]byte, 0, len(pqKeyPrefix)+len(keyID))
	key = append(key, pqKeyPrefix...)
	return append(key, keyID...)
}

// signerAlgorithmEnabled reports whether a non-ed25519 signer algorithm can be registered now
func (a *accountsKapp) signerAlgorithmEnabled(alg keyid.Algorithm) bool {
	switch alg {
	case keyid.MLDSA44:
		return a.forkController.PQSignaturesV1() && pqsig.Supported(alg)
	default:
		return false
	}
}

// newPermissionKey is a key an update adds, with the proof to check once every cheaper rule passed
type newPermissionKey struct {
	keyID     []byte
	algorithm keyid.Algorithm
	publicKey []byte
	proof     []byte
}

// permissionKeyPlan is the data-trie change an update makes, built before anything is written
type permissionKeyPlan struct {
	stored     map[string]keyid.Algorithm // non-ed25519 keys the account holds today
	listed     map[string]keyid.Algorithm // every signer the update lists, by address
	added      []newPermissionKey
	removed    [][]byte
	storedSize int // bytes of the non-ed25519 keys held after the update
}

// planUpdatePermissionKeys plans the key storage of an update. Before PQSignaturesV1 there is
// none: the new AccKey fields are ignored, as v1.7 ignores fields it doesn't know.
func (a *accountsKapp) planUpdatePermissionKeys(acc state.UserAccountHandler, tc *transaction.UpdateAccountPermissionContract) (*permissionKeyPlan, error) {
	if !a.forkController.PQSignaturesV1() {
		return &permissionKeyPlan{}, nil
	}
	return a.planPermissionKeys(acc.GetPermissions(), tc.GetPermissions())
}

// storedPermissionKeys returns the non-ed25519 key ids the permissions list, with their algorithm.
// The data trie holds exactly these keys.
func storedPermissionKeys(permissions []*state.Permission) map[string]keyid.Algorithm {
	keys := make(map[string]keyid.Algorithm)
	for _, p := range permissions {
		for _, signer := range p.GetSigners() {
			if alg := keyid.Algorithm(signer.GetAlgorithm()); alg != keyid.Ed25519 {
				keys[string(signer.GetAddress())] = alg
			}
		}
	}
	return keys
}

// planPermissionKeys checks every signer of an update against the keys the account stores
// and returns the data-trie change, without writing anything. The checks run cheapest
// first: algorithm, sizes and key ids, then the storage cap, then the proofs.
func (a *accountsKapp) planPermissionKeys(current []*state.Permission, update []*transaction.AccPermission) (*permissionKeyPlan, error) {
	plan := &permissionKeyPlan{
		stored: storedPermissionKeys(current),
		listed: make(map[string]keyid.Algorithm),
	}

	for _, p := range update {
		for _, signer := range p.GetSigners() {
			if err := a.planSigner(plan, signer); err != nil {
				return nil, err
			}
		}
	}

	plan.removed = droppedPermissionKeys(plan.stored, plan.listed)
	if plan.storedSize > core.MaxStoredPermissionKeyBytes {
		return nil, fmt.Errorf("%w: %d bytes, the limit is %d",
			ErrPermissionKeysTooLarge, plan.storedSize, core.MaxStoredPermissionKeyBytes)
	}

	for _, key := range plan.added {
		if err := verifyPossession(key); err != nil {
			return nil, err
		}
	}

	return plan, nil
}

// planSigner checks one listed signer and records what it needs stored
func (a *accountsKapp) planSigner(plan *permissionKeyPlan, signer *transaction.AccKey) error {
	alg := signerAlgorithm(signer)
	address := string(signer.GetAddress())
	hasBytes := len(signer.GetPublicKey()) > 0 || len(signer.GetProof()) > 0

	if alg != keyid.Ed25519 && !a.signerAlgorithmEnabled(alg) {
		return fmt.Errorf("%w: %s", ErrSignerAlgorithmNotEnabled, alg)
	}

	if listedAlg, seen := plan.listed[address]; seen {
		return checkRelistedSigner(listedAlg, alg, hasBytes)
	}
	plan.listed[address] = alg

	if alg == keyid.Ed25519 {
		if hasBytes {
			return fmt.Errorf("%w: an ed25519 signer is its address", ErrUnexpectedSignerKeyBytes)
		}
		return nil
	}

	size, _ := alg.PublicKeySize() // enabled algorithms have a pinned size
	plan.storedSize += size

	if storedAlg, stored := plan.stored[address]; stored {
		return checkStoredSigner(storedAlg, alg, hasBytes)
	}
	return planNewKey(plan, alg, signer)
}

// checkRelistedSigner checks a signer the update already listed in another permission
func checkRelistedSigner(listedAlg, alg keyid.Algorithm, hasBytes bool) error {
	if listedAlg != alg {
		return fmt.Errorf("%w: %s and %s", ErrSignerAlgorithmMismatch, listedAlg, alg)
	}
	if hasBytes {
		return fmt.Errorf("%w: a key's bytes go with its first listing only", ErrUnexpectedSignerKeyBytes)
	}
	return nil
}

// checkStoredSigner checks a non-ed25519 signer the account already stores
func checkStoredSigner(storedAlg, alg keyid.Algorithm, hasBytes bool) error {
	if storedAlg != alg {
		return fmt.Errorf("%w: stored as %s, listed as %s", ErrSignerAlgorithmMismatch, storedAlg, alg)
	}
	if hasBytes {
		return fmt.Errorf("%w: the account already stores this key, name it by key id", ErrUnexpectedSignerKeyBytes)
	}
	return nil
}

// planNewKey checks the bytes of a key the account doesn't store yet
func planNewKey(plan *permissionKeyPlan, alg keyid.Algorithm, signer *transaction.AccKey) error {
	id, err := keyid.KeyID(alg, signer.GetPublicKey())
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidSignerPublicKey, err)
	}
	if !bytes.Equal(id, signer.GetAddress()) {
		return fmt.Errorf("%w: the address is not the key id of the public key", ErrInvalidSignerPublicKey)
	}

	plan.added = append(plan.added, newPermissionKey{
		keyID:     id,
		algorithm: alg,
		publicKey: bytes.Clone(signer.GetPublicKey()),
		proof:     signer.GetProof(),
	})
	return nil
}

// verifyPossession checks a new key's signature over its possession message
func verifyPossession(key newPermissionKey) error {
	message, err := keyid.PossessionMessage(key.keyID)
	if err != nil {
		return err
	}
	if err = pqsig.Verify(key.algorithm, key.publicKey, message, key.proof); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidSignerProof, err)
	}
	return nil
}

// droppedPermissionKeys returns, in a fixed order, the stored keys the update no longer lists
// as non-ed25519 signers
func droppedPermissionKeys(stored, listed map[string]keyid.Algorithm) [][]byte {
	dropped := make([][]byte, 0)
	for id := range stored {
		if alg, ok := listed[id]; !ok || alg == keyid.Ed25519 {
			dropped = append(dropped, []byte(id))
		}
	}
	sort.Slice(dropped, func(i, j int) bool { return bytes.Compare(dropped[i], dropped[j]) < 0 })
	return dropped
}

// apply writes the plan to the account's data trie: new keys first, then removals
func (plan *permissionKeyPlan) apply(acc state.UserAccountHandler) error {
	for _, key := range plan.added {
		if err := acc.SaveKeyValue(pqKeyStorageKey(key.keyID), key.publicKey); err != nil {
			return err
		}
	}
	for _, id := range plan.removed {
		if err := acc.SaveKeyValue(pqKeyStorageKey(id), nil); err != nil {
			return err
		}
	}
	return nil
}
