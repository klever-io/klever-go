package accounts

import (
	"bytes"
	"errors"
	"fmt"
	"sort"

	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/crypto/signing/pqsig"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/kapps"
)

// Non-ed25519 permission keys (PQSignaturesV1, KLC-2925).
//
// The account leaf keeps each signer as Key{Address = key id, Weight, Algorithm}. The public
// key lives once per account in the account's data trie, under kapps.PermissionKeyPrefix ‖ key id, for as
// long as any permission lists it. An update that adds a key carries its bytes and its proof
// of possession on one of the key's listings; every other listing names the key by its id
// alone. A stored key may be resent the same way: it is checked and not written again.
// A stored key keeps its algorithm for as long as it is stored.

var (
	// ErrSignerAlgorithmNotEnabled signals a signer algorithm that can't be registered at this epoch
	ErrSignerAlgorithmNotEnabled = errors.New("signer algorithm not enabled")
	// ErrSignerAlgorithmMismatch signals one key id listed under two algorithms
	ErrSignerAlgorithmMismatch = errors.New("signer listed under two algorithms")
	// ErrUnexpectedSignerKeyBytes signals a public key or proof on an ed25519 signer, or on a second listing of a key
	ErrUnexpectedSignerKeyBytes = errors.New("unexpected signer public key or proof")
	// ErrInvalidSignerPublicKey signals a new key whose bytes are missing, the wrong size, or not its key id
	ErrInvalidSignerPublicKey = errors.New("invalid signer public key")
	// ErrPermissionKeysTooLarge signals stored permission keys above core.MaxStoredPermissionKeyBytes
	ErrPermissionKeysTooLarge = errors.New("stored permission keys too large")
	// ErrInvalidSignerProof signals carried key bytes whose proof of possession doesn't verify
	ErrInvalidSignerProof = errors.New("invalid signer proof of possession")
	// ErrOwnerPermissionRequired signals an update without an Owner on an account that stores non-ed25519 keys
	ErrOwnerPermissionRequired = errors.New("owner permission required: the account stores post-quantum keys")
)

// checkOwnerListed refuses, from PQSignaturesV1, an update that lists no Owner on an account that
// stores non-ed25519 keys. Such an update would get the default Owner, the account's own ed25519
// key alone, and drop every key it doesn't list: post-quantum protection would end without the
// update ever saying so. To drop the keys, an update lists the Owner it wants.
func (a *accountsKapp) checkOwnerListed(current []*state.Permission, hasOwner bool) error {
	if hasOwner || !a.forkController.PQSignaturesV1() || len(storedPermissionKeys(current)) == 0 {
		return nil
	}
	return ErrOwnerPermissionRequired
}

// signerAlgorithm is a signer's registry id. The wire enum is an int32; a negative value
// becomes an id far outside the registry (never 0, ed25519), so it is refused as unknown.
func signerAlgorithm(signer *transaction.AccKey) keyid.Algorithm {
	return keyid.Algorithm(uint32(signer.GetAlgorithm())) //nolint:gosec // G115: wraps to an unknown id, refused
}

// signerAlgorithmEnabled reports whether a non-ed25519 signer algorithm can be registered now.
// It is exactly the set the signature envelope verifies, so no account can register a signer it
// can't sign with.
func (a *accountsKapp) signerAlgorithmEnabled(alg keyid.Algorithm) bool {
	return a.forkController.PQSignaturesV1() && process.EnvelopeAlgorithmEnabled(alg)
}

// listedKey is a key whose bytes an update carries, with the proof to check once every cheaper
// rule passed. A key the account already stores is checked the same way but not written again.
type listedKey struct {
	keyID     []byte
	algorithm keyid.Algorithm
	publicKey []byte
	proof     []byte
	stored    bool
}

