package node_test

import (
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/crypto/signing/mldsa44"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/network/api/models"
	"github.com/klever-io/klever-go/node"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	badProofError    = "signer proof does not verify for its public key"
	notEnabledError  = "signer algorithm not enabled yet"
	storedKeysAtMost = core.MaxStoredPermissionKeyBytes / mldsa44.PublicKeySize
)

// badProofSigners lists ML-DSA-44 signers whose proofs don't verify, each with a key of its own from
// the number first on. If the node verified any proof of a request, its error would be badProofError.
func badProofSigners(t *testing.T, first, count int) []models.SignerTXRequest {
	t.Helper()

	signers := make([]models.SignerTXRequest, count)
	for i := range signers {
		publicKey := make([]byte, mldsa44.PublicKeySize)
		publicKey[0], publicKey[1] = byte(first+i), byte((first+i)>>8)
		id, err := keyid.KeyID(keyid.MLDSA44, publicKey)
		require.NoError(t, err)
		signers[i] = models.SignerTXRequest{
			Weight:    1,
			Algorithm: int32(keyid.MLDSA44),
			KeyID:     hex.EncodeToString(id),
			PublicKey: hex.EncodeToString(publicKey),
			Proof:     hex.EncodeToString(make([]byte, mldsa44.SignatureSize)),
		}
	}

	return signers
}

// permissionUpdate is the request of one permission update, one permission for each list of signers
func permissionUpdate(t *testing.T, permissions ...[]models.SignerTXRequest) json.RawMessage {
	t.Helper()

	update := models.UpdateAccountPermissionTXRequest{}
	for _, signers := range permissions {
		update.Permissions = append(update.Permissions, models.PermissionTXRequest{Threshold: 1, Signers: signers})
	}
	data, err := json.Marshal(update)
	require.NoError(t, err)

	return data
}

// ofType names the type of one contract of a request, as a request with several types does
func ofType(t *testing.T, contract json.RawMessage, contractType transaction.TXContract_ContractType) json.RawMessage {
	t.Helper()

	fields := map[string]any{}
	require.NoError(t, json.Unmarshal(contract, &fields))
	fields["contractType"] = contractType
	data, err := json.Marshal(fields)
	require.NoError(t, err)

	return data
}

func nodeForPermissionUpdates(t *testing.T, pqFork bool) *node.Node {
	t.Helper()

	feeHandler := &mock.FeeHandlerStub{
		ComputeTransactionCostCalled: func(process.TransactionWithFeeHandler) (*transaction.CostResponse, error) {
			return &transaction.CostResponse{}, nil
		},
	}
	accounts := &mock.AccountsStub{GetExistingAccountCalled: func(address []byte) (state.AccountHandler, error) {
		return state.NewUserAccount(address)
	}}
	n, err := createNodeWithFeeHandlerAndAccounts(t, feeHandler, accounts)
	require.NoError(t, err)
	require.NoError(t, n.ApplyOptions(
		node.WithForkController(mock.NewForkControllerStub().SetFork("PQSignaturesV1", pqFork))))

	return n
}

// KLC-3292: a request over the chain's limits is refused before any proof in it is verified
func TestCreateTransaction_LimitsTheProofsOfARequestBeforeVerifyingAny(t *testing.T) {
	t.Parallel()

	const update = transaction.TXContract_UpdateAccountPermissionContractType
	ten := func(first int) []models.SignerTXRequest { return badProofSigners(t, first, core.MaxPermissionSigners) }
	atMost := [][]models.SignerTXRequest{ten(0), ten(10), badProofSigners(t, 20, storedKeysAtMost-20)}
	tooManyPermissions := make([][]models.SignerTXRequest, core.MaxAccountPermission+1)
	tooManyPermissions[0] = badProofSigners(t, 0, 1)
	one := permissionUpdate(t, badProofSigners(t, storedKeysAtMost, 1))
	transfer := json.RawMessage(`{"receiver":"` + createDummyHexAddress(64) + `","amount":1}`)

	cases := map[string]struct {
		txType    transaction.TXContract_ContractType
		contracts []json.RawMessage
		want      string
		before    string // the answer before the fork, when no proof is verified
	}{
		"as many proofs as an account stores keys": {
			update, []json.RawMessage{permissionUpdate(t, atMost...)}, badProofError, notEnabledError,
		},
		"one proof more, in one update": {
			update, []json.RawMessage{permissionUpdate(t, append(atMost, badProofSigners(t, storedKeysAtMost, 1))...)},
			transaction.ErrTooManySignerProofs.Error(), notEnabledError,
		},
		"one proof more, in a second update": {
			update, []json.RawMessage{permissionUpdate(t, atMost...), one},
			transaction.ErrTooManySignerProofs.Error(), notEnabledError,
		},
		"one proof more, in updates that name their own type": {
			transaction.TXContract_TransferContractType,
			[]json.RawMessage{ofType(t, permissionUpdate(t, atMost...), update), transfer, ofType(t, one, update)},
			transaction.ErrTooManySignerProofs.Error(), notEnabledError,
		},
		"as many permissions as an account holds": {
			update, []json.RawMessage{permissionUpdate(t, tooManyPermissions[:core.MaxAccountPermission]...)},
			badProofError, notEnabledError,
		},
		"a permission more than an account holds": {
			update, []json.RawMessage{permissionUpdate(t, tooManyPermissions...)},
			transaction.ErrInvalidPermissionSize.Error(), notEnabledError,
		},
		"a signer more than a permission holds": {
			update, []json.RawMessage{permissionUpdate(t, badProofSigners(t, 0, core.MaxPermissionSigners+1))},
			transaction.ErrInvalidPermissionSize.Error(), notEnabledError,
		},
		"a signer too many in a second update": {
			update, []json.RawMessage{one, permissionUpdate(t, badProofSigners(t, 0, core.MaxPermissionSigners+1))},
			transaction.ErrInvalidPermissionSize.Error(), notEnabledError,
		},
		"a contract of another type isn't an update": {
			update, []json.RawMessage{
				ofType(t, permissionUpdate(t, tooManyPermissions...), transaction.TXContract_WithdrawContractType), one,
			}, badProofError, notEnabledError,
		},
		"an update that doesn't decode is left to the contract's own check": {
			update, []json.RawMessage{one, json.RawMessage(`{"permissions":1}`)}, badProofError, notEnabledError,
		},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			base := &transaction.TXBaseInfo{Sender: createDummyHexAddress(64)}
			_, _, err := nodeForPermissionUpdates(t, true).CreateTransaction(uint32(c.txType), base, c.contracts, false)
			assert.EqualError(t, err, c.want)

			_, _, err = nodeForPermissionUpdates(t, false).CreateTransaction(uint32(c.txType), base, c.contracts, false)
			assert.EqualError(t, err, c.before)
		})
	}
}
