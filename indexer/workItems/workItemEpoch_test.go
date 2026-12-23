package workItems_test

import (
	"errors"
	"testing"

	"github.com/klever-io/klever-go/indexer/data"
	"github.com/klever-io/klever-go/indexer/mock"
	"github.com/klever-io/klever-go/indexer/workItems"
	"github.com/stretchr/testify/require"
)

func TestItemEpoch_Save(t *testing.T) {
	t.Parallel()

	epochInfo := &data.EpochInfo{Epoch: 7}
	errSave := errors.New("cannot save")
	for _, expected := range []error{nil, errSave} {
		var saved *data.EpochInfo
		item := workItems.NewItemEpoch(&mock.ElasticProcessorStub{
			SaveEpochInfoCalled: func(info *data.EpochInfo) error {
				saved = info
				return expected
			},
		}, epochInfo)

		require.False(t, item.IsInterfaceNil())
		require.Equal(t, expected, item.Save())
		require.Same(t, epochInfo, saved)
	}
}
