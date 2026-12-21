package logsevents_test

import (
	"encoding/hex"
	"fmt"
	"testing"

	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/crypto/pubkeyConverter"
	nodeData "github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/indexer"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/indexer/data"
	"github.com/klever-io/klever-go/indexer/logsevents"
	"github.com/stretchr/testify/require"
)

// benchmarkBlock builds a block of numTxs contract calls, each with one log from a contract
// carrying a writeLog and a completedTxEvent, plus one deploy every tenth transaction. It
// returns the pool and a factory for fresh transactions, since both passes write onto them.
func benchmarkBlock(numTxs int) (*indexer.Pool, func() []*data.Transaction) {
	pool := &indexer.Pool{Logs: make([]*nodeData.LogData, 0, numTxs)}
	hashes := make([]string, 0, numTxs)
	for i := 0; i < numTxs; i++ {
		rawHash := fmt.Sprintf("txhash%026d", i)
		hashes = append(hashes, hex.EncodeToString([]byte(rawHash)))

		contract := scAddress(byte(i))
		events := []*transaction.Event{
			{Identifier: []byte("writeLog"), Address: contract},
			{Identifier: []byte(core.CompletedTxEventIdentifier), Address: contract},
		}
		if i%10 == 0 {
			events = append(events, &transaction.Event{
				Identifier:  []byte(core.SCDeployIdentifier),
				Topics:      [][]byte{scAddress(byte(i + 1)), walletAddress(byte(i))},
				IsSystemLog: true,
			})
		}
		pool.Logs = append(pool.Logs, &nodeData.LogData{
			LogHandler: &transaction.Log{Address: contract, Events: events},
			TxHash:     rawHash,
		})
	}

	newTxs := func() []*data.Transaction {
		txs := make([]*data.Transaction, len(hashes))
		for i, hash := range hashes {
			txs[i] = &data.Transaction{Hash: hash}
		}
		return txs
	}

	return pool, newTxs
}

// BenchmarkLogsExtraction compares what the commit goroutine runs for the websocket payload
// (ExtractTransactionDataFromLogs) with the full extraction the elastic worker runs
// (ExtractDataFromLogs). The difference is the cost that no longer runs on the commit
// goroutine when both the websocket and Elasticsearch are enabled.
func BenchmarkLogsExtraction(b *testing.B) {
	converter, err := pubkeyConverter.NewBech32PubkeyConverter(32)
	require.NoError(b, err)
	lep, err := logsevents.NewLogsAndEventsProcessor(logsevents.ArgsLogsAndEventsProcessor{
		PubKeyConverter: converter,
		Marshalizer:     &mock.MarshalizerMock{},
		Hasher:          &mock.HasherMock{},
	})
	require.NoError(b, err)

	for _, numTxs := range []int{100, 1000} {
		pool, newTxs := benchmarkBlock(numTxs)

		b.Run(fmt.Sprintf("commit_txFieldsOnly/txs=%d", numTxs), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				txs := newTxs()
				b.StartTimer()
				lep.ExtractTransactionDataFromLogs(pool, txs)
			}
		})

		b.Run(fmt.Sprintf("worker_full/txs=%d", numTxs), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				txs := newTxs()
				b.StartTimer()
				lep.ExtractDataFromLogs(pool, txs, 100)
			}
		})
	}
}
