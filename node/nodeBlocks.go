package node

import (
	"encoding/hex"
	"fmt"

	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/data/api"
	"github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/data/retriever"
	"github.com/klever-io/klever-go/node/blockAPI"
	"github.com/klever-io/klever-go/tools"
)

// GetBlockByHash return the block for a given hash
func (n *Node) GetBlockByHash(hash string, withTxs bool) (*api.Block, error) {
	decodedHash, err := hex.DecodeString(hash)
	if err != nil {
		return nil, err
	}

	apiBlockProcessor := n.createAPIBlockProcessor()
	return apiBlockProcessor.GetBlockByHash(decodedHash, withTxs)
}

// GetBlockByNonce returns the block for a given nonce
func (n *Node) GetBlockByNonce(nonce uint64, withTxs bool) (*api.Block, error) {
	apiBlockProcessor := n.createAPIBlockProcessor()

	return apiBlockProcessor.GetBlockByNonce(nonce, withTxs)
}

// GetEpochStartCheckpoint returns the header hashes of the epoch start block of the given epoch and of
// the one before it, in the form --start-in-epoch-checkpoint takes
func (n *Node) GetEpochStartCheckpoint(epoch uint32) (*api.EpochStartCheckpoint, error) {
	epochStartBlock, hash, err := n.getEpochStartBlock(epoch)
	if err != nil {
		return nil, err
	}

	// epoch 0 has no previous epoch start: the start in epoch bootstrap uses the genesis block for both
	prevHash := hash
	if epoch > 0 {
		_, prevHash, err = n.getEpochStartBlock(epoch - 1)
		if err != nil {
			return nil, err
		}
	}

	return &api.EpochStartCheckpoint{
		Epoch:      epoch,
		Nonce:      epochStartBlock.GetNonce(),
		Hash:       hex.EncodeToString(hash),
		PrevHash:   hex.EncodeToString(prevHash),
		Checkpoint: fmt.Sprintf("%d:%x:%x", epoch, hash, prevHash),
	}, nil
}

// getEpochStartBlock returns the epoch start block of the given epoch and its header hash. The
// block is stored under its epoch start identifier, which every epoch persister is searched for.
func (n *Node) getEpochStartBlock(epoch uint32) (*block.Block, []byte, error) {
	buff, err := n.store.GetStorer(retriever.BlockUnit).SearchFirst([]byte(core.EpochStartIdentifier(epoch)))
	if err != nil {
		return nil, nil, fmt.Errorf("epoch start block of epoch %d: %w", epoch, err)
	}

	epochStartBlock := &block.Block{}
	err = n.internalMarshalizer.Unmarshal(epochStartBlock, buff)
	if err != nil {
		return nil, nil, err
	}

	hash, err := tools.CalculateHash(n.internalMarshalizer, n.hasher, epochStartBlock.Header)
	if err != nil {
		return nil, nil, err
	}

	return epochStartBlock, hash, nil
}

func (n *Node) createAPIBlockProcessor() blockAPI.APIBlockHandler {
	blockAPIArgs := &blockAPI.APIBlockProcessorArg{
		Store:                    n.store,
		Marshalizer:              n.internalMarshalizer,
		Uint64ByteSliceConverter: n.uint64ByteSliceConverter,
		UnmarshalTx:              n.unmarshalTransaction,
	}

	return blockAPI.NewAPIBlockProcessor(blockAPIArgs)
}

func (n *Node) GetForkController() core.ForkController {
	return n.forkController
}
