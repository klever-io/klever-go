package indexer

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elastic/go-elasticsearch/v8"
	"github.com/elastic/go-elasticsearch/v8/esapi"
	logger "github.com/klever-io/klever-go-logger"
	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core"
	nodeData "github.com/klever-io/klever-go/data"
	dataBlock "github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/data/indexer"
	"github.com/klever-io/klever-go/indexer/workItems"
	"github.com/stretchr/testify/require"
)

const (
	bulkAccepted    = `{"errors":false,"items":[]}`
	bulkRejected    = `{"errors":true,"items":[{"update":{"_index":"stall-test","_id":"doc-7","status":400,"error":{"type":"document_parsing_exception","reason":"failed to parse","caused_by":{"type":"illegal_argument_exception","reason":"bad field"}}}}]}`
	bulkOverloaded  = `{"errors":true,"items":[{"update":{"_index":"stall-test","_id":"doc-7","status":429,"error":{"type":"es_rejected_execution_exception","reason":"queue full"}}}]}`
	stalledLogStart = "indexing has stopped"
)

// stallState is what the fixture has seen so far.
type stallState struct {
	refused int
	written []string
	metrics map[string]uint64
	errors  []map[string]string
}

// stallFixture is a dispatcher writing blocks to an Elasticsearch that answers every request
// for block 7 with answer, and accepts the others.
type stallFixture struct {
	t          *testing.T
	dispatcher *dataDispatcher
	client     *elasticClient
	headers    bool // write the block's header instead of its transactions

	mut    sync.Mutex
	status int
	answer string
	added  int
	stallState
}

func newStallFixture(t *testing.T, cacheSize int) *stallFixture {
	f := &stallFixture{t: t, status: http.StatusOK, answer: bulkRejected, stallState: stallState{metrics: map[string]uint64{}}}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		block := strings.TrimSpace(string(body))

		f.mut.Lock()
		defer f.mut.Unlock()
		status, answer := http.StatusOK, bulkAccepted
		if block == "7" && (f.status != http.StatusOK || f.answer != bulkAccepted) {
			f.refused++
			status, answer = f.status, f.answer
		} else {
			f.written = append(f.written, block)
		}
		w.Header().Set("X-Elastic-Product", "Elasticsearch")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(server.Close)

	var err error
	f.client, err = NewElasticClient(elasticsearch.Config{Addresses: []string{server.URL}, DisableRetry: true})
	require.NoError(t, err)

	f.dispatcher, err = NewDataDispatcher(cacheSize, &mock.AppStatusHandlerStub{SetUInt64ValueHandler: func(key string, value uint64) {
		f.mut.Lock()
		defer f.mut.Unlock()
		f.metrics[key] = value
	}})
	require.NoError(t, err)
	f.dispatcher.retryInterval = 2 * time.Millisecond
	f.dispatcher.metricsPeriod = 2 * time.Millisecond

	require.NoError(t, logger.AddLogObserver(f, f))
	t.Cleanup(func() { _ = logger.RemoveLogObserver(f) })

	f.dispatcher.StartIndexData()
	t.Cleanup(func() {
		f.answerWith(http.StatusOK, bulkAccepted) // lets the worker leave its retry loop
		f.waitFor("every block to be written", func() bool { return len(f.written) == f.added })
		_ = f.dispatcher.Close()
	})

	return f
}

func (f *stallFixture) SaveHeader(header nodeData.HeaderHandler, _ []byte, _ int, _ []string) error {
	if !f.headers {
		return nil
	}
	return f.client.DoRequest(&esapi.IndexRequest{
		Index:      "stall-test",
		DocumentID: fmt.Sprintf("header-%d", header.GetNonce()),
		Body:       strings.NewReader(fmt.Sprintf("%d\n", header.GetNonce())),
	})
}

func (f *stallFixture) SaveTransactions(header nodeData.HeaderHandler, _ *indexer.Pool, _ any) error {
	if f.headers {
		return nil
	}
	return f.client.DoBulkRequest(context.Background(), bytes.NewBufferString(fmt.Sprintf("%d\n", header.GetNonce())), "")
}

func (f *stallFixture) Write(p []byte) (int, error) { return len(p), nil }

// Output collects the stall errors about this fixture's index.
func (f *stallFixture) Output(line logger.LogLineHandler) []byte {
	args, fields := line.GetArgs(), map[string]string{}
	for i := 0; i+1 < len(args); i += 2 {
		fields[args[i]] = args[i+1]
	}
	if strings.HasPrefix(line.GetMessage(), stalledLogStart) && strings.HasPrefix(fields["documents"], "stall-test/") {
		f.mut.Lock()
		f.errors = append(f.errors, fields)
		f.mut.Unlock()
	}
	return nil
}

