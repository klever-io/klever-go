package indexer

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core/process/kda/kdautils"
	nodeData "github.com/klever-io/klever-go/data"
	dataBlock "github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/data/indexer"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/indexer/data"
	imock "github.com/klever-io/klever-go/indexer/mock"
	"github.com/klever-io/klever-go/kapps"
	"github.com/klever-io/klever-go/statusHandler"
	"github.com/stretchr/testify/require"
)

const (
	testKLV   = "KLV"
	testKFI   = "KFI"
	testOther = "TOKEN-1234"
)

func TestElasticProcessor_AssetsToIndex(t *testing.T) {
	t.Parallel()

	all := []string{testKLV, testKFI, testOther}
	tests := map[string]struct {
		importDB bool
		nonce    uint64
		want     []string
	}{
		"live node writes every asset":           {nonce: 101, want: all},
		"import writes only the others":          {importDB: true, nonce: 101, want: []string{testOther}},
		"import writes every asset now and then": {importDB: true, nonce: 200, want: all},
		"import writes every asset at genesis":   {importDB: true, nonce: 0, want: all},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			args := createMockElasticProcessorArgs()
			args.IsInImportDBMode = tt.importDB
			ep := newTestElasticSearchDatabase(&imock.DatabaseWriterStub{}, args)

			assets := map[string][]*data.AlteredAsset{testKLV: {{}}, testKFI: {{}}, testOther: {{IsNew: true}}}
			toIndex := ep.assetsToIndex(tt.nonce, assets)

			got := make([]string, 0, len(toIndex))
			for id, altered := range toIndex {
				require.Equal(t, assets[id], altered)
				got = append(got, id)
			}
			require.ElementsMatch(t, tt.want, got)
			require.Len(t, assets, len(all), "the block's own assets must stay as they are")
		})
	}
}

// newNativeAssetsArgs has KLV and KFI in the state, with the given circulating supply
func newNativeAssetsArgs(t *testing.T, supply int64) ArgElasticProcessor {
	records := make(map[string][]byte)
	for _, id := range []string{testKLV, testKFI} {
		raw, err := (&mock.MarshalizerMock{}).Marshal(&kapps.KDAData{ID: []byte(id), CirculatingSupply: supply})
		require.NoError(t, err)
		records[string(kdautils.ToKDAKey([]byte(id), nil))] = raw
	}

	args := createMockElasticProcessorArgs()
	args.IsInImportDBMode = true
	args.EnabledIndexes = map[string]struct{}{assetsIndex: {}}
	args.KappsDB = &mock.AccountsStub{LoadAccountCalled: func(address []byte) (state.AccountHandler, error) {
		return &mock.KAppAccountHandlerStub{
			DataTrieTrackerCalled: func() state.DataTrieTracker {
				return &mock.DataTrieTrackerStub{RetrieveValueCalled: func(key []byte) ([]byte, error) {
					if !bytes.Equal(address, kapps.KDAKAppAddress) {
						return nil, nil
					}
					return records[string(key)], nil
				}}
			},
		}, nil
	}}

	return args
}

func TestElasticProcessor_SaveNativeAssetsWritesTheCurrentState(t *testing.T) {
	t.Parallel()

	var bulk bytes.Buffer
	ep := newTestElasticSearchDatabase(&imock.DatabaseWriterStub{
		DocExistsCalled: func(string, string) bool { return true },
		DoBulkRequestCalled: func(buff *bytes.Buffer, _ string) error {
			bulk.Write(buff.Bytes())
			return nil
		},
	}, newNativeAssetsArgs(t, 9_000))

	require.NoError(t, ep.SaveNativeAssets())

	body := bulk.String()
	require.Contains(t, body, `"_id" : "`+testKLV+`"`)
	require.Contains(t, body, `"_id" : "`+testKFI+`"`)
	require.Contains(t, body, "9000")
}

// The whole way a block takes: an import must leave KLV and KFI out of the block's own bulk request.
func TestElasticProcessor_SaveTransactionsDefersTheNativeAssetsOfAnImport(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		importDB bool
		nonce    uint64
		written  bool
	}{
		"live node":           {nonce: 101, written: true},
		"import":              {importDB: true, nonce: 101},
		"import, every 100th": {importDB: true, nonce: 200, written: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			args := newNativeAssetsArgs(t, 9_000)
			args.IsInImportDBMode = tt.importDB
			var bulk bytes.Buffer
			ep := newTestElasticSearchDatabase(&imock.DatabaseWriterStub{
				DoBulkRequestCalled: func(buff *bytes.Buffer, _ string) error {
					bulk.Write(buff.Bytes())
					return nil
				},
			}, args)
			require.Equal(t, tt.importDB, ep.DefersNativeAssets())

			altered := data.NewAlteredData()
			altered.Assets.Add(testKLV, &data.AlteredAsset{})
			header := &dataBlock.Block{Header: &dataBlock.BlockHeader{Nonce: tt.nonce}}
			require.NoError(t, ep.SaveTransactions(header, &indexer.Pool{}, &data.PreparedBlockData{Altered: altered}))
			require.Equal(t, tt.written, bytes.Contains(bulk.Bytes(), []byte(`"_id" : "`+testKLV+`"`)))
		})
	}
}

