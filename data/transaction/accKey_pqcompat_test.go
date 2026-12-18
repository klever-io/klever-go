package transaction_test

import (
	"encoding/hex"
	"testing"

	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/tools/marshal"
	"github.com/stretchr/testify/require"
)

// pqCompatGoldenPermissionHex was captured from the code before KLC-3128 added
// AccKey.algorithm (3) and AccKey.publicKey (4). The contract's bytes are part of the
// transaction hash, so an UpdateAccountPermission built the way wallets build it today must
// encode to exactly these bytes. A change here changes the hash of existing transactions.
const pqCompatGoldenPermissionHex = "42591a054f776e657220022a02ffff32240a20d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f70751" +
	"1a100132240a203d4017c3e843895a92b70aa74d1b7ebc9c982ccf2ec4968cc0cd55f12af4660c1001"

func pqCompatPermissionContract(t *testing.T) *transaction.UpdateAccountPermissionContract {
	t.Helper()

	owner, err := hex.DecodeString("d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a")
	require.NoError(t, err)
	signer, err := hex.DecodeString("3d4017c3e843895a92b70aa74d1b7ebc9c982ccf2ec4968cc0cd55f12af4660c")
	require.NoError(t, err)

	return &transaction.UpdateAccountPermissionContract{
		Permissions: []*transaction.AccPermission{
			{
				Type:           transaction.AccPermission_Owner,
				PermissionName: "Owner",
				Threshold:      2,
				Operations:     []byte{0xff, 0xff},
				Signers: []*transaction.AccKey{
					{Address: owner, Weight: 1},
					{Address: signer, Weight: 1},
				},
			},
		},
	}
}

func TestAccKey_PQFieldsKeepExistingBytes(t *testing.T) {
	t.Parallel()

	m := &marshal.ProtoMarshalizer{}
	data, err := m.Marshal(pqCompatPermissionContract(t))
	require.NoError(t, err)
	require.Equal(t, pqCompatGoldenPermissionHex, hex.EncodeToString(data))
}
