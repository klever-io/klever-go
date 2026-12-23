package indexer

import (
	"encoding/hex"

	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/process/kda/kdautils"
	dataState "github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/indexer/data"
	"github.com/klever-io/klever-go/kapps"
)

// buildAccountInfo builds the AccountInfo payload shared by the elastic
// indexer and the websocket dispatcher.
func buildAccountInfo(
	addressPubkeyConverter core.PubkeyConverter,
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
		Allowance:       userAccount.GetAllowance(), // without pending rewards, which grow with no transaction to index them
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
