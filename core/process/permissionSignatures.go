package process

import (
	"fmt"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/crypto"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/data/state"
)

// The checks below are shared by transaction admission (dataValidators.txValidator) and block
// processing (transaction.baseTxProcessor), so the two can't drift apart (KLR-74). They return
// bare errors; block processing adds its own context on top.

// CheckPermissionOperation returns an error if the permission does not allow the transaction's
// contracts. An owner permission allows every operation.
func CheckPermissionOperation(tx PermissionOperationValidator, permission *state.Permission) error {
	if permission.Type == state.Permission_Owner {
		return nil
	}

	return tx.ValidatePermissionOperation(permission.Operations)
}

// LoadPermissionSignerKeys returns the ed25519 public key of every ed25519 signer of a permission,
// by address. The legacy signature field is ed25519 only, so a signer with another algorithm is
// left out: its address is a key id, and about half of all key ids decode as valid ed25519 points,
// so reading one as an ed25519 key would let an attacker who can solve for that point sign as a
// post-quantum signer (KLC-2928). Before PQSignaturesV1 no signer has another algorithm, so this
// changes nothing for existing state.
func LoadPermissionSignerKeys(keyGen crypto.KeyGenerator, signers []*state.Key) (map[string]crypto.PublicKey, error) {
	signerKeys := make(map[string]crypto.PublicKey, len(signers))
	for _, signer := range signers {
		if keyid.Algorithm(signer.Algorithm) != keyid.Ed25519 {
			continue
		}
		publicKey, err := keyGen.PublicKeyFromByteArray(signer.Address)
		if err != nil {
			return nil, err
		}
		signerKeys[string(signer.Address)] = publicKey
	}

	return signerKeys, nil
}

// VerifyPermissionSignatures matches every signature to a signer of the permission, each signer
// counted once, and returns the signers that signed, each followed by its weight, and their total
// weight. It consumes signerKeys. A signature no remaining signer verifies is
// common.ErrInvalidSignature. The threshold is left to CheckPermissionThreshold.
func VerifyPermissionSignatures(
	singleSigner crypto.SingleSigner,
	permission *state.Permission,
	signerKeys map[string]crypto.PublicKey,
	signatures [][]byte,
	txHash []byte,
) ([][]byte, int64, error) {
	var signedBy [][]byte
	var signWeight int64

	for _, signature := range signatures {
		match := false
		for _, signer := range permission.Signers {
			// signerKeys holds ed25519 keys only, keyed by address: a signer of another
			// algorithm that shared an address would otherwise be credited for them
			if keyid.Algorithm(signer.Algorithm) != keyid.Ed25519 {
				continue
			}
			publicKey, ok := signerKeys[string(signer.Address)]
			if !ok {
				continue
			}
			if singleSigner.Verify(publicKey, txHash, signature) == nil {
				signedBy = append(signedBy, signer.Address)
				signedBy = append(signedBy, []byte(fmt.Sprintf("%d", signer.Weight)))
				signWeight += signer.Weight
				match = true
				// a signer counts once
				delete(signerKeys, string(signer.Address))
				break
			}
		}
		if !match {
			return nil, 0, common.ErrInvalidSignature
		}
	}

	return signedBy, signWeight, nil
}

// CheckPermissionThreshold returns an error if the signed weight is below the permission's threshold
func CheckPermissionThreshold(permission *state.Permission, signWeight int64) error {
	if signWeight < permission.Threshold {
		return fmt.Errorf("%w: (%d/%d)", common.ErrSignatureThreshold, signWeight, permission.Threshold)
	}

	return nil
}
