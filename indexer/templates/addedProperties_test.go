package templates_test

import (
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
	} {
		require.Equal(t, expected, templates.TransactionsAddedProperties[field], field)
	}

	for name, template := range map[string]templates.Object{
		"noKibana":   noKibana.Transactions,
		"withKibana": withKibana.Transactions,
	} {
		properties := template["mappings"].(templates.Object)["properties"].(templates.Object)
		for field, mapping := range templates.TransactionsAddedProperties {
			require.Equal(t, mapping, properties[field],
				"%s transactions template must map %s exactly as the live index gets it", name, field)
		}
	}
}
