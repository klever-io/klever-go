package transaction_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/crypto/signing/mldsa44"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/network/api/models"
	"github.com/stretchr/testify/require"
)

// KLC-3292: the limits of permission updates count over the whole request, from the fork on
func TestCheckPermissionLimits(t *testing.T) {
	t.Parallel()

	const storedKeysAtMost = core.MaxStoredPermissionKeyBytes / mldsa44.PublicKeySize
	publicKey := strings.Repeat("ab", mldsa44.PublicKeySize)
	signers := func(count int, proof string) models.PermissionTXRequest {
		p := models.PermissionTXRequest{}
		for range count {
			p.Signers = append(p.Signers, models.SignerTXRequest{PublicKey: publicKey, Proof: proof})
		}
		return p
	}
	proven := func(count int) models.PermissionTXRequest { return signers(count, "ab") }
	update := func(permissions ...models.PermissionTXRequest) json.RawMessage {
		data, err := json.Marshal(models.UpdateAccountPermissionTXRequest{Permissions: permissions})
		require.NoError(t, err)
		return data
	}
	atMost := update(proven(10), proven(10), proven(storedKeysAtMost-20))
	broken := json.RawMessage(`{"permissions":1}`)
	keyOf := func(size int) json.RawMessage {
		return update(models.PermissionTXRequest{Signers: []models.SignerTXRequest{{PublicKey: strings.Repeat("ab", size), Proof: "ab"}}})
	}

	cases := map[string]struct {
		updates []json.RawMessage
		want    error
	}{
		"no update":                          {nil, nil},
		"as many proofs as stored keys":      {[]json.RawMessage{atMost}, nil},
		"one proof more in the same update":  {[]json.RawMessage{update(proven(10), proven(10), proven(storedKeysAtMost-19))}, transaction.ErrTooManySignerProofs},
		"one proof more in another update":   {[]json.RawMessage{atMost, broken, update(proven(1))}, transaction.ErrTooManySignerProofs},
		"exactly an account's key bytes":     {[]json.RawMessage{keyOf(core.MaxStoredPermissionKeyBytes)}, nil},
		"one key byte more":                  {[]json.RawMessage{keyOf(core.MaxStoredPermissionKeyBytes + 1)}, transaction.ErrTooManySignerProofs},
		"keys with no proof to verify":       {[]json.RawMessage{atMost, update(signers(10, ""))}, nil},
		"an update that doesn't decode":      {[]json.RawMessage{broken}, nil},
		"as many permissions as an account":  {[]json.RawMessage{update(make([]models.PermissionTXRequest, core.MaxAccountPermission)...)}, nil},
		"one permission more":                {[]json.RawMessage{update(make([]models.PermissionTXRequest, core.MaxAccountPermission+1)...)}, transaction.ErrInvalidPermissionSize},
		"as many signers as a permission":    {[]json.RawMessage{update(signers(core.MaxPermissionSigners, ""))}, nil},
		"one signer more":                    {[]json.RawMessage{update(signers(core.MaxPermissionSigners+1, ""))}, transaction.ErrInvalidPermissionSize},
		"one signer more in a second update": {[]json.RawMessage{atMost, update(signers(core.MaxPermissionSigners+1, ""))}, transaction.ErrInvalidPermissionSize},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			forks := func(active bool) core.ForkController {
				return mock.NewForkControllerStub().SetFork("PQSignaturesV1", active)
			}
			require.ErrorIs(t, transaction.CheckPermissionLimits(c.updates, forks(true)), c.want)
			require.NoError(t, transaction.CheckPermissionLimits(c.updates, forks(false)), "before the fork")
			require.NoError(t, transaction.CheckPermissionLimits(c.updates, nil), "no fork controller")
		})
	}
}