func TestElasticProcessor_SaveNativeAssetsReturnsErrors(t *testing.T) {
	t.Parallel()

	localErr := errors.New("local err")

	t.Run("state cannot be read", func(t *testing.T) {
		t.Parallel()
		args := newNativeAssetsArgs(t, 1)
		args.KappsDB = &mock.AccountsStub{LoadAccountCalled: func([]byte) (state.AccountHandler, error) {
			return nil, localErr
		}}
		ep := newTestElasticSearchDatabase(&imock.DatabaseWriterStub{}, args)
		require.ErrorIs(t, ep.SaveNativeAssets(), localErr)
	})

	t.Run("write is refused", func(t *testing.T) {
		t.Parallel()
		ep := newTestElasticSearchDatabase(&imock.DatabaseWriterStub{
			DoBulkRequestCalled: func(*bytes.Buffer, string) error { return localErr },
		}, newNativeAssetsArgs(t, 1))
		require.ErrorIs(t, ep.SaveNativeAssets(), localErr)
	})
}

// An import skips most writes of KLV and KFI, so a flush must save them after the last block.
func TestDataIndexer_Flush(t *testing.T) {
	t.Parallel()

	const lastNonce = 5
	for name, tt := range map[string]struct {
		defers bool
		want   []string
	}{
		"import":    {defers: true, want: []string{"1", "2", "3", "4", "5", "native assets"}},
		"live node": {want: []string{"1", "2", "3", "4", "5"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var mut sync.Mutex
			saved := make([]string, 0)
			save := func(what string) {
				time.Sleep(5 * time.Millisecond) // the queue is not empty when Flush is called
				mut.Lock()
				defer mut.Unlock()
				saved = append(saved, what)
			}
			// a queue shorter than the blocks, so that Flush also has to wait to be queued
			dispatcher, err := NewDataDispatcher(1, statusHandler.NewNilStatusHandler())
			require.NoError(t, err)
			dispatcher.StartIndexData()

			arguments := NewDataIndexerArguments()
			arguments.DataDispatcher = dispatcher
			arguments.ElasticProcessor = &imock.ElasticProcessorStub{
				DefersNativeAssetsCalled: func() bool { return tt.defers },
				SaveHeaderCalled: func(header nodeData.HeaderHandler, _ []byte, _ int, _ []string) error {
					save(strconv.FormatUint(header.GetNonce(), 10))
					return nil
				},
				SaveNativeAssetsCalled: func() error {
					save("native assets")
					return nil
				},
			}
			di, err := NewDataIndexer(arguments)
			require.NoError(t, err)

			for nonce := uint64(1); nonce <= lastNonce; nonce++ {
				di.SaveBlock(&indexer.ArgsSaveBlockData{
					Header:           &dataBlock.Block{Header: &dataBlock.BlockHeader{Nonce: nonce}},
					TransactionsPool: &indexer.Pool{},
				})
			}

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			require.NoError(t, di.Flush(ctx))

			mut.Lock()
			defer mut.Unlock()
			require.Equal(t, tt.want, saved)
			require.NoError(t, di.Close())
		})
	}
}

func TestDataIndexer_FlushGivesUpWhenItsContextEnds(t *testing.T) {
	t.Parallel()

	// nothing takes items from this queue, as when Elasticsearch does not answer
	dispatcher, err := NewDataDispatcher(0, statusHandler.NewNilStatusHandler())
	require.NoError(t, err)
	arguments := NewDataIndexerArguments()
	arguments.DataDispatcher = dispatcher
	di, err := NewDataIndexer(arguments)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = di.Flush(ctx)
	require.ErrorIs(t, err, ErrNotFlushed)
	require.ErrorIs(t, err, context.Canceled)
}

func TestNilIndexer_FlushHasNothingToWaitFor(t *testing.T) {
	t.Parallel()

	require.NoError(t, NewNilIndexer().Flush(context.Background()))
}
