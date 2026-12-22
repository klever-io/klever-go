package templates_test

import (
	"strings"
	"testing"

	"github.com/klever-io/klever-go/indexer/templates"
	"github.com/klever-io/klever-go/indexer/templates/noKibana"
	"github.com/klever-io/klever-go/indexer/templates/withKibana"
	"github.com/stretchr/testify/require"
)

// TestTransactionsTemplatesCarryTheAddedProperties holds both transactions templates to
// templates.TransactionsAddedProperties, the same definition elasticProcessor puts onto a
// live index at start-up. A new index built from a template that lacks the property, or
// that types it differently, would disagree with every existing index on the field's type,
// and a filter written for one would miss the other.
func TestTransactionsTemplatesCarryTheAddedProperties(t *testing.T) {
	t.Parallel()

	const fieldType, keywordType = "type", "keyword"
	keyword := templates.Object{fieldType: keywordType}
	require.Equal(t, keyword, templates.TransactionsAddedProperties["scAddresses"],
		"scAddresses is filtered with an exact term, which needs the keyword type")

	// KLC-3131: a signer is looked up by its key id, address or algorithm; a signature or public
	// key is thousands of hex characters with no search use, so it is kept but not indexed
	storedOnly := templates.Object{fieldType: keywordType, "index": false, "doc_values": false}
	algorithmID := templates.Object{fieldType: "long"}
	for field, expected := range map[string]templates.Object{
		"signatures.keyId":                                     keyword,
		"signatures.address":                                   keyword,
		"signatures.algorithmName":                             keyword,
		"signatures.algorithm":                                 algorithmID,
		"signatures.signature":                                 storedOnly,
		"signatures.publicKey":                                 storedOnly,
		"contract.parameter.permissions.signers.keyId":         keyword,
		"contract.parameter.permissions.signers.algorithm":     algorithmID,
		"contract.parameter.permissions.signers.algorithmName": keyword,
		"contract.parameter.permissions.signers.publicKey":     storedOnly,
		"receipts.signers.address":                             keyword,
		"receipts.signers.keyId":                               keyword,
		"receipts.signers.algorithm":                           algorithmID,
		"receipts.signers.algorithmName":                       keyword,
	} {
		require.Equal(t, expected, templates.TransactionsAddedProperties[field], field)
	}

	for name, template := range map[string]templates.Object{
		"noKibana":   noKibana.Transactions,
		"withKibana": withKibana.Transactions,
	} {
		properties := template["mappings"].(templates.Object)["properties"].(templates.Object)
		receipts := properties["receipts"].(templates.Object)
		require.Equal(t, "nested", receipts[fieldType], name)
		inReceipts := receipts["properties"].(templates.Object)
		require.Equal(t, templates.Object{fieldType: "long"}, inReceipts["value"], "%s must keep receipts.value", name)

		for field, mapping := range templates.TransactionsAddedProperties {
			got := properties[field]
			if inner, ok := strings.CutPrefix(field, "receipts."); ok {
				require.NotContains(t, properties, field, "Elasticsearch refuses a dotted name under a nested field")
				got = inReceipts[inner]
			}
			require.Equal(t, mapping, got,
				"%s transactions template must map %s exactly as the live index gets it", name, field)
		}
	}
}

// Without a receipts entry the properties are returned as they are: no receipts object appears
func TestPropertiesBody_WithoutReceipts(t *testing.T) {
	t.Parallel()

	properties := templates.Object{"scAddresses": templates.Object{"type": "keyword"}}
	require.Equal(t, properties, templates.PropertiesBody(properties))
}
