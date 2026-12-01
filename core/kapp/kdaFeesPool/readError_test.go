package kdafeespool_test

import (
	"errors"
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	kdafeespool "github.com/klever-io/klever-go/core/kapp/kdaFeesPool"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/kapps"
	"github.com/stretchr/testify/require"
)

func TestValidate_AFailedPoolReadIsNotReportedAsPoolNotFound(t *testing.T) {
	t.Parallel()

	readErr := errors.New("trie node missing from the DB")
	kapp, err := kdafeespool.NewKDAFeesPoolKApp(createMockArgsKDAFeesPool())
	require.NoError(t, err)
	require.NoError(t, kapp.SetAccountsCacher(&mock.AccountsCacherStub{
		LoadKAppUncachedCalled: func(address []byte) (state.KAppAccountHandler, error) {
			require.Equal(t, kapps.KDAFeesPoolKAppAddress, address)
			acc, errNew := state.NewKAppAccount(address)
			require.NoError(t, errNew)
			acc.SetDataTrie(&mock.TrieStub{
				GetCalled: func(_ []byte) ([]byte, error) { return nil, readErr },
			})
			return acc, nil
		},
	}))

	err = kapp.Validate([]byte("sender"), 10, &KDAFeeHandlerStub{kda: []byte("asset-id"), amount: 100})
	require.ErrorIs(t, err, readErr)
	require.NotErrorIs(t, err, common.ErrAssetPoolNotFound)
}

func TestValidate_APoolNeverWrittenIsStillPoolNotFound(t *testing.T) {
	t.Parallel()

	kapp, err := kdafeespool.NewKDAFeesPoolKApp(createMockArgsKDAFeesPool())
	require.NoError(t, err)
	require.NoError(t, kapp.SetAccountsCacher(&mock.AccountsCacherStub{
		LoadKAppUncachedCalled: func(address []byte) (state.KAppAccountHandler, error) {
			// No data trie: the KApp account never wrote storage.
			return state.NewKAppAccount(address)
		},
	}))

	err = kapp.Validate([]byte("sender"), 10, &KDAFeeHandlerStub{kda: []byte("asset-id"), amount: 100})
	require.ErrorIs(t, err, common.ErrAssetPoolNotFound)
}

func TestUpdatePool_AFailedPoolReadDoesNotCreateANewPool(t *testing.T) {
	t.Parallel()

	readErr := errors.New("trie node missing from the DB")
	kapp, err := kdafeespool.NewKDAFeesPoolKApp(createMockArgsKDAFeesPool())
	require.NoError(t, err)

	kappAcc := &mock.KAppAccountHandlerStub{
		GetStorageWithErrorCalled: func(_ []byte) ([]byte, error) { return nil, readErr },
		SetStorageCalled: func(key []byte, _ []byte) error {
			t.Errorf("pool written after a failed read, key %q", key)
			return nil
		},
	}
	require.NoError(t, kapp.SetAccountsCacher(&mock.AccountsCacherStub{
		LoadKAppCalled: func(_ []byte) (state.KAppAccountHandler, error) { return kappAcc, nil },
	}))
	controller := &mock.KappsControllerMock{}
	controller.SetCurrentKAppContext(&mock.KAppContextStub{ReceiptsValue: &mock.ReceiptsContextStub{}})
	require.NoError(t, kapp.SetKAppController(controller))

	owner := []byte("owner-address")
	info := &transaction.KDAPoolInfo{Active: true, FRatioKLV: 1000, FRatioKDA: 100}
	code, err := kapp.UpdatePool([]byte("pool-id"), owner, owner, info)
	require.ErrorIs(t, err, readErr)
	require.Equal(t, transaction.Transaction_KAPPError, code)
}

func TestChangePoolOwner_AFailedPoolReadIsNotTakenForNoPool(t *testing.T) {
	t.Parallel()

	readErr := errors.New("trie node missing from the DB")
	kapp, err := kdafeespool.NewKDAFeesPoolKApp(createMockArgsKDAFeesPool())
	require.NoError(t, err)

	kappAcc := &mock.KAppAccountHandlerStub{
		GetStorageWithErrorCalled: func(_ []byte) ([]byte, error) { return nil, readErr },
		SetStorageCalled: func(key []byte, _ []byte) error {
			t.Errorf("pool written after a failed read, key %q", key)
			return nil
		},
	}
	require.NoError(t, kapp.SetAccountsCacher(&mock.AccountsCacherStub{
		LoadKAppCalled: func(_ []byte) (state.KAppAccountHandler, error) { return kappAcc, nil },
	}))
	controller := &mock.KappsControllerMock{}
	controller.SetCurrentKAppContext(&mock.KAppContextStub{ReceiptsValue: &mock.ReceiptsContextStub{}})
	require.NoError(t, kapp.SetKAppController(controller))

	code, err := kapp.ChangePoolOwner([]byte("asset-id"), []byte("sender"), []byte("new-owner"))
	require.ErrorIs(t, err, readErr)
	require.Equal(t, transaction.Transaction_KAPPError, code)
}
