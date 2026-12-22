package templates

// SCDeploysIndex is the create body of the scdeploys index. Like LogsIndex, it declares what
// dynamic mapping produced on clusters that predate it, which is the shape readers query.
// Dynamic mapping stays on: readers also search a name field that the node does not write.
var SCDeploysIndex = Object{
	"settings": Object{
		"number_of_shards":   3,
		"number_of_replicas": 0,
	},
	"mappings": Object{
		"properties": Object{
			"deployTxHash":      dynamicString,
			"deployer":          dynamicString,
			"timestamp":         dynamicNumber,
			"totalTransactions": dynamicNumber,
			"lastCountedBlock":  dynamicString,
			"upgrades": Object{
				"type": "object",
				"properties": Object{
					"upgradeTxHash": dynamicString,
					"upgrader":      dynamicString,
					"timestamp":     dynamicNumber,
				},
			},
		},
	},
}
