package data

// ScDeployInfo is the DTO that holds information about a smart contract deployment
type ScDeployInfo struct {
	TxHash            string     `json:"deployTxHash"`
	Creator           string     `json:"deployer"`
	Timestamp         uint64     `json:"timestamp"`
	Upgrades          []*Upgrade `json:"upgrades"`
	TotalTransactions uint64     `json:"totalTransactions"`
	// LastCountedBlock is the hash of the last block added to TotalTransactions, set only by that update
	LastCountedBlock string `json:"lastCountedBlock,omitempty"`
}

// Upgrade is the DTO that holds information about a smart contract upgrade
type Upgrade struct {
	TxHash    string `json:"upgradeTxHash"`
	Upgrader  string `json:"upgrader"`
	Timestamp uint64 `json:"timestamp"`
}

// PreparedLogsResults is the DTO that holds all the results after processing
type PreparedLogsResults struct {
	// ScDeploys holds the deploy and upgrades of each contract, in execution order
	ScDeploys  map[string][]*ScDeployInfo
	AlteredSCs AlteredSmartContractsHandler
}
