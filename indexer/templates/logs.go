package templates

// dynamicString is the mapping Elasticsearch guesses for a string: analyzed text plus a
// keyword subfield that skips values over 256 characters. It is not indexed as a bare
// keyword because a value over 32766 bytes would then reject the whole document.
var dynamicString = Object{
	"type": "text",
	"fields": Object{
		"keyword": Object{
			"type":         "keyword",
			"ignore_above": 256,
		},
	},
}

// LogsIndex is the create body of the logs index. Its mapping declares what dynamic
// mapping produced on every cluster that predates it, because readers depend on that shape
// (events.address.keyword, wildcards on events.data, timestamp ranges in plain seconds) and
// must not have to tell the two kinds of cluster apart. events is an object, not nested:
// a nested document is rejected above 10000 events, which one transaction can emit, and
// the dispatcher retries a rejected bulk forever. A field added to data.Logs or data.Event
// must be declared here, since dynamic mapping is off.
var LogsIndex = Object{
	"settings": Object{
		"number_of_shards":   3,
		"number_of_replicas": 0,
	},
	"mappings": Object{
		"dynamic": false,
		"properties": Object{
			"address":    dynamicString,
			"caller":     dynamicString,
			"contractId": Object{"type": "long"},
			"status":     dynamicString,
			"resultCode": dynamicString,
			"timestamp":  Object{"type": "long"},
			"events": Object{
				"type": "object",
				"properties": Object{
					"address":     dynamicString,
					"identifier":  dynamicString,
					"topics":      dynamicString,
					"data":        dynamicString,
					"order":       Object{"type": "long"},
					"isSystemLog": Object{"type": "boolean"},
				},
			},
		},
	},
}