func (f *stallFixture) IsInterfaceNil() bool { return f == nil }

func (f *stallFixture) add(nonces ...uint64) {
	f.mut.Lock()
	f.added += len(nonces)
	f.mut.Unlock()
	for _, nonce := range nonces {
		blk := &dataBlock.Block{Header: &dataBlock.BlockHeader{Nonce: nonce}}
		f.dispatcher.Add(workItems.NewItemBlock(f, &mock.MarshalizerMock{}, &indexer.ArgsSaveBlockData{Header: blk}))
	}
}

func (f *stallFixture) answerWith(status int, answer string) {
	f.mut.Lock()
	defer f.mut.Unlock()
	f.status, f.answer, f.refused = status, answer, 0
}

// state returns a copy, so an assertion that fails never holds the lock the cleanup needs.
func (f *stallFixture) state() stallState {
	f.mut.Lock()
	defer f.mut.Unlock()
	state := f.stallState
	state.written, state.errors, state.metrics = slices.Clone(state.written), slices.Clone(state.errors), maps.Clone(state.metrics)
	return state
}

func (f *stallFixture) waitFor(what string, condition func() bool) {
	f.t.Helper()
	require.Eventually(f.t, func() bool {
		f.mut.Lock()
		defer f.mut.Unlock()
		return condition()
	}, 5*time.Second, time.Millisecond, what)
}

// TestDataDispatcher_RejectedDocument is not parallel: the log observer is process-wide.
func TestDataDispatcher_RejectedDocument(t *testing.T) {
	f := newStallFixture(t, 2)
	f.add(6, 7, 8, 9)
	f.waitFor("several retries", func() bool { return f.refused > 5 })

	state := f.state()
	require.Equal(t, []string{"6"}, state.written, "nothing after the rejected block is written")
	require.Len(t, state.errors, 1, "logged once, not on every retry")
	require.Equal(t, "stall-test/doc-7", state.errors[0]["documents"])
	require.Equal(t, "document_parsing_exception: failed to parse (illegal_argument_exception: bad field)", state.errors[0]["first reason"])
	require.Contains(t, state.errors[0]["error"], "nonce 7")
	f.waitFor("the metrics to report the stall", func() bool {
		return maps.Equal(f.metrics, map[string]uint64{
			core.MetricIndexerStalled:       1,
			core.MetricIndexerQueueLength:   2,
			core.MetricIndexerQueueCapacity: 2,
		})
	})

	// the cluster going away during the stall does not end it, and it is not reported again
	f.answerWith(http.StatusServiceUnavailable, `{}`)
	f.waitFor("retries while unavailable", func() bool { return f.refused > 2 })
	f.answerWith(http.StatusOK, bulkRejected)
	f.waitFor("rejected again", func() bool { return f.refused > 2 })
	state = f.state()
	require.Equal(t, uint64(1), state.metrics[core.MetricIndexerStalled])
	require.Len(t, state.errors, 1)

	f.answerWith(http.StatusOK, bulkAccepted)
	f.waitFor("the queue to drain", func() bool { return len(f.written) == 4 })
	f.waitFor("the metrics to clear", func() bool {
		return f.metrics[core.MetricIndexerStalled] == 0 && f.metrics[core.MetricIndexerQueueLength] == 0
	})
	require.Equal(t, []string{"6", "7", "8", "9"}, f.state().written)
}

// Two rejected documents that take turns being first are each logged once.
func TestDataDispatcher_AlternatingRejectionsAreLoggedOnce(t *testing.T) {
	f := newStallFixture(t, 5)
	f.add(7)
	other := strings.ReplaceAll(bulkRejected, "doc-7", "doc-8")
	for range 3 {
		for _, answer := range []string{bulkRejected, other} {
			f.answerWith(http.StatusOK, answer)
			f.waitFor("a retry", func() bool { return f.refused > 2 })
		}
	}

	state := f.state()
	require.Len(t, state.errors, 2)
	require.Equal(t, "stall-test/doc-7", state.errors[0]["documents"])
	require.Equal(t, "stall-test/doc-8", state.errors[1]["documents"])
}

func TestDataDispatcher_OneErrorNamesEveryRejectedDocument(t *testing.T) {
	item := bulkRejected[strings.Index(bulkRejected, `{"update"`):strings.LastIndex(bulkRejected, `]}`)]
	f := newStallFixture(t, 5)
	f.answerWith(http.StatusOK, `{"errors":true,"items":[`+item+","+strings.ReplaceAll(item, "doc-7", "doc-8")+`]}`)
	f.add(7)
	f.waitFor("several retries", func() bool { return f.refused > 5 })

	state := f.state()
	require.Len(t, state.errors, 1)
	require.Equal(t, "stall-test/doc-7, stall-test/doc-8", state.errors[0]["documents"])
}