// permissionKeyPlan is the data-trie change an update makes, built before anything is written
type permissionKeyPlan struct {
	stored     map[string]keyid.Algorithm // non-ed25519 keys the account holds today
	listed     map[string]keyid.Algorithm // every signer the update lists, by address
	order      [][]byte                   // non-ed25519 addresses in the order first listed
	withBytes  map[string]bool            // keys whose bytes the update carries
	carried    []listedKey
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
// and returns the data-trie change, without writing anything. The checks run in phases,
// cheapest first: each signer's algorithm, sizes and key id in listing order, then new keys
// without bytes in listing order, then the storage cap, then the proofs. Every node reports
// the same error, since receipts carry its text.
func (a *accountsKapp) planPermissionKeys(current []*state.Permission, update []*transaction.AccPermission) (*permissionKeyPlan, error) {
	plan := &permissionKeyPlan{
		stored:    storedPermissionKeys(current),
		listed:    make(map[string]keyid.Algorithm),
		withBytes: make(map[string]bool),
	}

	for _, p := range update {
		for _, signer := range p.GetSigners() {
			if err := a.planSigner(plan, signer); err != nil {
				return nil, err
			}
		}
	}

	if err := plan.checkNewKeysCarryBytes(); err != nil {
		return nil, err
	}
	plan.removed = droppedPermissionKeys(plan.stored, plan.listed)
	if plan.storedSize > core.MaxStoredPermissionKeyBytes {
		return nil, fmt.Errorf("%w: %d bytes, the limit is %d",
			ErrPermissionKeysTooLarge, plan.storedSize, core.MaxStoredPermissionKeyBytes)
	}

	for _, key := range plan.carried {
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
		return fmt.Errorf("%w: %s", ErrSignerAlgorithmNotEnabled, algorithmText(alg))
	}
	// A stored key keeps its algorithm, so one update can't silently turn it into another kind
	// of signer and orphan its stored bytes. Changing it takes two explicit updates: one that
	// drops the key, then one that lists the id again.
	if storedAlg, stored := plan.stored[address]; stored && storedAlg != alg {
		return fmt.Errorf("%w: stored as %s, listed as %s", ErrSignerAlgorithmMismatch, algorithmText(storedAlg), algorithmText(alg))
	}
	if listedAlg, seen := plan.listed[address]; seen && listedAlg != alg {
		return fmt.Errorf("%w: %s and %s", ErrSignerAlgorithmMismatch, algorithmText(listedAlg), algorithmText(alg))
	}

	if alg == keyid.Ed25519 {
		plan.listed[address] = alg
		if hasBytes {
			return fmt.Errorf("%w: an ed25519 signer is its address", ErrUnexpectedSignerKeyBytes)
		}
		return nil
	}

	if _, seen := plan.listed[address]; !seen {
		plan.listed[address] = alg
		plan.order = append(plan.order, signer.GetAddress())
		size, _ := alg.PublicKeySize() // enabled algorithms have a pinned size
		plan.storedSize += size
	}
	if !hasBytes {
		return nil
	}
	return plan.planKeyBytes(alg, signer)
}

// planKeyBytes checks the bytes an update carries for a key, at most once per update
func (plan *permissionKeyPlan) planKeyBytes(alg keyid.Algorithm, signer *transaction.AccKey) error {
	address := string(signer.GetAddress())
	if plan.withBytes[address] {
		return fmt.Errorf("%w: a key's bytes appear once per update", ErrUnexpectedSignerKeyBytes)
	}
	plan.withBytes[address] = true

	size, _ := alg.PublicKeySize() // enabled algorithms have a pinned size
	if len(signer.GetPublicKey()) != size {
		return fmt.Errorf("%w: %d bytes, want %d", ErrInvalidSignerPublicKey, len(signer.GetPublicKey()), size)
	}
	id, err := keyid.KeyID(alg, signer.GetPublicKey())
	if err != nil {
		return fmt.Errorf("%w: no key id for %s", ErrInvalidSignerPublicKey, algorithmText(alg))
	}
	if !bytes.Equal(id, signer.GetAddress()) {
		return fmt.Errorf("%w: the address is not the key id of the public key", ErrInvalidSignerPublicKey)
	}

	_, stored := plan.stored[address]
	plan.carried = append(plan.carried, listedKey{
		keyID:     id,
		algorithm: alg,
		publicKey: bytes.Clone(signer.GetPublicKey()),
		proof:     signer.GetProof(),
		stored:    stored,
	})
	return nil
}

// checkNewKeysCarryBytes refuses a key the account doesn't store when no listing carries its bytes
func (plan *permissionKeyPlan) checkNewKeysCarryBytes() error {
	for _, address := range plan.order {
		_, stored := plan.stored[string(address)]
		if !stored && !plan.withBytes[string(address)] {
			return fmt.Errorf("%w: new key %x carries no public key", ErrInvalidSignerPublicKey, address)
		}
	}
	return nil
}

// verifyPossession checks a carried key's signature over its possession message
func verifyPossession(key listedKey) error {
	message, err := keyid.PossessionMessage(key.keyID)
	if err != nil {
		return err
	}
	if err = pqsig.VerifyProof(key.algorithm, key.publicKey, message, key.proof); err != nil {
		// fixed text, not the verifier's: receipts carry it and are consensus output
		return fmt.Errorf("%w: it does not verify for %s", ErrInvalidSignerProof, algorithmText(key.algorithm))
	}
	return nil
}

// droppedPermissionKeys returns, in a fixed order, the stored keys the update no longer lists.
// A stored key can only be listed under its own algorithm, so a listed key is still held.
func droppedPermissionKeys(stored, listed map[string]keyid.Algorithm) [][]byte {
	dropped := make([][]byte, 0)
	for id := range stored {
		if _, ok := listed[id]; !ok {
			dropped = append(dropped, []byte(id))
		}
	}
	sort.Slice(dropped, func(i, j int) bool { return bytes.Compare(dropped[i], dropped[j]) < 0 })
	return dropped
}

// apply writes the plan to the account's data trie: new keys first, then removals
func (plan *permissionKeyPlan) apply(acc state.UserAccountHandler) error {
	for _, key := range plan.carried {
		if key.stored {
			continue // resent bytes of a stored key: checked, already there
		}
		if err := acc.SaveKeyValue(kapps.PermissionKeyStorageKey(key.keyID), key.publicKey); err != nil {
			return err
		}
	}
	for _, id := range plan.removed {
		if err := acc.SaveKeyValue(kapps.PermissionKeyStorageKey(id), nil); err != nil {
			return err
		}
	}
	return nil
}

// algorithmText names an algorithm in receipts by its number. Receipts are consensus output, so
// they never carry the keyid package's names, which may change wording between versions.
func algorithmText(alg keyid.Algorithm) string {
	return fmt.Sprintf("algorithm %d", uint32(alg))
}
