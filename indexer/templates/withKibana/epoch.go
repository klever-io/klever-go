package withKibana

// Epoch will hold the configuration for the epoch index
var Epoch = Object{
	"index_patterns": Array{
		"epoch", // the index has no alias, so this is the name documents are written to
		"epoch-*",
	},
	"settings": Object{
		"number_of_shards":   3,
		"number_of_replicas": 0,
	},
	// validators choose their name, logo and URIs: one that looks like a date must not set the type
	"mappings": Object{
		"date_detection": false,
	},
}
