package keyid

import (
	"fmt"

	"golang.org/x/crypto/blake2b"
)

// PossessionDomain separates proof-of-possession messages from key ids and transaction hashes
const PossessionDomain = "KLV-KEYPROOF-v1"

// PossessionMessage returns the 32-byte message a new permission key signs to prove it
// works: BLAKE2b-256(PossessionDomain ‖ keyID). The key signs it the way it signs a
// transaction hash (for ML-DSA, with the transaction context), so the proof exercises the
// same path. It names no account: it shows the key can sign, not that its holder agreed
// to join a given account, so one proof serves every account the key is added to.
func PossessionMessage(keyID []byte) ([]byte, error) {
	if len(keyID) != Size {
		return nil, fmt.Errorf("key id is %d bytes, want %d", len(keyID), Size)
	}

	h, _ := blake2b.New256(nil) // a nil key never errors
	_, _ = h.Write([]byte(PossessionDomain))
	_, _ = h.Write(keyID)
	return h.Sum(nil), nil
}
