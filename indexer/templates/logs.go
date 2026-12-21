package templates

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
			"contractId": dynamicNumber,
			"status":     dynamicString,
			"resultCode": dynamicString,
			"timestamp":  dynamicNumber,
			"events": Object{
				"type": "object",
				"properties": Object{
					"address":     dynamicString,
					"identifier":  dynamicString,
					"topics":      dynamicString,
					"data":        dynamicString,
					"order":       dynamicNumber,
					"isSystemLog": Object{"type": "boolean"},
				},
			},
		},
	},
}
