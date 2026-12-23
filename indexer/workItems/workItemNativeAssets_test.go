package workItems_test

import (
	"errors"
	"testing"

	imock "github.com/klever-io/klever-go/indexer/mock"
	"github.com/klever-io/klever-go/indexer/workItems"
	"github.com/stretchr/testify/require"
)

func TestItemNativeAssets_Save(t *testing.T) {
	calls := 0
	item := workItems.NewItemNativeAssets(&imock.ElasticProcessorStub{
		SaveNativeAssetsCalled: func() error {
			calls++
			return nil
		},
	})

	require.False(t, item.IsInterfaceNil())
	require.NoError(t, item.Save())
	require.Equal(t, 1, calls)
}

func TestItemNativeAssets_SaveReturnsTheError(t *testing.T) {
	localErr := errors.New("local err")
	item := workItems.NewItemNativeAssets(&imock.ElasticProcessorStub{
		SaveNativeAssetsCalled: func() error { return localErr },
	})

	require.ErrorIs(t, item.Save(), localErr)
}
