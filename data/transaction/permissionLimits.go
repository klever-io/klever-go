package transaction

import (
	"encoding/json"

	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/network/api/models"
	"github.com/klever-io/klever-go/tools/check"
)

// CheckPermissionLimits refuses an API request whose permission updates are over the chain's limits.
// It verifies no proof of possession, so it runs before AddTransaction, which verifies those of one
// update. updates holds every UpdateAccountPermission contract of the request: an account can't store
// more than core.MaxStoredPermissionKeyBytes of keys, and the request as a whole can't carry more.
// That is stricter than the chain on purpose: the chain checks each update on its own.
// Before PQSignaturesV1 no proof is verified and nothing is refused here.
func CheckPermissionLimits(updates []json.RawMessage, forkController core.ForkController) error {
	if check.IfNil(forkController) || !forkController.PQSignaturesV1() {
		return nil
	}

	keyBytes := 0
	for _, update := range updates {
		contractRequest := models.UpdateAccountPermissionTXRequest{}
		if err := json.Unmarshal(update, &contractRequest); err != nil {
			// AddTransaction refuses it, before any of its proofs
			continue
		}
		if len(contractRequest.Permissions) > core.MaxAccountPermission {
			return ErrInvalidPermissionSize
		}
		for _, permission := range contractRequest.Permissions {
			if len(permission.Signers) > core.MaxPermissionSigners {
				return ErrInvalidPermissionSize
			}
			keyBytes += provenKeyBytes(permission.Signers)
		}
	}

	if keyBytes > core.MaxStoredPermissionKeyBytes {
		return ErrTooManySignerProofs
	}

	return nil
}

// provenKeyBytes is the size of the public keys that come with a proof to verify. They are in hex.
func provenKeyBytes(signers []models.SignerTXRequest) int {
	size := 0
	for _, signer := range signers {
		if signer.Proof != "" {
			size += len(signer.PublicKey) / 2
		}
	}

	return size
}