func TestDataDispatcher_TemporaryFailureIsNotAStall(t *testing.T) {
	tests := map[string]struct {
		status int
		answer string
	}{
		"document refused with 429": {http.StatusOK, bulkOverloaded},
		"request refused with 429":  {http.StatusTooManyRequests, `{}`},
		"cluster unavailable":       {http.StatusServiceUnavailable, `{}`},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newStallFixture(t, 5)
			f.answerWith(tt.status, tt.answer)
			f.add(7, 8)
			f.waitFor("several retries", func() bool { return f.refused > 5 })

			state := f.state()
			require.Empty(t, state.errors)
			require.Zero(t, state.metrics[core.MetricIndexerStalled])
			require.Empty(t, state.written)

			f.answerWith(http.StatusOK, bulkAccepted)
			f.waitFor("both blocks", func() bool { return len(f.written) == 2 })
		})
	}
}

func TestDataDispatcher_RefusedHeader(t *testing.T) {
	const badField = `{"error":{"type":"document_parsing_exception","reason":"failed to parse"},"status":400}`

	for _, status := range []int{http.StatusBadRequest, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			f := newStallFixture(t, 5)
			f.headers = true
			f.answerWith(status, badField)
			f.add(6, 7, 8)
			f.waitFor("several retries", func() bool { return f.refused > 5 })

			state := f.state()
			require.Equal(t, []string{"6"}, state.written, "nothing after the refused header is written")
			if status == http.StatusBadRequest {
				require.Len(t, state.errors, 1)
				require.Equal(t, "stall-test/header-7", state.errors[0]["documents"])
				require.Contains(t, state.errors[0]["error"], "nonce 7")
				f.waitFor("the stall metric", func() bool { return f.metrics[core.MetricIndexerStalled] == 1 })
			} else {
				require.Empty(t, state.errors)
				require.Zero(t, state.metrics[core.MetricIndexerStalled])
			}

			f.answerWith(http.StatusOK, bulkAccepted)
			f.waitFor("the queue to drain", func() bool { return len(f.written) == 3 })
			require.Equal(t, []string{"6", "7", "8"}, f.state().written)
		})
	}
}

func TestNewDataDispatcher_NilStatusHandler(t *testing.T) {
	t.Parallel()

	_, err := NewDataDispatcher(1, nil)
	require.ErrorIs(t, err, common.ErrNilStatusHandler)
}

// A bulk response describes only the first failures, but a rejection after them still counts.
func TestExtractErrorFromBulk_FindsARejectionAfterOtherFailures(t *testing.T) {
	t.Parallel()

	busy := `{"index":{"_index":"i","_id":"busy","status":429,"error":{"type":"t","reason":"r"}}},`
	err := extractErrorFromBulkBodyResponseBytes([]byte(`{"errors":true,"items":[` +
		strings.Repeat(busy, numOfErrorsToExtractBulkResponse+2) +
		`{"index":{"_index":"i","_id":"bad","status":400,"error":{"type":"t","reason":"r"}}}]}`))

	var rejected *ErrDocumentsRejected
	require.ErrorAs(t, err, &rejected)
	require.Equal(t, []RejectedDocument{{Index: "i", ID: "bad", Reason: "t: r"}}, rejected.Documents)
	require.Equal(t, numOfErrorsToExtractBulkResponse, strings.Count(err.Error(), `"busy"`))
}

// A block that is being committed waits here while Elasticsearch does not answer. Closing the
// dispatcher has to let it finish, so that the node can close its databases.
func TestDataDispatcher_CloseEndsTheWaitForRoomInTheQueue(t *testing.T) {
	t.Parallel()

	dispatcher, err := NewDataDispatcher(1, &mock.AppStatusHandlerStub{})
	require.NoError(t, err)
	item := workItems.NewItemFlushed(make(chan struct{}))
	dispatcher.Add(item)

	added := make(chan struct{})
	go func() {
		dispatcher.Add(item)
		close(added)
	}()
	select {
	case <-added:
		require.Fail(t, "it must wait while the queue is full")
	case <-time.After(50 * time.Millisecond):
	}

	require.NoError(t, dispatcher.Close())
	select {
	case <-added:
	case <-time.After(10 * time.Second):
		require.Fail(t, "it must not wait once the dispatcher is closed")
	}
}
