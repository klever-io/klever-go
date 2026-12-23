package mock

import (
	"github.com/klever-io/klever-go/core/kapp"
	"github.com/klever-io/klever-go/core/statistics"
	nodeData "github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/indexer"
	"github.com/klever-io/klever-go/indexer/data"
)

// ElasticProcessorStub -
type ElasticProcessorStub struct {
	SaveNodeStatisticsCalled           func(tpsBenchmark statistics.TPSBenchmark) error
	SaveHeaderCalled                   func(header nodeData.HeaderHandler, signer []byte, txsSize int, validators []string) error
	SaveAssetsCalled                   func(assetsSlice []*data.Asset) error
	SaveNativeAssetsCalled             func() error
	DefersNativeAssetsCalled           func() bool
	PrepareEpochInfoCalled             func(epoch uint32, validators []kapp.ValidatorAccountInfoHandler) (*data.EpochInfo, error)
	SaveEpochInfoCalled                func(epochInfo *data.EpochInfo) error
	RemoveHeaderCalled                 func(header nodeData.HeaderHandler) error
	RemoveTransactionsCalled           func(header nodeData.HeaderHandler) error
	RemoveAccountsHistoryCalled        func(blockTimestamp int64) error
	RevertAccountBalancesCalled        func(blockTimestamp int64) error
	SaveTransactionsCalled             func(header nodeData.HeaderHandler, pool *indexer.Pool, prepared any) error
	PrepareBlockDataCalled             func(header nodeData.HeaderHandler, pool *indexer.Pool, prepared any) (*data.PreparedBlockData, error)
	SaveAccountsCalled                 func(timestamp int64, acc []*data.Account) error
	SavePeerAccountCalled              func(account *data.ValidatorAccountInfo) error
	UpdateProposalsAndParametersCalled func([]string) error
}

// PrepareBlockData -
func (eim *ElasticProcessorStub) PrepareBlockData(header nodeData.HeaderHandler, pool *indexer.Pool, prepared any) (*data.PreparedBlockData, error) {
	if eim.PrepareBlockDataCalled != nil {
		return eim.PrepareBlockDataCalled(header, pool, prepared)
	}
	return nil, nil
}

// SaveHeader -
func (eim *ElasticProcessorStub) SaveHeader(header nodeData.HeaderHandler, signer []byte, txsSize int, validators []string) error {
	if eim.SaveHeaderCalled != nil {
		return eim.SaveHeaderCalled(header, signer, txsSize, validators)
	}
	return nil
}

func (eim *ElasticProcessorStub) SavePeersAccounts(pubkeys []kapp.ValidatorAccountInfoHandler) error {
	return nil
}

// SaveAssets -
func (eim *ElasticProcessorStub) SaveAssets(assetsSlice []*data.Asset) error {
	if eim.SaveAssetsCalled != nil {
		return eim.SaveAssetsCalled(assetsSlice)
	}
	return nil
}

// SaveNativeAssets -
func (eim *ElasticProcessorStub) SaveNativeAssets() error {
	if eim.SaveNativeAssetsCalled != nil {
		return eim.SaveNativeAssetsCalled()
	}
	return nil
}

// DefersNativeAssets -
func (eim *ElasticProcessorStub) DefersNativeAssets() bool {
	if eim.DefersNativeAssetsCalled != nil {
		return eim.DefersNativeAssetsCalled()
	}
	return false
}

// PrepareEpochInfo -
func (eim *ElasticProcessorStub) PrepareEpochInfo(epoch uint32, validators []kapp.ValidatorAccountInfoHandler) (*data.EpochInfo, error) {
	if eim.PrepareEpochInfoCalled != nil {
		return eim.PrepareEpochInfoCalled(epoch, validators)
	}
	return &data.EpochInfo{Epoch: epoch}, nil
}

// SaveEpochInfo -
func (eim *ElasticProcessorStub) SaveEpochInfo(epochInfo *data.EpochInfo) error {
	if eim.SaveEpochInfoCalled != nil {
		return eim.SaveEpochInfoCalled(epochInfo)
	}
	return nil
}

// RemoveHeader -
func (eim *ElasticProcessorStub) RemoveHeader(header nodeData.HeaderHandler) error {
	if eim.RemoveHeaderCalled != nil {
		return eim.RemoveHeaderCalled(header)
	}
	return nil
}

// // RemoveTransactions -
func (eim *ElasticProcessorStub) RemoveTransactions(header nodeData.HeaderHandler) error {
	if eim.RemoveTransactionsCalled != nil {
		return eim.RemoveTransactionsCalled(header)
	}
	return nil
}

// RemoveAccountsHistory -
func (eim *ElasticProcessorStub) RemoveAccountsHistory(blockTimestamp int64) error {
	if eim.RemoveAccountsHistoryCalled != nil {
		return eim.RemoveAccountsHistoryCalled(blockTimestamp)
	}
	return nil
}

// RevertAccountBalances -
func (eim *ElasticProcessorStub) RevertAccountBalances(blockTimestamp int64) error {
	if eim.RevertAccountBalancesCalled != nil {
		return eim.RevertAccountBalancesCalled(blockTimestamp)
	}
	return nil
}

// SaveTransactions -
func (eim *ElasticProcessorStub) SaveTransactions(header nodeData.HeaderHandler, pool *indexer.Pool, prepared any) error {
	if eim.SaveTransactionsCalled != nil {
		return eim.SaveTransactionsCalled(header, pool, prepared)
	}
	return nil
}

// SaveNodeStatistics -
func (eim *ElasticProcessorStub) SaveNodeStatistics(tpsBenchmark statistics.TPSBenchmark) error {
	if eim.SaveNodeStatisticsCalled != nil {
		return eim.SaveNodeStatisticsCalled(tpsBenchmark)
	}
	return nil
}

// SaveAccounts -
func (eim *ElasticProcessorStub) SaveAccounts(timestamp int64, acc []*data.Account) error {
	if eim.SaveAccountsCalled != nil {
		return eim.SaveAccountsCalled(timestamp, acc)
	}

	return nil
}

// SavePeerAccount -
func (eim *ElasticProcessorStub) SavePeerAccount(acc *data.ValidatorAccountInfo) error {
	if eim.SavePeerAccountCalled != nil {
		return eim.SavePeerAccountCalled(acc)
	}

	return nil
}

func (eim *ElasticProcessorStub) UpdateProposalsAndParameters(proposalsIDs []string) error {
	if eim.UpdateProposalsAndParametersCalled != nil {
		return eim.UpdateProposalsAndParametersCalled(proposalsIDs)
	}

	return nil
}

// IsInterfaceNil returns true if there is no value under the interface
func (eim *ElasticProcessorStub) IsInterfaceNil() bool {
	return eim == nil
}
