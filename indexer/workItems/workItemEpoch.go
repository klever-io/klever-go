package workItems

import "github.com/klever-io/klever-go/indexer/data"

type itemEpoch struct {
	indexer   saveEpochInfo
	epochInfo *data.EpochInfo
}

// NewItemEpoch will create a new instance of itemEpoch
func NewItemEpoch(indexer saveEpochInfo, epochInfo *data.EpochInfo) WorkItemHandler {
	return &itemEpoch{
		indexer:   indexer,
		epochInfo: epochInfo,
	}
}

// IsInterfaceNil returns true if there is no value under the interface
func (wie *itemEpoch) IsInterfaceNil() bool {
	return wie == nil
}

// Save will save epoch info in elasticsearch database
func (wie *itemEpoch) Save() error {
	err := wie.indexer.SaveEpochInfo(wie.epochInfo)
	if err != nil {
		log.Warn("itemEpoch.Save", "could not index epoch info", err.Error())
		return err
	}

	return nil
}
