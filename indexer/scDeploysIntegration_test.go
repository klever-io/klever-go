package indexer

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/elastic/go-elasticsearch/v8"
	"github.com/elastic/go-elasticsearch/v8/esapi"
	"github.com/klever-io/klever-go/core"
	nodeData "github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/indexer"
	"github.com/klever-io/klever-go/indexer/data"
	imock "github.com/klever-io/klever-go/indexer/mock"
	"github.com/klever-io/klever-go/indexer/templates"
	"github.com/stretchr/testify/require"
)

// Run with INDEXER_TEST_ES_URL pointing at a disposable Elasticsearch instance.
// The test creates and deletes its own uniquely named indexes.
func TestSCDeploys_BlockSentAgainIntegration(t *testing.T) {
	endpoint := os.Getenv("INDEXER_TEST_ES_URL")
	if endpoint == "" {
		t.Skip("set INDEXER_TEST_ES_URL to run against Elasticsearch")
	}

	for _, mapping := range []string{"declared", "without lastCountedBlock", "dynamic"} {
		t.Run(mapping, func(t *testing.T) {
			testSCDeploysBlockSentAgain(t, newSCDeploysCluster(t, endpoint, mapping))
		})
	}
}

// scDeploysCluster sends the writes meant for the scdeploys index to an index of its own.
type scDeploysCluster struct {
	t      *testing.T
	client *elasticClient
	index  string
	ep     *elasticProcessor
}

func newSCDeploysCluster(t *testing.T, endpoint, mapping string) *scDeploysCluster {
	client, err := NewElasticClient(elasticsearch.Config{Addresses: []string{endpoint}})
	require.NoError(t, err)

	c := &scDeploysCluster{t: t, client: client, index: fmt.Sprintf("scdeploys-test-%d", time.Now().UnixNano())}

	raw, err := json.Marshal(templates.SCDeploysIndex)
	require.NoError(t, err)
	var body map[string]interface{}
	require.NoError(t, json.Unmarshal(raw, &body))
	switch mapping {
	case "without lastCountedBlock":
		delete(body["mappings"].(map[string]interface{})["properties"].(map[string]interface{}), "lastCountedBlock")
	case "dynamic":
		delete(body, "mappings")
	}
	raw, err = json.Marshal(body)
	require.NoError(t, err)

	res, err := client.es.Indices.Create(c.index, client.es.Indices.Create.WithBody(bytes.NewReader(raw)))
	c.check(res, err)
	t.Cleanup(func() {
		deleted, deleteErr := client.es.Indices.Delete([]string{c.index})
		c.check(deleted, deleteErr)
	})

	args := hexEncodingArgs()
	args.EnabledIndexes = map[string]struct{}{scDeploysIndex: {}}
	c.ep = newTestElasticSearchDatabase(&imock.DatabaseWriterStub{
		DoBulkRequestCalled: func(buff *bytes.Buffer, _ string) error {
			target := []byte(`"_index":"` + scDeploysIndex + `"`)
			require.Contains(t, buff.String(), string(target))
			redirected := bytes.ReplaceAll(buff.Bytes(), target, []byte(`"_index":"`+c.index+`"`))
			return client.DoBulkRequest(t.Context(), bytes.NewBuffer(redirected), c.index)
		},
	}, args)

	return c
}

func (c *scDeploysCluster) check(res *esapi.Response, err error) {
	c.t.Helper()
	require.NoError(c.t, err)
	defer func() { _ = res.Body.Close() }()
	require.False(c.t, res.IsError(), res.String())
}

func (c *scDeploysCluster) put(contract byte, document string) {
	c.t.Helper()
	id := hex.EncodeToString(contractAddressForTest(contract))
	res, err := c.client.es.Index(c.index, strings.NewReader(document), c.client.es.Index.WithDocumentID(id))
	c.check(res, err)
}

