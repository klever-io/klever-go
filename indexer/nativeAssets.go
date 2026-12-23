package indexer

import (
	"github.com/klever-io/klever-go/core/process/kda/kdautils"
	"github.com/klever-io/klever-go/indexer/data"
)

// importNativeAssetsInterval is how often, in blocks, an import writes the KLV and KFI documents
const importNativeAssetsInterval = 100

// DefersNativeAssets returns true when most blocks do not write the KLV and KFI documents, so that
// SaveNativeAssets must be called after the last one
func (ei *elasticProcessor) DefersNativeAssets() bool {
	return ei.isInImportMode
}

// assetsToIndex returns the altered assets of a block that have to be written. Every block alters KLV
// and KFI, but their documents only hold the current state, so an import writes them every
// importNativeAssetsInterval blocks and lets SaveNativeAssets write the last state.
func (ei *elasticProcessor) assetsToIndex(
	nonce uint64,
	assets map[string][]*data.AlteredAsset,
) map[string][]*data.AlteredAsset {
	if !ei.DefersNativeAssets() || nonce%importNativeAssetsInterval == 0 {
		return assets
	}

	toIndex := make(map[string][]*data.AlteredAsset, len(assets))
	for assetID, altered := range assets {
		if assetID != string(kdautils.KLVIdentifier) && assetID != string(kdautils.KFIIdentifier) {
			toIndex[assetID] = altered
		}
	}

	return toIndex
}

// SaveNativeAssets writes the KLV and KFI documents with their current state
func (ei *elasticProcessor) SaveNativeAssets() error {
	nativeAssets := map[string][]*data.AlteredAsset{
		string(kdautils.KLVIdentifier): {{IsNew: false}},
		string(kdautils.KFIIdentifier): {{IsNew: false}},
	}

	buffers := data.NewBufferSlice(data.DefaultMaxBulkSize)
	err := ei.indexAssets(nativeAssets, buffers)
	if err != nil {
		return err
	}

	return ei.doBulkRequests("", buffers.Buffers())
}
