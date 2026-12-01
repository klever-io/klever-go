package config

// EpochStartConfig will hold the configuration of EpochStart settings
type EpochStartConfig struct {
	MinNumConnectedPeersToStart       int `yaml:"minNumConnectedPeersToStart"`
	MinNumOfPeersToConsiderBlockValid int `yaml:"minNumOfPeersToConsiderBlockValid"`
}

// EpochStartCheckpoint holds the header hashes of the epoch start block of Epoch and of the one
// before it, taken from trusted nodes. Those two headers carry every trie root the start in epoch
// bootstrap trusts.
type EpochStartCheckpoint struct {
	Epoch    uint32
	Hash     []byte
	PrevHash []byte
}
