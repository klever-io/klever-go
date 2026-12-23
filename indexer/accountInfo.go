package indexer

import (
	"encoding/hex"

	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/kapp"
	"github.com/klever-io/klever-go/core/process/kda/kdautils"
	dataState "github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/indexer/data"
	"github.com/klever-io/klever-go/kapps"
	"github.com/klever-io/klever-go/tools/check"
)

// buildAccountInfo builds the AccountInfo payload shared by the elastic
// indexer and the websocket dispatcher.
func buildAccountInfo(
	addressPubkeyConverter core.PubkeyConverter,
	kappsController kapp.KAppController,
	userAccount dataState.UserAccountHandler,
	blockTimestamp int64,
) (*data.AccountInfo, error) {
	userKDA, err := userAccount.GetUserKDA(kdautils.KLVIdentifier, nil, true)
	if err != nil {
		return nil, err
	}

	return &data.AccountInfo{
		Address:         addressPubkeyConverter.Encode(userAccount.AddressBytes()),
		Nonce:           userAccount.GetNonce(),
		Name:            string(userAccount.GetName()),
		RootHash:        hex.EncodeToString(userAccount.GetRootHash()),
		Balance:         userAccount.GetBalance(kdautils.KLVIdentifier, true),
		FrozenBalance:   userKDA.FrozenBalance,
		UnfrozenBalance: calculateUnfrozenBalance(userKDA.Buckets),
		Allowance:       userAccount.GetAllowance(),
		PendingRewards:  getPendingRewards(kappsController, userAccount.AddressBytes()),
		Permissions:     convertPermissions(addressPubkeyConverter, userAccount.GetPermissions()),
		Timestamp:       toMilliseconds(blockTimestamp),
		UpdatedAt:       toMilliseconds(blockTimestamp),
		CodeHash:        hex.EncodeToString(userAccount.GetCodeHash()),
		CodeMetadata:    hex.EncodeToString(userAccount.GetCodeMetadata()),
		Foundation:      false,
	}, nil
}

func convertPermissions(
	addressPubkeyConverter core.PubkeyConverter,
	perms []*dataState.Permission,
) []data.Permissions {
	permissions := make([]data.Permissions, 0, len(perms))
	for _, p := range perms {
		keys := make([]data.PermissionKey, 0, len(p.Signers))
		for _, k := range p.Signers {
			keys = append(keys, data.PermissionKey{
				Address: addressPubkeyConverter.Encode(k.Address),
				Weight:  k.Weight,
			})
		}
		permissions = append(permissions, data.Permissions{
			ID:             p.ID,
			Type:           int32(p.Type),
			PermissionName: p.PermissionName,
			Threshold:      p.Threshold,
			Operations:     hex.EncodeToString(p.Operations),
			Signers:        keys,
		})
	}
	return permissions
}

func calculateUnfrozenBalance(buckets map[string]*kapps.UserBucket) int64 {
	unfrozenBalance := int64(0)
	for _, bucket := range buckets {
		if bucket.UnstakedEpoch != core.DefaultUnstakedEpoch {
			unfrozenBalance += bucket.Value
		}
	}
	return unfrozenBalance
}

// getPendingRewards returns the V2 validator rewards that address has not claimed, which are
// not part of its allowance. It returns 0 without a validators kapp or when the read fails.
func getPendingRewards(kappsController kapp.KAppController, address []byte) int64 {
	if check.IfNil(kappsController) {
		return 0
	}

	validatorsKApp := kappsController.GetValidatorsKApp()
	if check.IfNil(validatorsKApp) {
		return 0
	}

	pendingRewards, err := validatorsKApp.GetPendingRewards(address)
	if err != nil || pendingRewards < 0 {
		return 0
	}

	return pendingRewards
}
