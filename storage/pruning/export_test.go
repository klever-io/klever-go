package pruning

import (
	"github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/block"
)

func (ps *PruningStorer) ChangeEpoch(hdr data.HeaderHandler) error {
	return ps.changeEpoch(hdr)
}

func (ps *PruningStorer) PrepareChangeEpoch(metaBlock *block.Block) error {
	return ps.saveHeaderForEpochStartPrepare(metaBlock)
}

func (ps *PruningStorer) ChangeEpochSimple(epochNum uint32) error {
	return ps.changeEpoch(&block.Block{Header: &block.BlockHeader{Epoch: epochNum}})
}

func (ps *PruningStorer) ChangeEpochWithExisting(epoch uint32) error {
	return ps.changeEpochWithExisting(epoch)
}

func (ps *PruningStorer) GetActivePersistersEpochs() []uint32 {
	ps.lock.RLock()
	defer ps.lock.RUnlock()

	sliceToRet := make([]uint32, 0)
	for _, actP := range ps.activePersisters {
		sliceToRet = append(sliceToRet, actP.epoch)
	}

	return sliceToRet
}

func RemoveDirectoryIfEmpty(path string) {
	removeDirectoryIfEmpty(path)
}

// PutInCache stores the value in the cache only, as a Get that found it in an active epoch does
func (ps *PruningStorer) PutInCache(key []byte, value []byte) {
	ps.cacher.Put(key, value, len(value))
}
