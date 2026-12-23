package workItems

import "fmt"

type itemNativeAssets struct {
	indexer saveNativeAssetsIndexer
}

// NewItemNativeAssets creates a work item that saves the current KLV and KFI documents
func NewItemNativeAssets(indexer saveNativeAssetsIndexer) WorkItemHandler {
	return &itemNativeAssets{
		indexer: indexer,
	}
}

// Save saves the KLV and KFI documents in the elasticsearch database
func (wina *itemNativeAssets) Save() error {
	err := wina.indexer.SaveNativeAssets()
	if err != nil {
		return fmt.Errorf("%w when saving the native assets", err)
	}

	return nil
}

// IsInterfaceNil returns true if there is no value under the interface
func (wina *itemNativeAssets) IsInterfaceNil() bool {
	return wina == nil
}