func (c *scDeploysCluster) save(nonce uint64, timestamp int64, logs ...*nodeData.LogData) {
	c.t.Helper()
	require.NoError(c.t, c.ep.SaveTransactions(contractBlock(nonce, timestamp), &indexer.Pool{Logs: logs}, nil))
}

// get describes a document as: deploy@time [upgrades@time] count.
func (c *scDeploysCluster) get(contract byte) string {
	c.t.Helper()
	res, err := c.client.es.GetSource(c.index, hex.EncodeToString(contractAddressForTest(contract)))
	require.NoError(c.t, err)
	defer func() { _ = res.Body.Close() }()
	require.False(c.t, res.IsError())

	var document data.ScDeployInfo
	require.NoError(c.t, json.NewDecoder(res.Body).Decode(&document))
	describe := func(txHash string, timestamp uint64) string {
		raw, decodeErr := hex.DecodeString(txHash)
		require.NoError(c.t, decodeErr)
		return fmt.Sprintf("%s@%d", raw, timestamp)
	}
	upgrades := make([]string, 0)
	for _, upgrade := range document.Upgrades {
		upgrades = append(upgrades, describe(upgrade.TxHash, upgrade.Timestamp))
	}

	return fmt.Sprintf("%s %v %d", describe(document.TxHash, document.Timestamp), upgrades, document.TotalTransactions)
}

func testSCDeploysBlockSentAgain(t *testing.T, c *scDeploysCluster) {
	contract := contractAddressForTest
	hash := func(name string) string { return hex.EncodeToString([]byte(name)) }

	// documents written before lastCountedBlock existed
	c.put(3, `{"deployTxHash":"`+hash("old")+`","deployer":"x","timestamp":1,"upgrades":[],"totalTransactions":5}`)
	c.put(4, `{"totalTransactions":8}`)
	c.put(5, `{"deployTxHash":"`+hash("old")+`","deployer":"x","timestamp":1,"upgrades":[{"upgradeTxHash":"`+hash("u0")+`","upgrader":"x","timestamp":2}],"totalTransactions":0}`)

	block := []*nodeData.LogData{
		contractLog("d1", contract(1), core.SCDeployIdentifier),
		contractLog("call", contract(1), ""),
		contractLog("call2", contract(2), ""),
		contractLog("u3", contract(3), core.SCUpgradeIdentifier),
		contractLog("u4", contract(4), core.SCUpgradeIdentifier),
		contractLog("u5", contract(5), core.SCUpgradeIdentifier),
		contractLog("u6", contract(5), core.SCUpgradeIdentifier),
		contractLog("d6", contract(6), core.SCDeployIdentifier),
		contractLog("u7", contract(6), core.SCUpgradeIdentifier),
		contractLog("u8", contract(6), core.SCUpgradeIdentifier),
	}
	requireDocuments := func(step string, want map[byte]string) {
		t.Helper()
		for id, document := range want {
			require.Equal(t, document, c.get(id), "%s, contract %d", step, id)
		}
	}

	for i := range 3 {
		c.save(10, 100, block...)
		requireDocuments(fmt.Sprintf("write %d", i+1), map[byte]string{
			1: "d1@100 [] 2",
			2: "@0 [] 1",
			3: "old@1 [u3@100] 6",
			4: "@0 [u4@100] 9",
			5: "old@1 [u0@2 u5@100 u6@100] 2",
			6: "d6@100 [u7@100 u8@100] 3",
		})
	}

	// a block that replaces it at the same height, with an earlier timestamp
	for range 2 {
		c.save(10, 96, block...)
		requireDocuments("replacement", map[byte]string{
			1: "d1@96 [] 4",
			5: "old@1 [u0@2 u5@96 u6@96] 4",
			6: "d6@96 [u7@96 u8@96] 6",
		})
	}

	for range 2 {
		c.save(11, 104, contractLog("u1", contract(1), core.SCUpgradeIdentifier), contractLog("k", contract(2), ""))
		requireDocuments("next block", map[byte]string{1: "d1@96 [u1@104] 5", 2: "@0 [] 3"})
	}
}
