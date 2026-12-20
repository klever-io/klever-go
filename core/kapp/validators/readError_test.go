package validators

import (
	"errors"
	"testing"

	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failingReadKApp is a validators KApp account whose every storage read fails and which fails the
// test on any write: a failed read must never be taken for "absent" and written over.
func failingReadKApp(t *testing.T, readErr error) *mock.KAppAccountHandlerStub {
	return &mock.KAppAccountHandlerStub{
		GetStorageWithErrorCalled: func(_ []byte) ([]byte, error) { return nil, readErr },
		SetStorageCalled: func(key []byte, _ []byte) error {
			t.Errorf("storage written after a failed read, key %q", key)
			return nil
		},
	}
}

func TestValidatorsKApp_AFailedStorageReadIsReturnedAndNothingIsWritten(t *testing.T) {
	t.Parallel()

	readErr := errors.New("trie node missing from the DB")
	address := makeAddress("user1")

	t.Run("getValidator", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		val, err := v.getValidator(failingReadKApp(t, readErr), address)
		require.ErrorIs(t, err, readErr)
		assert.Nil(t, val)
	})

	t.Run("getValidatorBuckets", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		peerData, err := v.getValidatorBuckets(failingReadKApp(t, readErr), address)
		require.ErrorIs(t, err, readErr)
		assert.Nil(t, peerData)
	})

	t.Run("addToPendingRewards", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		err := v.addToPendingRewards(failingReadKApp(t, readErr), address, 100)
		require.ErrorIs(t, err, readErr)
	})

	t.Run("Register", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		addFunctionalCacher(t, v)
		addContext(v)
		v.accountsCacher.(*mock.AccountsCacherStub).LoadKAppCalled = func(_ []byte) (state.KAppAccountHandler, error) {
			return failingReadKApp(t, readErr), nil
		}

		key := newTestBLSKey(t)
		owner := makeAddress("owner")
		tc := &transaction.CreateValidatorContract{
			OwnerAddress: owner,
			Config: &transaction.ValidatorConfig{
				RewardAddress:       makeAddress("reward"),
				Commission:          1000,
				MaxDelegationAmount: 1000000,
				BLSPublicKey:        key.pub,
				BLSSignature:        key.proof(t, owner),
			},
		}

		code, err := v.Register(owner, tc)
		require.ErrorIs(t, err, readErr)
		assert.Equal(t, transaction.Transaction_KAPPError, code)
	})
}
