package workItems_test

import (
	"errors"
	"testing"

	"github.com/klever-io/klever-go/indexer/data"
	"github.com/klever-io/klever-go/indexer/mock"
	"github.com/klever-io/klever-go/indexer/workItems"
	"github.com/stretchr/testify/require"
)

func TestItemAccountsRewards_Save(t *testing.T) {
	t.Parallel()

	errRead := errors.New("read failed")
	errWrite := errors.New("write failed")
	rewards := []data.AccountRewards{{Address: "klv1a", Allowance: 50, PendingRewards: 100}}

	t.Run("a failed write is retried with the rewards already read", func(t *testing.T) {
		reads, writes := 0, 0
		item := workItems.NewItemAccountsRewards(&mock.ElasticProcessorStub{
			SaveAccountsRewardsCalled: func(got []data.AccountRewards) error {
				require.Equal(t, rewards, got)
				writes++
				if writes == 1 {
					return errWrite
				}
				return nil
			},
		}, func() ([]data.AccountRewards, error) {
			reads++
			return rewards, errRead // a partial read is still written
		})
		require.False(t, item.IsInterfaceNil())

		require.ErrorIs(t, item.Save(), errWrite)
		require.NoError(t, item.Save())
		require.Equal(t, 1, reads)
		require.Equal(t, 2, writes)
	})

	t.Run("a failed read is not retried", func(t *testing.T) {
		item := workItems.NewItemAccountsRewards(&mock.ElasticProcessorStub{
			SaveAccountsRewardsCalled: func([]data.AccountRewards) error {
				require.Fail(t, "nothing to write")
				return nil
			},
		}, func() ([]data.AccountRewards, error) { return nil, errRead })

		require.NoError(t, item.Save())
	})
}
