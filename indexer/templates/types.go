package templates

import (
	"bytes"
	"encoding/json"
)

// Array type will rename type []interface{}
type Array []interface{}

// Object data will rename type map[string]interface{}
type Object map[string]interface{}

// ToBuffer will convert an Object to a *bytes.Buffer
func (o *Object) ToBuffer() *bytes.Buffer {
	objectBytes, _ := json.Marshal(o)

	buff := &bytes.Buffer{}
	_, _ = buff.Write(objectBytes)

	return buff
}

// TransactionsAddedProperties are mapping properties added to the transactions index after
// deployments may already carry that index. Both transactions templates include them, so a
// new index gets them at creation; elasticProcessor puts the same properties onto a live
// index at start-up, because a template only applies when an index is created and a field
// first written without a mapping is typed dynamically, as text with a keyword subfield,
// which is not the keyword type a filter on it is written for. One definition, two uses,
// so the template and the live index cannot disagree on the type.
//
// A field inside an object is named by its dotted path, which Elasticsearch expands into the
// object mapping, so each entry stays one field with one type, as the live-index check reads it.
var TransactionsAddedProperties = Object{
	"scAddresses": keyword,

	// the signature envelope (KLC-3131): a signer is looked up by its key id or address, and by
	// algorithm; a signature or public key is kept with the document but never searched, and at
	// thousands of hex characters each, full-text indexing them would only cost space
	"signatures.address":       keyword,
	"signatures.keyId":         keyword,
	"signatures.algorithm":     algorithmID,
	"signatures.algorithmName": keyword,
	"signatures.signature":     storedOnly,
	"signatures.publicKey":     storedOnly,

	// an UpdateAccountPermission's post-quantum signer (KLC-3131): found by its key id and algorithm
	// as an envelope signer is, with the public key it registers kept but not indexed
	"contract.parameter.permissions.signers.keyId":         keyword,
	"contract.parameter.permissions.signers.algorithm":     algorithmID,
	"contract.parameter.permissions.signers.algorithmName": keyword,
	"contract.parameter.permissions.signers.publicKey":     storedOnly,
}

const mappingType = "type"

var (
	keyword = Object{mappingType: "keyword"}
	// an algorithm id is a uint32: a failed transaction can carry any value, beyond an integer's range
	algorithmID = Object{mappingType: "long"}
	// storedOnly keeps a value in its document's source only: it is never searched or aggregated,
	// so it gets no index and no doc values, which also caps nothing on a long signature
	storedOnly = Object{mappingType: "keyword", "index": false, "doc_values": false}
)

// WithTransactionsAddedProperties adds every TransactionsAddedProperties entry to a transactions
// template's properties, so neither template can miss one
func WithTransactionsAddedProperties(properties Object) Object {
	for name, mapping := range TransactionsAddedProperties {
		properties[name] = mapping
	}
	return properties
}
