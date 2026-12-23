package workItems

import "github.com/klever-io/klever-go/indexer/data"

type itemAccountsRewards struct {
	indexer saveAccountsRewardsIndexer
	read    func() ([]data.AccountRewards, error)
	rewards []data.AccountRewards
}

// NewItemAccountsRewards will create a new instance of itemAccountsRewards. read is called once.
func NewItemAccountsRewards(indexer saveAccountsRewardsIndexer, read func() ([]data.AccountRewards, error)) WorkItemHandler {
	return &itemAccountsRewards{
		indexer: indexer,
		read:    read,
	}
}

// Save will save the accounts rewards in elasticsearch database. Only a failed write is
// returned, to be tried again: a state that cannot be read would stop the indexer for good,
// while the next epoch refreshes what is missing.
func (wi *itemAccountsRewards) Save() error {
	if wi.read != nil {
		rewards, err := wi.read()
		if err != nil {
			log.Error("itemAccountsRewards.Save: cannot read all pending rewards, the missing ones stay as they are until the next epoch",
				"error", err)
		}
		wi.rewards = rewards
		wi.read = nil
	}
	if len(wi.rewards) == 0 {
		return nil
	}

	err := wi.indexer.SaveAccountsRewards(wi.rewards)
	if err != nil {
		log.Warn("itemAccountsRewards.Save", "could not index accounts rewards", err.Error())
		return err
	}

	return nil
}

// IsInterfaceNil returns true if there is no value under the interface
func (wi *itemAccountsRewards) IsInterfaceNil() bool {
	return wi == nil
}
