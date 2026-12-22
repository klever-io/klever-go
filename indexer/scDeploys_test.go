package indexer

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/klever-io/klever-go/core"
	nodeData "github.com/klever-io/klever-go/data"
	dataBlock "github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/data/indexer"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/indexer/data"
	imock "github.com/klever-io/klever-go/indexer/mock"
	"github.com/klever-io/klever-go/tools"
	"github.com/stretchr/testify/require"
)

// contractLog is what the node logs for a call of the contract, plus the deploy or upgrade
// event when identifier is set.
func contractLog(txHash string, contract []byte, identifier string) *nodeData.LogData {
	events := []*transaction.Event{{Address: contract, Identifier: []byte(core.CompletedTxEventIdentifier)}}
	if identifier != "" {
		events = append(events, &transaction.Event{
			Address:     contract,
			Identifier:  []byte(identifier),
			Topics:      [][]byte{contract, bytes.Repeat([]byte{9}, 32)},
			IsSystemLog: true,
		})
	}

	return &nodeData.LogData{TxHash: txHash, LogHandler: &transaction.Log{Address: contract, Events: events}}
}

func contractBlock(nonce uint64, timestamp int64) *dataBlock.Block {
	return &dataBlock.Block{Header: &dataBlock.BlockHeader{Nonce: nonce, Timestamp: timestamp}}
}

func TestSaveTransactions_ContractCountCarriesTheBlock(t *testing.T) {
	t.Parallel()

	args := hexEncodingArgs()
	args.EnabledIndexes = map[string]struct{}{scDeploysIndex: {}}

	var sent bytes.Buffer
	ep := newTestElasticSearchDatabase(&imock.DatabaseWriterStub{
		DoBulkRequestCalled: func(buff *bytes.Buffer, _ string) error {
			_, err := sent.Write(buff.Bytes())
			return err
		},
	}, args)

	contract := contractAddressForTest(1)
	pool := &indexer.Pool{Logs: []*nodeData.LogData{contractLog("deploy", contract, core.SCDeployIdentifier)}}
	send := func(blk *dataBlock.Block) (deploy, count map[string]interface{}) {
		sent.Reset()
		require.NoError(t, ep.SaveTransactions(blk, pool, nil))

		lines := bytes.Split(bytes.TrimSpace(sent.Bytes()), []byte("\n"))
		require.Len(t, lines, 4, "the deploy, then the count")
		require.NoError(t, json.Unmarshal(lines[1], &deploy))
		require.NoError(t, json.Unmarshal(lines[3], &count))
		return deploy, count
	}
	marker := func(count map[string]interface{}) interface{} {
		block := count["script"].(map[string]interface{})["params"].(map[string]interface{})["block"]
		require.Equal(t, block, count["upsert"].(map[string]interface{})["lastCountedBlock"])
		return block
	}

	blk := contractBlock(7, 100)
	hash, err := tools.CalculateHash(args.Marshalizer, args.Hasher, blk.GetBlockHeader())
	require.NoError(t, err)

	deploy, count := send(blk)
	require.Equal(t, hex.EncodeToString(hash), marker(count))
	require.NotContains(t, deploy["upsert"], "lastCountedBlock", "the count of the same block would be skipped")

	_, resent := send(blk)
	require.Equal(t, marker(count), marker(resent))

	_, replacement := send(contractBlock(7, 96))
	require.NotEqual(t, marker(count), marker(replacement), "another block at the same height is counted")
}

// The rules that skip a repeat run inside Elasticsearch, so this only checks that they are sent.
func TestSCDeploysScripts_SkipWhatIsAlreadyIndexed(t *testing.T) {
	t.Parallel()

	script := func(payload []byte) string {
		var update struct {
			Script struct {
				Source string `json:"source"`
			} `json:"script"`
		}
		require.NoError(t, json.Unmarshal(payload, &update))
		return update.Script.Source
	}

	buffSlice := data.NewBufferSlice(data.DefaultMaxBulkSize)
	require.NoError(t, SerializeAlteredSmartContracts(
		map[string][]*data.AlteredSmartContract{"contract": {{}}}, "b10c", buffSlice, scDeploysIndex))
	count := script(bytes.Split(buffSlice.Buffers()[0].Bytes(), []byte("\n"))[1])
	require.Contains(t, count, "if (ctx._source.lastCountedBlock == params.block) {ctx.op = 'none';} else {")
	require.Contains(t, count, "ctx._source.lastCountedBlock = params.block;")

	payload, err := serializeDeploy(&data.ScDeployInfo{TxHash: "deploy"})
	require.NoError(t, err)
	deploy := script(payload)
	require.Contains(t, deploy, "boolean known = ctx._source.deployTxHash == params.elem.upgradeTxHash;")
	require.Contains(t, deploy, "if (upgrade.upgradeTxHash == params.elem.upgradeTxHash) {known = true;}")
	require.Contains(t, deploy, "if (known) {ctx.op = 'none';} else {ctx._source.upgrades.add(params.elem);}")
}
