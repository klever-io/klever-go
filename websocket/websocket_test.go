package websocket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	ws "github.com/gorilla/websocket"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core"
	nodeData "github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/api"
	"github.com/klever-io/klever-go/data/block"
	indexerData "github.com/klever-io/klever-go/data/indexer"
	"github.com/klever-io/klever-go/data/transaction"
	indexer "github.com/klever-io/klever-go/indexer"
	"github.com/klever-io/klever-go/indexer/data"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"
)

type mockFacade struct {
	getTransactionFn  func(hash string, withResults bool) (*api.Transaction, error)
	getBlockByHashFn  func(hash string, withTxs bool) (*api.Block, error)
	getBlockByNonceFn func(nonce uint64, withTxs bool) (*api.Block, error)
}

func (m *mockFacade) GetTransaction(hash string, withResults bool) (*api.Transaction, error) {
	if m.getTransactionFn != nil {
		return m.getTransactionFn(hash, withResults)
	}
	return nil, errors.New("not implemented")
}

func (m *mockFacade) GetBlockByHash(hash string, withTxs bool) (*api.Block, error) {
	if m.getBlockByHashFn != nil {
		return m.getBlockByHashFn(hash, withTxs)
	}
	return nil, errors.New("not implemented")
}

func (m *mockFacade) GetBlockByNonce(nonce uint64, withTxs bool) (*api.Block, error) {
	if m.getBlockByNonceFn != nil {
		return m.getBlockByNonceFn(nonce, withTxs)
	}
	return nil, errors.New("not implemented")
}

func newTestHub(facade WSFacade) *SocketHub {
	return NewHub("", "", facade)
}

// assertReturnsQuickly runs fn on its own goroutine and fails the test if fn hasn't
// returned within timeout, instead of letting a regression that blocks fn hang the whole
// test (or the suite) rather than failing it.
func assertReturnsQuickly(t *testing.T, timeout time.Duration, failMsg string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		t.Fatal(failMsg)
	}
}

func newTestClient(hub *SocketHub) *client {
	return &client{
		hub:              hub,
		out:              make(chan interface{}, 10),
		alive:            true,
		sem:              make(chan struct{}, maxWorkers),
		subscribeLimiter: rate.NewLimiter(rate.Limit(hub.limits.subscribeRatePerSec), hub.limits.subscribeBurst),
	}
}

func sendRequest(hub *SocketHub, c *client, req WSRequest) WSResponse {
	hub.HandleClientRequest(c, req)

	select {
	case msg := <-c.out:
		resp, ok := msg.(WSResponse)
		if !ok {
			return WSResponse{}
		}
		return resp
	case <-time.After(2 * time.Second):
		panic("timeout waiting for response in sendRequest")
	}
}

func killClient(c *client) {
	c.aliveLock.Lock()
	c.alive = false
	c.aliveLock.Unlock()
}

type serverEnv struct {
	hub       *SocketHub
	queue     chan indexer.Event
	cancel    context.CancelFunc
	done      <-chan struct{}
	restoreFn func()
}

func startServerEnv(t *testing.T, facade WSFacade) *serverEnv {
	t.Helper()
	return startServerEnvWith(t, newTestHub(facade))
}

// startServerEnvWith runs StartServer on a hub the test built itself (one with a mirror
// configured, for example) against a private event queue, and joins it on cleanup.
func startServerEnvWith(t *testing.T, hub *SocketHub) *serverEnv {
	t.Helper()
	origQueue := indexer.EventQueue
	testQueue := make(chan indexer.Event, 10)
	indexer.EventQueue = testQueue
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		hub.StartServer(ctx)
		close(done)
	}()
	env := &serverEnv{
		hub: hub, queue: testQueue, cancel: cancel, done: done,
		restoreFn: func() { indexer.EventQueue = origQueue },
	}
	t.Cleanup(func() {
		cancel()
		<-done
		indexer.EventQueue = origQueue
	})
	return env
}

func (e *serverEnv) teardown(clients ...*client) {
	for _, c := range clients {
		killClient(c)
	}
	e.cancel()
	<-e.done
	e.restoreFn()
}

func awaitSend(t *testing.T, c *client) *Send {
	t.Helper()
	select {
	case msg := <-c.out:
		s, ok := msg.(*Send)
		require.True(t, ok)
		return s
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for event")
		return nil
	}
}

func TestHandleGetTransaction_Success(t *testing.T) {
	expectedTx := &api.Transaction{Hash: "abc123"}
	facade := &mockFacade{
		getTransactionFn: func(hash string, withResults bool) (*api.Transaction, error) {
			assert.Equal(t, "abc123", hash)
			assert.True(t, withResults)
			return expectedTx, nil
		},
	}
	hub := newTestHub(facade)
	c := newTestClient(hub)

	params, _ := json.Marshal(GetTransactionParams{Hash: "abc123", WithResults: true})
	resp := sendRequest(hub, c, WSRequest{ID: "req-1", Method: MethodGetTransaction, Params: params})

	assert.Equal(t, "req-1", resp.ID)
	assert.Empty(t, resp.Error)
	assert.Equal(t, expectedTx, resp.Data)
}

func TestHandleGetTransaction_NilFacade(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)

	params, _ := json.Marshal(GetTransactionParams{Hash: "abc123"})
	resp := sendRequest(hub, c, WSRequest{ID: "req-2", Method: MethodGetTransaction, Params: params})

	assert.Equal(t, "req-2", resp.ID)
	assert.Contains(t, resp.Error, "facade unavailable")
}

func TestHandleGetTransaction_EmptyHash(t *testing.T) {
	hub := newTestHub(&mockFacade{})
	c := newTestClient(hub)

	params, _ := json.Marshal(GetTransactionParams{})
	resp := sendRequest(hub, c, WSRequest{ID: "req-3", Method: MethodGetTransaction, Params: params})

	assert.Equal(t, "req-3", resp.ID)
	assert.Contains(t, resp.Error, "missing required param: hash")
}

func TestHandleGetTransaction_FacadeError(t *testing.T) {
	facade := &mockFacade{
		getTransactionFn: func(hash string, withResults bool) (*api.Transaction, error) {
			return nil, errors.New("db connection refused")
		},
	}
	hub := newTestHub(facade)
	c := newTestClient(hub)

	params, _ := json.Marshal(GetTransactionParams{Hash: "abc123"})
	resp := sendRequest(hub, c, WSRequest{ID: "req-4", Method: MethodGetTransaction, Params: params})

	assert.Equal(t, "req-4", resp.ID)
	assert.Equal(t, errTxNotFound, resp.Error)
}

func TestHandleGetTransaction_InvalidJSON(t *testing.T) {
	hub := newTestHub(&mockFacade{})
	c := newTestClient(hub)
	resp := sendRequest(hub, c, WSRequest{ID: "bad", Method: MethodGetTransaction, Params: json.RawMessage(`invalid`)})
	assert.Equal(t, "bad", resp.ID)
	assert.Contains(t, resp.Error, "invalid params")
}

func TestHandleGetBlock_ByNonce(t *testing.T) {
	expectedBlock := &api.Block{Hash: "block123"}
	nonce := uint64(42)
	facade := &mockFacade{
		getBlockByNonceFn: func(n uint64, withTxs bool) (*api.Block, error) {
			assert.Equal(t, uint64(42), n)
			assert.True(t, withTxs)
			return expectedBlock, nil
		},
	}
	hub := newTestHub(facade)
	c := newTestClient(hub)

	params, _ := json.Marshal(GetBlockParams{Nonce: &nonce, WithTxs: true})
	resp := sendRequest(hub, c, WSRequest{ID: "req-5", Method: MethodGetBlock, Params: params})

	assert.Equal(t, "req-5", resp.ID)
	assert.Empty(t, resp.Error)
	assert.Equal(t, expectedBlock, resp.Data)
}

func TestHandleGetBlock_ByHash(t *testing.T) {
	expectedBlock := &api.Block{Hash: "block456"}
	facade := &mockFacade{
		getBlockByHashFn: func(hash string, withTxs bool) (*api.Block, error) {
			assert.Equal(t, "block456", hash)
			return expectedBlock, nil
		},
	}
	hub := newTestHub(facade)
	c := newTestClient(hub)

	params, _ := json.Marshal(GetBlockParams{Hash: "block456"})
	resp := sendRequest(hub, c, WSRequest{ID: "req-6", Method: MethodGetBlock, Params: params})

	assert.Equal(t, "req-6", resp.ID)
	assert.Empty(t, resp.Error)
	assert.Equal(t, expectedBlock, resp.Data)
}

func TestHandleGetBlock_NoParams(t *testing.T) {
	hub := newTestHub(&mockFacade{})
	c := newTestClient(hub)

	params, _ := json.Marshal(GetBlockParams{})
	resp := sendRequest(hub, c, WSRequest{ID: "req-7", Method: MethodGetBlock, Params: params})

	assert.Equal(t, "req-7", resp.ID)
	assert.Contains(t, resp.Error, "must provide nonce or hash")
}

func TestHandleGetBlock_NilFacade(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)

	nonce := uint64(1)
	params, _ := json.Marshal(GetBlockParams{Nonce: &nonce})
	resp := sendRequest(hub, c, WSRequest{ID: "req-8", Method: MethodGetBlock, Params: params})

	assert.Equal(t, "req-8", resp.ID)
	assert.Contains(t, resp.Error, "facade unavailable")
}

func TestHandleGetBlock_InvalidJSON(t *testing.T) {
	hub := newTestHub(&mockFacade{})
	c := newTestClient(hub)
	resp := sendRequest(hub, c, WSRequest{ID: "bad2", Method: MethodGetBlock, Params: json.RawMessage(`not json`)})
	assert.Equal(t, "bad2", resp.ID)
	assert.Contains(t, resp.Error, "invalid params")
}

func TestHandleGetBlock_ByNonce_FacadeError(t *testing.T) {
	nonce := uint64(99)
	facade := &mockFacade{
		getBlockByNonceFn: func(n uint64, withTxs bool) (*api.Block, error) {
			return nil, errors.New("storage error")
		},
	}
	hub := newTestHub(facade)
	c := newTestClient(hub)

	params, _ := json.Marshal(GetBlockParams{Nonce: &nonce})
	resp := sendRequest(hub, c, WSRequest{ID: "be", Method: MethodGetBlock, Params: params})

	assert.Equal(t, "be", resp.ID)
	assert.Equal(t, errBlockNotFound, resp.Error)
}

func TestHandleGetBlock_ByHash_FacadeError(t *testing.T) {
	facade := &mockFacade{
		getBlockByHashFn: func(hash string, withTxs bool) (*api.Block, error) {
			return nil, errors.New("storage error")
		},
	}
	hub := newTestHub(facade)
	c := newTestClient(hub)

	params, _ := json.Marshal(GetBlockParams{Hash: "abc"})
	resp := sendRequest(hub, c, WSRequest{ID: "bhe", Method: MethodGetBlock, Params: params})

	assert.Equal(t, "bhe", resp.ID)
	assert.Equal(t, errBlockNotFound, resp.Error)
}

func TestHandleDynamicSubscribe_Success(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)

	params, _ := json.Marshal(SubscribeParams{Types: []string{"blocks", "transactions"}, Addresses: []string{"klv1abc"}})
	resp := sendRequest(hub, c, WSRequest{ID: "req-9", Method: MethodSubscribe, Params: params})

	assert.Equal(t, "req-9", resp.ID)
	assert.Empty(t, resp.Error)
	assert.Equal(t, "subscribed", resp.Data)

	hub.mu.Lock()
	_, ok := hub.blockSubscription[c]
	hub.mu.Unlock()
	require.True(t, ok)
}

func TestHandleDynamicSubscribe_InvalidType(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)

	params, _ := json.Marshal(SubscribeParams{Types: []string{"invalid_type"}})
	resp := sendRequest(hub, c, WSRequest{ID: "req-10", Method: MethodSubscribe, Params: params})

	assert.Equal(t, "req-10", resp.ID)
	assert.Contains(t, resp.Error, "invalid subscription type")
}

func TestHandleDynamicSubscribe_InvalidJSON(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)
	resp := sendRequest(hub, c, WSRequest{ID: "sj", Method: MethodSubscribe, Params: json.RawMessage(`bad`)})
	assert.Contains(t, resp.Error, "invalid params")
}

func TestHandleDynamicUnsubscribe_Success(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)

	hub.mu.Lock()
	hub.blockSubscription[c] = struct{}{}
	hub.mu.Unlock()

	params, _ := json.Marshal(UnsubscribeParams{Types: []string{"blocks"}})
	resp := sendRequest(hub, c, WSRequest{ID: "req-11", Method: MethodUnsubscribe, Params: params})

	assert.Equal(t, "req-11", resp.ID)
	assert.Empty(t, resp.Error)
	assert.Equal(t, "unsubscribed", resp.Data)

	hub.mu.Lock()
	_, ok := hub.blockSubscription[c]
	hub.mu.Unlock()
	require.False(t, ok)
}

func TestHandleDynamicUnsubscribe_InvalidJSON(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)
	resp := sendRequest(hub, c, WSRequest{ID: "uj", Method: MethodUnsubscribe, Params: json.RawMessage(`bad`)})
	assert.Contains(t, resp.Error, "invalid params")
}

func TestHandleDynamicUnsubscribe_InvalidType(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)

	params, _ := json.Marshal(UnsubscribeParams{Types: []string{"bogus"}})
	resp := sendRequest(hub, c, WSRequest{ID: "ut", Method: MethodUnsubscribe, Params: params})

	assert.Contains(t, resp.Error, "invalid subscription type")
}

func TestHandleClientRequest_UnknownMethod(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)
	resp := sendRequest(hub, c, WSRequest{ID: "req-12", Method: "nonexistent", Params: json.RawMessage(`{}`)})
	assert.Equal(t, "req-12", resp.ID)
	assert.Contains(t, resp.Error, "unknown method")
}

func TestDynamicSubscribe_MergesFlags(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)

	params1, _ := json.Marshal(SubscribeParams{Types: []string{"accounts"}, Addresses: []string{"klv1abc"}})
	sendRequest(hub, c, WSRequest{ID: "s1", Method: MethodSubscribe, Params: params1})

	params2, _ := json.Marshal(SubscribeParams{Types: []string{"user_transactions"}, Addresses: []string{"klv1abc"}})
	sendRequest(hub, c, WSRequest{ID: "s2", Method: MethodSubscribe, Params: params2})

	hub.mu.Lock()
	opts := hub.addressSubscription["klv1abc"][c]
	hub.mu.Unlock()

	assert.True(t, opts.acceptAccount)
	assert.True(t, opts.acceptTransaction)
}

func TestDynamicUnsubscribe_PartialFlags(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)

	hub.mu.Lock()
	hub.addressSubscription["klv1abc"] = map[*client]userOptions{
		c: {acceptAccount: true, acceptTransaction: true},
	}
	hub.mu.Unlock()

	params, _ := json.Marshal(UnsubscribeParams{Types: []string{"accounts"}, Addresses: []string{"klv1abc"}})
	sendRequest(hub, c, WSRequest{ID: "u1", Method: MethodUnsubscribe, Params: params})

	hub.mu.Lock()
	opts, ok := hub.addressSubscription["klv1abc"][c]
	hub.mu.Unlock()

	require.True(t, ok)
	assert.False(t, opts.acceptAccount)
	assert.True(t, opts.acceptTransaction)
}

func TestSend_DoesNotPanicOnClosedClient(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)
	killClient(c)

	assert.NotPanics(t, func() {
		c.send(WSResponse{ID: "x", Error: "test"})
	})

	select {
	case <-c.out:
		t.Fatal("expected no message on closed client")
	default:
	}
}

func TestSend_BufferFull(t *testing.T) {
	hub := newTestHub(nil)
	c := &client{hub: hub, out: make(chan interface{}, 1), alive: true}

	c.send("first")
	c.send("second")

	msg := <-c.out
	assert.Equal(t, "first", msg)

	select {
	case <-c.out:
		t.Fatal("expected no second message in buffer")
	default:
	}
}

func TestNewHub(t *testing.T) {
	hub := NewHub("http://example.com", "api-key", nil)
	assert.NotNil(t, hub)
	assert.Equal(t, "http://example.com", hub.postConnectionURL)
	assert.Equal(t, "api-key", hub.postConnectionAPIKey)
	assert.Nil(t, hub.facade)
	assert.NotNil(t, hub.blockSubscription)
	assert.NotNil(t, hub.transactionSubscription)
	assert.NotNil(t, hub.addressSubscription)
}

func TestNewHub_WithFacade(t *testing.T) {
	f := &mockFacade{}
	hub := NewHub("", "", f)
	assert.Equal(t, f, hub.facade)
}

func TestMarshalMessage_Blocks(t *testing.T) {
	blockData := []byte(`{"nonce":1}`)
	msg, err := marshalMessage("blocks", "", "hash1", blockData)
	require.NoError(t, err)
	assert.Equal(t, indexer.BLOCKS, msg.Type)
	assert.Equal(t, json.RawMessage(blockData), msg.Data)
	assert.Equal(t, "hash1", msg.Hash)
}

func TestMarshalMessage_BlocksInvalidType(t *testing.T) {
	msg, err := marshalMessage("blocks", "", "", "not bytes")
	assert.Error(t, err)
	assert.Nil(t, msg)
}

func TestMarshalMessage_NonBlocks(t *testing.T) {
	payload := map[string]string{"key": "value"}
	msg, err := marshalMessage("transactions", "addr1", "hash1", payload)
	require.NoError(t, err)
	assert.Equal(t, indexer.EventType("transactions"), msg.Type)
	assert.Equal(t, "addr1", msg.Address)
	assert.Equal(t, "hash1", msg.Hash)
	assert.NotEmpty(t, msg.Data)
}

func TestMarshalMessage_Logs(t *testing.T) {
	payload := &data.Logs{Address: "klv1contract", Events: []*data.Event{{Identifier: "transfer"}}}
	msg, err := marshalMessage(indexer.LOGS, "klv1contract", "hash1", payload)
	require.NoError(t, err)
	assert.Equal(t, indexer.LOGS, msg.Type)
	assert.Equal(t, "klv1contract", msg.Address)
	assert.Equal(t, "hash1", msg.Hash)
	assert.NotEmpty(t, msg.Data)
}

func TestHandleClientInsertion_BlocksAndTransactions(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)

	hub.HandleClientInsertion([]indexer.EventType{indexer.BLOCKS, indexer.TRANSACTIONS}, nil, c)

	hub.mu.Lock()
	_, hasBlock := hub.blockSubscription[c]
	_, hasTx := hub.transactionSubscription[c]
	hub.mu.Unlock()

	assert.True(t, hasBlock)
	assert.True(t, hasTx)
}

func TestHandleClientInsertion_AddressTypes(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)

	err := hub.HandleClientInsertion([]indexer.EventType{indexer.ACCOUNTS, indexer.USER_TRANSACTIONS, indexer.LOGS}, []string{"klv1test"}, c)
	require.NoError(t, err)

	hub.mu.Lock()
	opts := hub.addressSubscription["klv1test"][c]
	hub.mu.Unlock()

	assert.True(t, opts.acceptAccount)
	assert.True(t, opts.acceptTransaction)
	assert.True(t, opts.acceptLogs)
}

// TestHandleClientInsertion_RejectsDeadClient_NoSubscriberCountLeak guards a race
// fbsobreira flagged in review: NewClient starts loopIn/loopOut before the caller gets to
// call HandleClientInsertion, so a client that disconnects immediately can have loopIn's
// teardown (c.Close(), then handleClientDelete) run first. Without the IsAlive check under
// h.mu, HandleClientInsertion would still insert the now-dead client and bump
// logsSubscriberCount — which handleClientDelete already ran and so never undoes, leaving
// HasLogsSubscriberOrMirror permanently true. Simulates the ordering directly (mark the
// client dead before insertion) rather than racing real goroutines, since the property
// under test is the guard itself, not the scheduler.
func TestHandleClientInsertion_RejectsDeadClient_NoSubscriberCountLeak(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)
	c.alive = false // as if loopIn's teardown already ran

	err := hub.HandleClientInsertion([]indexer.EventType{indexer.LOGS}, []string{"klv1test"}, c)

	assert.ErrorIs(t, err, ErrClientClosed)
	hub.mu.Lock()
	_, tracked := hub.clients[c]
	_, hasAddress := hub.addressSubscription["klv1test"]
	count := hub.logsSubscriberCount.Load()
	hub.mu.Unlock()
	assert.False(t, tracked, "a dead client must never be tracked in hub.clients")
	assert.False(t, hasAddress, "a dead client must never populate addressSubscription")
	assert.Zero(t, count, "logsSubscriberCount must not be bumped for a client that never got inserted")
}

func TestContainsAddressScoped_Logs(t *testing.T) {
	assert.True(t, containsAddressScoped([]indexer.EventType{indexer.LOGS}))
}

func TestHandleClientRemoval_BlocksAndTransactions(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)

	hub.mu.Lock()
	hub.blockSubscription[c] = struct{}{}
	hub.transactionSubscription[c] = struct{}{}
	hub.mu.Unlock()

	hub.HandleClientRemoval([]indexer.EventType{indexer.BLOCKS, indexer.TRANSACTIONS}, nil, c)

	hub.mu.Lock()
	_, hasBlock := hub.blockSubscription[c]
	_, hasTx := hub.transactionSubscription[c]
	hub.mu.Unlock()

	assert.False(t, hasBlock)
	assert.False(t, hasTx)
}

func TestHandleClientRemoval_FullUnsubscribeRemovesEntry(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)

	require.NoError(t, hub.HandleClientInsertion([]indexer.EventType{indexer.ACCOUNTS}, []string{"klv1x"}, c))

	hub.HandleClientRemoval([]indexer.EventType{indexer.ACCOUNTS}, []string{"klv1x"}, c)

	hub.mu.Lock()
	_, exists := hub.addressSubscription["klv1x"]
	_, indexed := hub.clientAddrs[c]
	total := hub.totalAddresses
	hub.mu.Unlock()

	assert.False(t, exists)
	assert.False(t, indexed)
	assert.Zero(t, total)
}

func TestHandleClientRemoval_LogsOnlyLeavesOtherFlagsIntact(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)

	hub.mu.Lock()
	hub.addressSubscription["klv1x"] = map[*client]userOptions{c: {acceptAccount: true, acceptLogs: true}}
	hub.mu.Unlock()

	hub.HandleClientRemoval([]indexer.EventType{indexer.LOGS}, []string{"klv1x"}, c)

	hub.mu.Lock()
	opts, exists := hub.addressSubscription["klv1x"][c]
	hub.mu.Unlock()

	require.True(t, exists, "address entry must survive while acceptAccount is still set")
	assert.True(t, opts.acceptAccount)
	assert.False(t, opts.acceptLogs)

	hub.HandleClientRemoval([]indexer.EventType{indexer.ACCOUNTS}, []string{"klv1x"}, c)

	hub.mu.Lock()
	_, exists = hub.addressSubscription["klv1x"]
	hub.mu.Unlock()
	assert.False(t, exists, "address entry must be removed once every flag is cleared")
}

func TestHandleClientRemoval_UnknownAddressNoOp(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)

	assert.NotPanics(t, func() {
		hub.HandleClientRemoval([]indexer.EventType{indexer.ACCOUNTS}, []string{"klv1nonexistent"}, c)
	})
}

func TestHandleClientRemoval_ClientNotInAddressMap(t *testing.T) {
	hub := newTestHub(nil)
	c1 := newTestClient(hub)
	c2 := newTestClient(hub)

	hub.mu.Lock()
	hub.addressSubscription["klv1a"] = map[*client]userOptions{c1: {acceptAccount: true}}
	hub.mu.Unlock()

	hub.HandleClientRemoval([]indexer.EventType{indexer.ACCOUNTS}, []string{"klv1a"}, c2)

	hub.mu.Lock()
	opts, ok := hub.addressSubscription["klv1a"][c1]
	hub.mu.Unlock()
	assert.True(t, ok)
	assert.True(t, opts.acceptAccount)
}

func TestHandleClientDelete(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)
	// Insert through the hub so the per-client index sees the pair, then kill the client so
	// the Close inside teardown is a no-op on the nil conn.
	require.NoError(t, hub.HandleClientInsertion([]indexer.EventType{indexer.BLOCKS, indexer.TRANSACTIONS, indexer.ACCOUNTS}, []string{"klv1a"}, c))
	killClient(c)

	hub.handleClientDelete(c)

	hub.mu.Lock()
	_, hasBlock := hub.blockSubscription[c]
	_, hasTx := hub.transactionSubscription[c]
	_, hasAddr := hub.addressSubscription["klv1a"][c]
	_, hasKey := hub.addressSubscription["klv1a"]
	hub.mu.Unlock()

	assert.False(t, hasBlock)
	assert.False(t, hasTx)
	assert.False(t, hasAddr)
	assert.False(t, hasKey, "an emptied address key must be reclaimed (GHSA-4fwh Impact C)")
}

func TestRemoveClient(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)
	// newTestClient has a nil conn; flip alive=false so the Close() inside the removal is
	// a no-op.
	killClient(c)

	hub.mu.Lock()
	hub.blockSubscription[c] = struct{}{}
	hub.mu.Unlock()

	// Removal runs inline: it must not depend on StartServer draining a hand-off channel,
	// or a caller would block forever once the hub has shut down.
	assertReturnsQuickly(t, 2*time.Second, "RemoveClient blocked with no StartServer running", func() {
		hub.RemoveClient(c)
	})

	hub.mu.Lock()
	_, has := hub.blockSubscription[c]
	hub.mu.Unlock()
	assert.False(t, has, "RemoveClient must drop the client's subscriptions")
}

func TestIsAlive(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)

	assert.True(t, c.IsAlive())
	killClient(c)
	assert.False(t, c.IsAlive())
}

func TestDeleteAll(t *testing.T) {
	hub := newTestHub(nil)
	c1 := newTestClient(hub)
	c2 := newTestClient(hub)
	c3 := newTestClient(hub)
	killClient(c1)
	killClient(c2)
	killClient(c3)

	hub.mu.Lock()
	hub.blockSubscription[c1] = struct{}{}
	hub.transactionSubscription[c2] = struct{}{}
	hub.addressSubscription["klv1a"] = map[*client]userOptions{c3: {acceptAccount: true}}
	hub.mu.Unlock()

	hub.deleteAll()

	hub.mu.Lock()
	assert.Empty(t, hub.blockSubscription)
	assert.Empty(t, hub.transactionSubscription)
	_, hasC3 := hub.addressSubscription["klv1a"][c3]
	hub.mu.Unlock()
	assert.False(t, hasC3)
}

func TestPostWSConnection_WithServer(t *testing.T) {
	receivedCh := make(chan []byte, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 4096)
		n, _ := r.Body.Read(buf)
		receivedCh <- buf[:n]
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	hub := NewHub(ts.URL, "test-key", nil)
	err := hub.postWSConnection(t.Context(), &Send{Type: indexer.BLOCKS, Data: []byte(`{}`)})
	assert.NoError(t, err)

	select {
	case received := <-receivedCh:
		assert.NotEmpty(t, received)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for POST request")
	}
}

func TestAsyncPost_NoopWithoutConfig(t *testing.T) {
	hub := newTestHub(nil)
	assert.Nil(t, hub.postQueue)

	// A select on a nil channel always falls straight to its default case (it never
	// blocks), so the timeout alone wouldn't catch a regression that deleted asyncPost's
	// `postQueue == nil` early return — the select would just keep taking default. Assert
	// the drop-warn counter too: taking that path (instead of the early return) fires it.
	assertReturnsQuickly(t, 2*time.Second, "asyncPost blocked with no mirror configured", func() {
		hub.asyncPost(&Send{Type: indexer.BLOCKS, Data: []byte(`{}`)})
	})
	assert.Zero(t, hub.queueDropWarn.count.Get(),
		"asyncPost must take the postQueue == nil early return, not fall through to the drop-warn path")
}

func TestNewHub_PostQueueAllocatedOnlyWhenConfigured(t *testing.T) {
	assert.Nil(t, NewHub("", "", nil).postQueue, "no URL or API key: mirror disabled")
	assert.NotNil(t, NewHub("http://example.com", "", nil).postQueue, "URL set: mirror enabled")
	// An API key with no URL can never succeed (every request would fail inside the HTTP
	// client with "no Host in request URL"), so the mirror requires a URL — API key alone
	// leaves postQueue nil rather than starting postWorkerCount workers doomed to fail.
	assert.Nil(t, NewHub("", "api-key", nil).postQueue, "API key without URL: mirror stays disabled")
}

func TestSocketHub_SetAppStatusHandler_NilIsNoop(t *testing.T) {
	hub := newTestHub(nil)
	original := hub.appStatusHandler
	require.NotNil(t, original, "NewHub must default to a non-nil handler")

	hub.SetAppStatusHandler(nil)
	assert.Same(t, original, hub.appStatusHandler, "a nil handler must not replace the default")
}

func TestAsyncPost_QueueFull_IncrementsAppStatusMetric(t *testing.T) {
	hub := NewHub("http://example.invalid", "key", nil)

	var incremented []string
	hub.SetAppStatusHandler(&mock.AppStatusHandlerStub{
		IncrementHandler: func(key string) {
			incremented = append(incremented, key)
		},
	})

	for i := 0; i < hub.limits.postQueueSize; i++ {
		hub.asyncPost(&Send{Type: indexer.BLOCKS, Hash: fmt.Sprintf("seed-%d", i)})
	}
	require.Empty(t, incremented, "must not increment before the queue is actually full")

	hub.asyncPost(&Send{Type: indexer.BLOCKS, Hash: "overflow"})
	assert.Equal(t, []string{core.MetricWSMirrorQueueDroppedTotal}, incremented)
}

func TestStartPostWorkers_PostFailure_IncrementsAppStatusMetric(t *testing.T) {
	hub := NewHub("http://example.invalid", "key", nil)

	var mu sync.Mutex
	var incremented []string
	hub.SetAppStatusHandler(&mock.AppStatusHandlerStub{
		IncrementHandler: func(key string) {
			mu.Lock()
			defer mu.Unlock()
			incremented = append(incremented, key)
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		hub.postWorkersWG.Wait()
	}()
	hub.startPostWorkers(ctx)

	// example.invalid never resolves (RFC 6761), so every post to it fails.
	hub.asyncPost(&Send{Type: indexer.BLOCKS, Hash: "will-fail"})

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(incremented) > 0
	}, 2*time.Second, 10*time.Millisecond, "expected a post-failure metric increment")

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, core.MetricWSMirrorPostFailuresTotal, incremented[0])
}

func TestAsyncPost_DeliversToWorker(t *testing.T) {
	type receivedPost struct {
		body []byte
		err  error
	}
	receivedCh := make(chan receivedPost, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		receivedCh <- receivedPost{body: body, err: err}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	hub := NewHub(ts.URL, "test-key", nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		hub.postWorkersWG.Wait()
	}()
	hub.startPostWorkers(ctx)

	hub.asyncPost(&Send{Type: indexer.BLOCKS, Data: []byte(`{"nonce":1}`)})

	select {
	case received := <-receivedCh:
		require.NoError(t, received.err)
		assert.JSONEq(t,
			`{"type":"blocks","address":"","hash":"","data":{"nonce":1}}`,
			string(received.body),
		)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for mirrored POST")
	}
}

func TestAsyncPost_DropsWhenQueueFull(t *testing.T) {
	hub := NewHub("http://example.invalid", "key", nil)
	// No workers started: the queue only drains via asyncPost's own capacity, so filling
	// it exercises the drop-on-full path deterministically without a live HTTP server.
	// Each seed message is distinct (by Hash) so the assertions below can tell "the new
	// send was dropped" apart from "an existing send was evicted to make room for it" —
	// both would otherwise leave the queue at the same length.
	for i := 0; i < hub.limits.postQueueSize; i++ {
		hub.asyncPost(&Send{Type: indexer.BLOCKS, Hash: fmt.Sprintf("seed-%d", i)})
	}
	require.Len(t, hub.postQueue, hub.limits.postQueueSize)

	assertReturnsQuickly(t, 2*time.Second, "asyncPost blocked on a full queue instead of dropping", func() {
		hub.asyncPost(&Send{Type: indexer.BLOCKS, Hash: "overflow"})
	})

	require.Len(t, hub.postQueue, hub.limits.postQueueSize, "queue-full send must be dropped, not queued")
	for i := 0; i < hub.limits.postQueueSize; i++ {
		msg := <-hub.postQueue
		assert.NotEqual(t, "overflow", msg.Hash,
			"overflow message must be dropped, not enqueued in place of an existing one")
	}
}

func TestStartPostWorkers_StopOnContextCancel(t *testing.T) {
	hub := NewHub("http://example.invalid", "key", nil)
	ctx, cancel := context.WithCancel(context.Background())
	hub.startPostWorkers(ctx)
	cancel()

	// Deterministically prove every worker actually exited, rather than assuming it did
	// after a fixed sleep: postWorkersWG.Wait() only returns once each worker's Done()
	// fires. A stuck worker hangs this test instead of passing silently.
	assertReturnsQuickly(t, 2*time.Second, "post workers did not exit after context cancellation", func() {
		hub.postWorkersWG.Wait()
	})
}

func TestStartPostWorkers_NoopWithoutConfig(t *testing.T) {
	hub := newTestHub(nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	hub.startPostWorkers(ctx)

	// Prove no workers were actually started (not just "didn't panic"): if
	// startPostWorkers incorrectly launched goroutines despite the nil queue, they'd be
	// registered in postWorkersWG and this Wait() would hang until the timeout below
	// instead of returning immediately.
	assertReturnsQuickly(t, 2*time.Second, "startPostWorkers appears to have started workers despite no mirror config", func() {
		hub.postWorkersWG.Wait()
	})
}

// TestStartPostWorkers_BoundedInFlightAndCtxCancelAbortsRequest covers the actual
// invariant this worker pool exists for — at most postWorkerCount mirror requests running
// concurrently — plus ctx cancellation aborting an in-flight request rather than waiting
// out httpClient's full timeout. Every other test in this file would stay green even if
// startPostWorkers reverted to `go func(){ h.postWSConnection(...) }()` per request: none
// of them ever gets postWorkerCount+1 requests in flight at once, and
// StopOnContextCancel/DeliversToWorker never have a request actually parked in the
// handler when ctx is cancelled. A blocking httptest handler is needed to prove both.
func TestStartPostWorkers_BoundedInFlightAndCtxCancelAbortsRequest(t *testing.T) {
	const totalSends = defaultPostWorkerCount * 4

	var inFlight int64
	var peakInFlight int64
	var peakMu sync.Mutex
	release := make(chan struct{})
	handlerEntered := make(chan struct{}, totalSends)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt64(&inFlight, 1)
		defer atomic.AddInt64(&inFlight, -1)
		peakMu.Lock()
		if n > peakInFlight {
			peakInFlight = n
		}
		peakMu.Unlock()
		handlerEntered <- struct{}{}
		select {
		case <-release:
			w.WriteHeader(http.StatusOK)
		case <-r.Context().Done():
			// Client aborted (ctx cancellation below): nothing left to write to.
		}
	}))
	defer ts.Close()

	hub := NewHub(ts.URL, "key", nil)
	ctx, cancel := context.WithCancel(context.Background())
	hub.startPostWorkers(ctx)

	for i := 0; i < totalSends; i++ {
		hub.asyncPost(&Send{Type: indexer.BLOCKS, Hash: fmt.Sprintf("req-%d", i)})
	}

	// Wait until postWorkerCount handlers are simultaneously parked: proves the bound is
	// actually being exercised, since anything beyond postWorkerCount must wait for a free
	// worker instead of firing its request immediately.
	for i := 0; i < defaultPostWorkerCount; i++ {
		select {
		case <-handlerEntered:
		case <-time.After(2 * time.Second):
			t.Fatalf("expected %d concurrent in-flight requests, only saw %d", defaultPostWorkerCount, i)
		}
	}

	// Give an (incorrect) unbounded pool a chance to also enter the handler before reading
	// the peak, so a regression back to one-goroutine-per-send would actually show up here.
	time.Sleep(50 * time.Millisecond)
	peakMu.Lock()
	got := peakInFlight
	peakMu.Unlock()
	assert.LessOrEqual(t, got, int64(defaultPostWorkerCount), "more than postWorkerCount mirror requests were in flight at once")

	// Cancel while postWorkerCount requests are parked in the handler (blocked on release,
	// which nothing closes) — proves ctx cancellation aborts the in-flight request instead
	// of running out httpClient's 10s timeout.
	start := time.Now()
	cancel()
	assertReturnsQuickly(t, 5*time.Second, "post workers did not exit promptly on context cancellation with requests in flight", func() {
		hub.postWorkersWG.Wait()
	})
	assert.Less(t, time.Since(start), 9*time.Second, "workers should exit well before httpClient's 10s timeout")
	close(release)
}

func TestStartServer_ContextCancel(t *testing.T) {
	env := startServerEnv(t, nil)
	c := newTestClient(env.hub)
	killClient(c)

	env.hub.mu.Lock()
	env.hub.blockSubscription[c] = struct{}{}
	env.hub.mu.Unlock()

	env.teardown()

	env.hub.mu.Lock()
	_, has := env.hub.blockSubscription[c]
	env.hub.mu.Unlock()
	assert.False(t, has)
}

func TestStartServer_BlocksEvent(t *testing.T) {
	env := startServerEnv(t, nil)
	c := newTestClient(env.hub)

	env.hub.mu.Lock()
	env.hub.blockSubscription[c] = struct{}{}
	env.hub.mu.Unlock()

	env.queue <- indexer.Event{EvType: indexer.BLOCKS, Message: []byte(`{"nonce":1}`)}

	s := awaitSend(t, c)
	assert.Equal(t, indexer.BLOCKS, s.Type)

	env.teardown(c)
}

func TestStartServer_TransactionEvent(t *testing.T) {
	env := startServerEnv(t, nil)
	c := newTestClient(env.hub)

	env.hub.mu.Lock()
	env.hub.transactionSubscription[c] = struct{}{}
	env.hub.mu.Unlock()

	env.queue <- indexer.Event{EvType: indexer.TRANSACTIONS, Message: map[string]string{"hash": "abc"}}

	s := awaitSend(t, c)
	assert.Equal(t, indexer.TRANSACTIONS, s.Type)

	env.teardown(c)
}

func TestStartServer_AccountsEvent(t *testing.T) {
	env := startServerEnv(t, nil)
	c := newTestClient(env.hub)

	env.hub.mu.Lock()
	env.hub.addressSubscription["klv1test"] = map[*client]userOptions{c: {acceptAccount: true}}
	env.hub.mu.Unlock()

	env.queue <- indexer.Event{
		EvType:  indexer.ACCOUNTS,
		Message: map[string]*data.AccountInfo{"klv1test": {Address: "klv1test", Balance: 100}},
	}

	s := awaitSend(t, c)
	assert.Equal(t, indexer.ACCOUNTS, s.Type)
	assert.Equal(t, "klv1test", s.Address)

	env.teardown(c)
}

func TestStartServer_AccountsEvent_NoSubscribers(t *testing.T) {
	env := startServerEnv(t, nil)

	env.queue <- indexer.Event{
		EvType:  indexer.ACCOUNTS,
		Message: map[string]*data.AccountInfo{"klv1nobody": {Address: "klv1nobody"}},
	}

	time.Sleep(100 * time.Millisecond)
	env.teardown()
}

func TestStartServer_LogsEvent(t *testing.T) {
	env := startServerEnv(t, nil)
	c := newTestClient(env.hub)

	env.hub.mu.Lock()
	env.hub.addressSubscription["klv1contract"] = map[*client]userOptions{c: {acceptLogs: true}}
	env.hub.mu.Unlock()

	env.queue <- indexer.Event{
		EvType:  indexer.LOGS,
		Message: []*data.Logs{{ID: "txhash1", Address: "klv1contract", Events: []*data.Event{{Identifier: "transfer"}}}},
	}

	s := awaitSend(t, c)
	assert.Equal(t, indexer.LOGS, s.Type)
	assert.Equal(t, "klv1contract", s.Address)
	assert.Equal(t, "txhash1", s.Hash)

	env.teardown(c)
}

// TestStartServer_LogsEvent_DeliversToNestedEventAddress guards fbsobreira's review
// finding that a log entry was dispatched only under entry.Address, even though a deploy
// tx attributes entry.Address to the *deployer* (see getLogAddressByTx in
// core/process/transactionLog) while the entry's own events carry the newly deployed
// contract's address — so a subscriber watching the new contract never saw its own
// deploy/init events, only the deployer's wallet did. The same gap applied to any nested
// cross-contract call's inner contract, the README's former "Known Limitations" entry.
func TestStartServer_LogsEvent_DeliversToNestedEventAddress(t *testing.T) {
	env := startServerEnv(t, nil)
	c := newTestClient(env.hub)

	env.hub.mu.Lock()
	env.hub.addressSubscription["klv1newcontract"] = map[*client]userOptions{c: {acceptLogs: true}}
	env.hub.mu.Unlock()

	env.queue <- indexer.Event{
		EvType: indexer.LOGS,
		Message: []*data.Logs{{
			ID:      "txhash1",
			Address: "klv1deployer",
			Events:  []*data.Event{{Address: "klv1newcontract", Identifier: "init"}},
		}},
	}

	s := awaitSend(t, c)
	assert.Equal(t, indexer.LOGS, s.Type)
	assert.Equal(t, "klv1newcontract", s.Address, "a subscriber to the deployed contract's own address must be reached, not just the deployer's")
	assert.Equal(t, "txhash1", s.Hash)

	env.teardown(c)
}

// TestStartServer_AccountsEvent_NoSubscribersButMirrorConfigured guards the fix
// generalizing the "skip when nobody's listening" gate (previously LOGS-only) to every
// address-scoped handler via dispatchToAddress: an ACCOUNTS event with zero subscribers
// must still reach a configured mirror, exactly as it did before the gate was
// generalized, since the gate only skips when there is neither a subscriber nor a mirror.
func TestStartServer_AccountsEvent_NoSubscribersButMirrorConfigured(t *testing.T) {
	receivedCh := make(chan []byte, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		receivedCh <- body
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	hub := NewHub(ts.URL, "", nil)
	ctx, cancel := context.WithCancel(context.Background())
	origQueue := indexer.EventQueue
	testQueue := make(chan indexer.Event, 10)
	indexer.EventQueue = testQueue
	t.Cleanup(func() { indexer.EventQueue = origQueue })
	done := make(chan struct{})
	go func() {
		hub.StartServer(ctx)
		close(done)
	}()
	defer func() {
		cancel()
		<-done
	}()

	testQueue <- indexer.Event{
		EvType:  indexer.ACCOUNTS,
		Message: map[string]*data.AccountInfo{"klv1nobody": {Address: "klv1nobody"}},
	}

	select {
	case body := <-receivedCh:
		assert.Contains(t, string(body), "klv1nobody")
	case <-time.After(2 * time.Second):
		t.Fatal("mirror did not receive the ACCOUNTS event despite having no subscribers")
	}
}

func TestStartServer_LogsEvent_NoSubscribers(t *testing.T) {
	env := startServerEnv(t, nil)
	c := newTestClient(env.hub)

	env.hub.mu.Lock()
	env.hub.blockSubscription[c] = struct{}{}
	env.hub.mu.Unlock()

	env.queue <- indexer.Event{
		EvType:  indexer.LOGS,
		Message: []*data.Logs{{Address: "klv1nobody"}},
	}
	// StartServer drains env.queue in order; observing this second, subscribed event
	// confirms the no-subscriber LOGS event above was already processed without
	// panicking, without needing a sleep to "give it time".
	env.queue <- indexer.Event{EvType: indexer.BLOCKS, Message: []byte(`{"nonce":1}`)}

	s := awaitSend(t, c)
	assert.Equal(t, indexer.BLOCKS, s.Type)

	env.teardown(c)
}

func TestHasLogsSubscriberOrMirror(t *testing.T) {
	hub := newTestHub(nil)
	assert.False(t, hub.HasLogsSubscriberOrMirror(), "no client, no mirror: nothing would receive a LOGS event")

	c := newTestClient(hub)
	require.NoError(t, hub.HandleClientInsertion([]indexer.EventType{indexer.ACCOUNTS}, []string{"klv1contract"}, c))
	assert.False(t, hub.HasLogsSubscriberOrMirror(), "a subscriber for a different type must not count as a LOGS subscriber")

	require.NoError(t, hub.HandleClientInsertion([]indexer.EventType{indexer.LOGS}, []string{"klv1contract"}, c))
	assert.True(t, hub.HasLogsSubscriberOrMirror(), "an address-scoped LOGS subscriber must count")
	assert.Equal(t, int64(1), hub.logsSubscriberCount.Load())

	require.NoError(t, hub.HandleClientInsertion([]indexer.EventType{indexer.LOGS}, []string{"klv1contract"}, c))
	assert.Equal(t, int64(1), hub.logsSubscriberCount.Load(), "re-subscribing the same (address, client) to LOGS must not double-count")

	// logsSubscriberCount must stay in sync incrementally (not just the map), since
	// HasLogsSubscriberOrMirror no longer scans addressSubscription itself (see the
	// field's doc comment) — covering unsubscribe, a redundant repeated unsubscribe, and
	// disconnect.
	hub.HandleClientRemoval([]indexer.EventType{indexer.LOGS}, []string{"klv1contract"}, c)
	assert.False(t, hub.HasLogsSubscriberOrMirror(), "unsubscribing from LOGS must decrement the counter")
	assert.Equal(t, int64(0), hub.logsSubscriberCount.Load())

	// A second, redundant unsubscribe (already-cleared acceptLogs) must not drive the
	// counter negative — a negative count masks a later genuine subscriber, since
	// HasLogsSubscriberOrMirror only checks count > 0.
	hub.HandleClientRemoval([]indexer.EventType{indexer.LOGS}, []string{"klv1contract"}, c)
	assert.Equal(t, int64(0), hub.logsSubscriberCount.Load(), "a repeated unsubscribe must not drive the counter negative")

	require.NoError(t, hub.HandleClientInsertion([]indexer.EventType{indexer.LOGS}, []string{"klv1contract"}, c))
	require.Equal(t, int64(1), hub.logsSubscriberCount.Load())
	killClient(c) // newTestClient's conn is nil; killClient makes close() a no-op so handleClientDelete is safe to call directly.
	hub.handleClientDelete(c)
	assert.Equal(t, int64(0), hub.logsSubscriberCount.Load(), "disconnecting a client must decrement the counter for every address it accepted LOGS on")

	mirrorHub := NewHub("http://mirror.example", "", nil, Limits{MirrorLogs: true})
	assert.True(t, mirrorHub.HasLogsSubscriberOrMirror(), "a configured mirror with MirrorLogs must count even with no client subscribers")
	assert.True(t, mirrorHub.MirrorsLogs(), "a configured mirror with MirrorLogs takes every entry")
	assert.False(t, hub.MirrorsLogs(), "no mirror configured: entries go to subscribers only")

	mirrorNoLogsHub := NewHub("http://mirror.example", "", nil)
	assert.False(t, mirrorNoLogsHub.HasLogsSubscriberOrMirror(), "a mirror without MirrorLogs never receives LOGS, so it must not count")

	logsNoMirrorHub := NewHub("", "", nil, Limits{MirrorLogs: true})
	assert.False(t, logsNoMirrorHub.HasLogsSubscriberOrMirror(), "MirrorLogs without a mirror URL has nowhere to post and must not count")

	apiKeyOnlyHub := NewHub("", "api-key-without-url", nil)
	assert.False(t, apiKeyOnlyHub.HasLogsSubscriberOrMirror(), "an API key without a URL never actually enables the mirror (see NewHub)")
}

// TestHasLogsSubscriberOrMirror_NeverBlocksOnHubMutex guards the exact scenario a
// reviewer flagged: HasLogsSubscriberOrMirror runs synchronously on the block-commit
// goroutine, and handleClientDelete holds h.mu (Lock) across a socket close and a full
// map scan. If the checker still took h.mu (RLock), a burst of client disconnects could
// park the commit goroutine behind that queue (RWMutex gives a pending writer priority
// over new readers). Holding h.mu.Lock() for the whole test and calling the checker from
// another goroutine proves it returns without ever needing the lock.
func TestHasLogsSubscriberOrMirror_NeverBlocksOnHubMutex(t *testing.T) {
	hub := newTestHub(nil)
	hub.mu.Lock()
	defer hub.mu.Unlock()

	assertReturnsQuickly(t, time.Second, "HasLogsSubscriberOrMirror blocked while h.mu was held elsewhere", func() {
		hub.HasLogsSubscriberOrMirror()
	})
}

func TestStartServer_LogsEvent_MultipleEntriesDifferentAddresses(t *testing.T) {
	env := startServerEnv(t, nil)
	cA := newTestClient(env.hub)
	cB := newTestClient(env.hub)

	env.hub.mu.Lock()
	env.hub.addressSubscription["klv1contractA"] = map[*client]userOptions{cA: {acceptLogs: true}}
	env.hub.addressSubscription["klv1contractB"] = map[*client]userOptions{cB: {acceptLogs: true}}
	env.hub.mu.Unlock()

	env.queue <- indexer.Event{
		EvType: indexer.LOGS,
		Message: []*data.Logs{
			{Address: "klv1contractA", Events: []*data.Event{{Identifier: "eventA"}}},
			{Address: "klv1contractB", Events: []*data.Event{{Identifier: "eventB"}}},
		},
	}

	sA := awaitSend(t, cA)
	assert.Equal(t, "klv1contractA", sA.Address)

	sB := awaitSend(t, cB)
	assert.Equal(t, "klv1contractB", sB.Address)

	select {
	case <-cA.out:
		t.Fatal("client A must not receive client B's log entry")
	default:
	}
	select {
	case <-cB.out:
		t.Fatal("client B must not receive client A's log entry")
	default:
	}

	env.teardown(cA, cB)
}

func TestStartServer_UserTransactionEvent(t *testing.T) {
	env := startServerEnv(t, nil)
	c := newTestClient(env.hub)

	env.hub.mu.Lock()
	env.hub.addressSubscription["klv1sender"] = map[*client]userOptions{c: {acceptTransaction: true}}
	env.hub.mu.Unlock()

	env.queue <- indexer.Event{
		EvType: indexer.USER_TRANSACTIONS,
		Message: []*data.Transaction{{
			Hash: "tx1", Sender: "klv1sender",
			Receipts: []map[string]interface{}{{"to": "klv1receiver"}},
		}},
	}

	s := awaitSend(t, c)
	assert.Equal(t, indexer.USER_TRANSACTIONS, s.Type)

	env.teardown(c)
}

func TestStartServer_UserTransaction_NoReceiptTo(t *testing.T) {
	env := startServerEnv(t, nil)
	c := newTestClient(env.hub)

	env.hub.mu.Lock()
	env.hub.addressSubscription["klv1sender"] = map[*client]userOptions{c: {acceptTransaction: true}}
	env.hub.mu.Unlock()

	env.queue <- indexer.Event{
		EvType: indexer.USER_TRANSACTIONS,
		Message: []*data.Transaction{{
			Hash: "tx-no-to", Sender: "klv1sender",
			Receipts: []map[string]interface{}{{"amount": "100"}},
		}},
	}

	s := awaitSend(t, c)
	assert.Equal(t, indexer.USER_TRANSACTIONS, s.Type)

	env.teardown(c)
}

func setupTestWSServer(t *testing.T, hub *SocketHub) (*ws.Conn, func()) {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrader := ws.Upgrader{}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		NewClient(conn, hub)
	}))

	url := "ws" + strings.TrimPrefix(s.URL, "http")
	conn, _, err := ws.DefaultDialer.Dial(url, nil)
	require.NoError(t, err)

	time.Sleep(50 * time.Millisecond)

	return conn, func() {
		conn.Close()
		s.Close()
		time.Sleep(50 * time.Millisecond)
	}
}

func TestNewClient_LoopIn_TextMessage(t *testing.T) {
	facade := &mockFacade{
		getTransactionFn: func(hash string, withResults bool) (*api.Transaction, error) {
			return &api.Transaction{Hash: hash}, nil
		},
	}
	hub := newTestHub(facade)
	conn, cleanup := setupTestWSServer(t, hub)
	defer cleanup()

	err := conn.WriteJSON(WSRequest{ID: "live-1", Method: MethodGetTransaction, Params: json.RawMessage(`{"hash":"live_hash"}`)})
	require.NoError(t, err)

	var resp WSResponse
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	err = conn.ReadJSON(&resp)
	require.NoError(t, err)

	assert.Equal(t, "live-1", resp.ID)
	assert.Empty(t, resp.Error)
}

func TestNewClient_LoopIn_InvalidJSON(t *testing.T) {
	hub := newTestHub(nil)
	conn, cleanup := setupTestWSServer(t, hub)
	defer cleanup()

	err := conn.WriteMessage(ws.TextMessage, []byte(`not valid json`))
	require.NoError(t, err)

	var resp WSResponse
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	err = conn.ReadJSON(&resp)
	require.NoError(t, err)

	assert.Contains(t, resp.Error, "invalid json")
}

func TestNewClient_LoopIn_ConnectionClose(t *testing.T) {
	hub := newTestHub(nil)
	conn, cleanup := setupTestWSServer(t, hub)

	err := conn.WriteMessage(ws.CloseMessage, ws.FormatCloseMessage(ws.CloseNormalClosure, "bye"))
	require.NoError(t, err)

	time.Sleep(100 * time.Millisecond)
	cleanup()
}

// TestLogsSubscriberCount_PerAddressAcrossRealPaths drives the counter only through the
// real insertion/removal paths (never by writing acceptLogs into the map directly, which
// would leave the counter out of step), with several addresses so a bug that adjusts it once
// per client rather than once per (address, client) pair cannot pass.
func TestLogsSubscriberCount_PerAddressAcrossRealPaths(t *testing.T) {
	hub := newTestHub(nil)
	c := newTestClient(hub)
	addrs := []string{"klv1a", "klv1b", "klv1c"}

	require.NoError(t, hub.HandleClientInsertion([]indexer.EventType{indexer.LOGS}, addrs, c))
	assert.Equal(t, int64(3), hub.logsSubscriberCount.Load())

	hub.HandleClientRemoval([]indexer.EventType{indexer.LOGS}, addrs[:2], c)
	assert.Equal(t, int64(1), hub.logsSubscriberCount.Load(), "removing LOGS on two of three addresses must drop the count by exactly two")

	hub.HandleClientRemoval([]indexer.EventType{indexer.LOGS}, addrs, c)
	assert.Equal(t, int64(0), hub.logsSubscriberCount.Load(), "the already-removed addresses must not be decremented twice")

	// Merge, then partial unsubscribe: ACCOUNTS+LOGS on one address, drop ACCOUNTS only. The
	// pair still accepts LOGS, so it must still count.
	require.NoError(t, hub.HandleClientInsertion([]indexer.EventType{indexer.ACCOUNTS, indexer.LOGS}, []string{"klv1a"}, c))
	assert.Equal(t, int64(1), hub.logsSubscriberCount.Load())
	hub.HandleClientRemoval([]indexer.EventType{indexer.ACCOUNTS}, []string{"klv1a"}, c)
	assert.Equal(t, int64(1), hub.logsSubscriberCount.Load(), "dropping ACCOUNTS must leave the LOGS subscription counted")
	assert.True(t, hub.HasLogsSubscriberOrMirror())
}

// TestDeleteAll_ClosesLogsGate pins the shutdown behavior a reviewer flagged: unwiring the
// checker (nil) leaves dispatchLogEvents converting every block's logs for a LOGS event
// nothing drains, while UseEventQueue stays true. A stopped hub must install a checker that
// answers "nobody", and reset the count.
func TestDeleteAll_ClosesLogsGate(t *testing.T) {
	original := indexer.GetLogsSubscriberChecker()
	t.Cleanup(func() { indexer.SetLogsSubscriberChecker(original) })

	hub := newTestHub(nil)
	c := newTestClient(hub)
	require.NoError(t, hub.HandleClientInsertion([]indexer.EventType{indexer.LOGS}, []string{"klv1a", "klv1b"}, c))
	indexer.SetLogsSubscriberChecker(hub)
	require.True(t, indexer.GetLogsSubscriberChecker().HasLogsSubscriberOrMirror())

	killClient(c)
	hub.deleteAll()

	assert.Equal(t, int64(0), hub.logsSubscriberCount.Load())
	checker := indexer.GetLogsSubscriberChecker()
	require.NotNil(t, checker, "a stopped hub must leave a closed gate, not an unwired (convert-everything) one")
	assert.False(t, checker.HasLogsSubscriberOrMirror())
	assert.False(t, checker.MirrorsLogs())
	assert.False(t, checker.HasLogsSubscriber("klv1a"), "the closed gate answers no for a formerly subscribed address")
	assert.False(t, hub.HasLogsSubscriber("klv1a"), "deleteAll must clear the per-address index")
}

// TestDispatchLogEntry_MirrorOncePerEntryAndSharedPayload guards the fan-out cost: one
// entry relevant to several addresses must be marshalled once and mirrored once, while each
// subscribed address still receives its own envelope carrying the same payload.
func TestDispatchLogEntry_MirrorOncePerEntryAndSharedPayload(t *testing.T) {
	hub := NewHub("http://mirror.example", "", nil, Limits{MirrorLogs: true})
	c1, c2 := newTestClient(hub), newTestClient(hub)
	require.NoError(t, hub.HandleClientInsertion([]indexer.EventType{indexer.LOGS}, []string{"klv1deployer"}, c1))
	require.NoError(t, hub.HandleClientInsertion([]indexer.EventType{indexer.LOGS}, []string{"klv1newcontract"}, c2))

	entry := &data.Logs{
		ID:      "txhash1",
		Address: "klv1deployer",
		Events: []*data.Event{
			{Address: "klv1newcontract", Identifier: "init"},
			{Address: "klv1inner", Identifier: "call"},
		},
	}
	hub.dispatchLogEntry(indexer.LOGS, entry, func(o userOptions) bool { return o.acceptLogs })

	require.Len(t, hub.postQueue, 1, "three fan-out addresses must produce a single mirror post")
	mirrored := <-hub.postQueue
	assert.Equal(t, "klv1deployer", mirrored.Address, "the mirror copy is posted under entry.Address")

	got := map[string]*Send{}
	for _, c := range []*client{c1, c2} {
		s := awaitSend(t, c)
		got[s.Address] = s
	}
	require.Contains(t, got, "klv1deployer")
	require.Contains(t, got, "klv1newcontract")
	assert.JSONEq(t, string(mirrored.Data), string(got["klv1deployer"].Data))
	assert.JSONEq(t, string(mirrored.Data), string(got["klv1newcontract"].Data))
	assert.Equal(t, "txhash1", got["klv1newcontract"].Hash)
	assert.Empty(t, c1.out, "no delivery for the unsubscribed klv1inner address")
	assert.Empty(t, c2.out)
}

func dispatchLogsTo(hub *SocketHub, entry *data.Logs) {
	hub.dispatchLogEntry(indexer.LOGS, entry, func(o userOptions) bool { return o.acceptLogs })
}

// TestDispatchLogEntry_OneCopyPerClient pins the per-client de-dup: a client matching
// several of an entry's addresses gets one message, under the first matched address
// (entry.Address, then event order), deterministically.
func TestDispatchLogEntry_OneCopyPerClient(t *testing.T) {
	entry := &data.Logs{
		ID:      "txhash1",
		Address: "klv1entry",
		Events: []*data.Event{
			{Address: "klv1ev1", Identifier: "a"},
			{Address: "klv1ev2", Identifier: "b"},
			{Address: "klv1ev1", Identifier: "c"},
		},
	}
	subscribe := func(hub *SocketHub, addrs ...string) *client {
		c := newTestClient(hub)
		require.NoError(t, hub.HandleClientInsertion([]indexer.EventType{indexer.LOGS}, addrs, c))
		return c
	}

	for i := 0; i < 20; i++ {
		hub := NewHub("", "", nil)
		both := subscribe(hub, "klv1ev2", "klv1entry")
		twoEvents := subscribe(hub, "klv1ev2", "klv1ev1")
		other := subscribe(hub, "klv1ev2")
		dispatchLogsTo(hub, entry)

		assert.Equal(t, "klv1entry", awaitSend(t, both).Address)
		assert.Empty(t, both.out)
		assert.Equal(t, "klv1ev1", awaitSend(t, twoEvents).Address)
		assert.Empty(t, twoEvents.out)
		assert.Equal(t, "klv1ev2", awaitSend(t, other).Address)
		assert.Empty(t, other.out)
	}
}

func TestDispatchLogEntry_DifferentClientsDifferentAddresses(t *testing.T) {
	hub := NewHub("", "", nil)
	c1, c2 := newTestClient(hub), newTestClient(hub)
	require.NoError(t, hub.HandleClientInsertion([]indexer.EventType{indexer.LOGS}, []string{"klv1entry"}, c1))
	require.NoError(t, hub.HandleClientInsertion([]indexer.EventType{indexer.LOGS}, []string{"klv1ev1"}, c2))
	dispatchLogsTo(hub, &data.Logs{ID: "h", Address: "klv1entry", Events: []*data.Event{{Address: "klv1ev1"}}})

	assert.Equal(t, "klv1entry", awaitSend(t, c1).Address)
	assert.Equal(t, "klv1ev1", awaitSend(t, c2).Address)
	assert.Empty(t, c1.out)
	assert.Empty(t, c2.out)
}

func TestLogEntryAddresses_OrderedDeduped(t *testing.T) {
	entry := &data.Logs{Address: "e", Events: []*data.Event{nil, {Address: ""}, {Address: "b"}, {Address: "e"}, {Address: "a"}, {Address: "b"}}}
	assert.Equal(t, []string{"e", "b", "a"}, logEntryAddresses(entry))
}

// TestDispatchLogEntry_MirrorLogsOptIn pins the opt-in: a configured mirror receives LOGS
// only when Limits.MirrorLogs is set. Subscribers are served either way, and the same
// mirror still gets non-LOGS posts (positive control for the queue being live).
func TestDispatchLogEntry_MirrorLogsOptIn(t *testing.T) {
	acceptLogs := func(o userOptions) bool { return o.acceptLogs }
	entry := &data.Logs{ID: "txhash1", Address: "klv1contract", Events: []*data.Event{{Identifier: "transfer"}}}

	t.Run("off: no subscribers, nothing mirrored", func(t *testing.T) {
		hub := NewHub("http://mirror.example", "", nil)
		hub.dispatchLogEntry(indexer.LOGS, entry, acceptLogs)
		assert.Empty(t, hub.postQueue, "MirrorLogs=false must not post LOGS to the mirror")
		assert.False(t, hub.HasLogsSubscriberOrMirror())

		// Positive control: the mirror queue is live and still takes other event types.
		hub.asyncPost(&Send{Type: indexer.BLOCKS, Data: []byte(`{}`)})
		assert.Len(t, hub.postQueue, 1)
	})

	t.Run("off: subscriber still receives, nothing mirrored", func(t *testing.T) {
		hub := NewHub("http://mirror.example", "", nil)
		c := newTestClient(hub)
		require.NoError(t, hub.HandleClientInsertion([]indexer.EventType{indexer.LOGS}, []string{"klv1contract"}, c))
		hub.dispatchLogEntry(indexer.LOGS, entry, acceptLogs)
		assert.Empty(t, hub.postQueue)
		assert.Equal(t, "klv1contract", awaitSend(t, c).Address)
	})

	t.Run("on: no subscribers, mirrored once", func(t *testing.T) {
		hub := NewHub("http://mirror.example", "", nil, Limits{MirrorLogs: true})
		assert.True(t, hub.HasLogsSubscriberOrMirror())
		hub.dispatchLogEntry(indexer.LOGS, entry, acceptLogs)
		require.Len(t, hub.postQueue, 1)
		assert.Equal(t, indexer.LOGS, (<-hub.postQueue).Type)
	})

	t.Run("on without a mirror URL: nothing to post", func(t *testing.T) {
		hub := NewHub("", "", nil, Limits{MirrorLogs: true})
		assert.False(t, hub.HasLogsSubscriberOrMirror())
		hub.dispatchLogEntry(indexer.LOGS, entry, acceptLogs)
		assert.Nil(t, hub.postQueue)
	})
}

const (
	idxAddrA = "klv1idxa"
	idxAddrB = "klv1idxb"
	idxAddrC = "klv1idxc"
)

// assertLogsIndex checks the per-address LOGS index against the expected subscribed set,
// both through the lock-free HasLogsSubscriber and directly: the index keys are exactly the
// expected addresses, each per-address count is positive, and the counts sum to
// logsSubscriberCount, so the index and the global count cannot drift.
func assertLogsIndex(t *testing.T, hub *SocketHub, step string, want map[string]int64) {
	t.Helper()
	var total int64
	for addr, n := range want {
		total += n
		assert.True(t, hub.HasLogsSubscriber(addr), "%s: %s must have a LOGS subscriber", step, addr)
	}
	for _, addr := range []string{idxAddrA, idxAddrB, idxAddrC} {
		if _, ok := want[addr]; !ok {
			assert.False(t, hub.HasLogsSubscriber(addr), "%s: %s must have no LOGS subscriber", step, addr)
		}
	}
	got := map[string]int64{}
	hub.logsAddrs.Range(func(key, value any) bool {
		got[key.(string)] = value.(*atomic.Int64).Load()
		return true
	})
	assert.Equal(t, want, got, "%s: per-address index", step)
	assert.Equal(t, total, hub.logsSubscriberCount.Load(), "%s: index and count must agree", step)
}

// TestLogsSubscriberIndex_ConsistentWithCount drives the per-address LOGS index only
// through the real insertion/removal/disconnect/shutdown paths, with several addresses and
// two clients sharing one, so an address stays subscribed until its last LOGS client
// leaves and the index never drifts from logsSubscriberCount.
func TestLogsSubscriberIndex_ConsistentWithCount(t *testing.T) {
	original := indexer.GetLogsSubscriberChecker()
	t.Cleanup(func() { indexer.SetLogsSubscriberChecker(original) })

	hub := newTestHub(nil)
	c1 := newTestClient(hub)
	c2 := newTestClient(hub)
	logs := []indexer.EventType{indexer.LOGS}
	accounts := []indexer.EventType{indexer.ACCOUNTS}

	assertLogsIndex(t, hub, "empty hub", map[string]int64{})

	require.NoError(t, hub.HandleClientInsertion(logs, []string{idxAddrA, idxAddrB}, c1))
	assertLogsIndex(t, hub, "c1 LOGS on A,B", map[string]int64{idxAddrA: 1, idxAddrB: 1})

	require.NoError(t, hub.HandleClientInsertion(accounts, []string{idxAddrC}, c1))
	assertLogsIndex(t, hub, "c1 ACCOUNTS on C", map[string]int64{idxAddrA: 1, idxAddrB: 1})

	require.NoError(t, hub.HandleClientInsertion(logs, []string{idxAddrC}, c1))
	assertLogsIndex(t, hub, "c1 merges LOGS on C", map[string]int64{idxAddrA: 1, idxAddrB: 1, idxAddrC: 1})

	require.NoError(t, hub.HandleClientInsertion(logs, []string{idxAddrA, idxAddrA}, c1))
	assertLogsIndex(t, hub, "c1 re-subscribes A", map[string]int64{idxAddrA: 1, idxAddrB: 1, idxAddrC: 1})

	require.NoError(t, hub.HandleClientInsertion(logs, []string{idxAddrA}, c2))
	assertLogsIndex(t, hub, "c2 LOGS on A", map[string]int64{idxAddrA: 2, idxAddrB: 1, idxAddrC: 1})

	hub.HandleClientRemoval(logs, []string{idxAddrA}, c1)
	assertLogsIndex(t, hub, "c1 drops LOGS on A", map[string]int64{idxAddrA: 1, idxAddrB: 1, idxAddrC: 1})

	hub.HandleClientRemoval(logs, []string{idxAddrA}, c1)
	assertLogsIndex(t, hub, "c1 drops LOGS on A again", map[string]int64{idxAddrA: 1, idxAddrB: 1, idxAddrC: 1})

	hub.HandleClientRemoval(accounts, []string{idxAddrC}, c1)
	assertLogsIndex(t, hub, "c1 drops ACCOUNTS on C", map[string]int64{idxAddrA: 1, idxAddrB: 1, idxAddrC: 1})

	killClient(c1)
	hub.handleClientDelete(c1)
	assertLogsIndex(t, hub, "c1 disconnects", map[string]int64{idxAddrA: 1})

	hub.HandleClientRemoval(logs, []string{idxAddrA}, c2)
	assertLogsIndex(t, hub, "c2 drops LOGS on A", map[string]int64{})

	require.NoError(t, hub.HandleClientInsertion(logs, []string{idxAddrA, idxAddrB}, c2))
	assertLogsIndex(t, hub, "c2 LOGS on A,B", map[string]int64{idxAddrA: 1, idxAddrB: 1})

	killClient(c2)
	hub.deleteAll()
	assertLogsIndex(t, hub, "deleteAll", map[string]int64{})
}

// TestLogsSubscriberChecker_NeverBlocksOnHubMutex extends the HasLogsSubscriberOrMirror
// guard to every checker method the commit goroutine calls: all of them must answer while
// h.mu is held elsewhere. The positive control shows the held lock really blocks a reader
// that does take it, so the quick returns are not an artefact of an unheld lock.
func TestLogsSubscriberChecker_NeverBlocksOnHubMutex(t *testing.T) {
	hub := NewHub("http://mirror.example", "", nil, Limits{MirrorLogs: true})
	c := newTestClient(hub)
	require.NoError(t, hub.HandleClientInsertion([]indexer.EventType{indexer.LOGS}, []string{idxAddrA}, c))

	hub.mu.Lock()
	defer hub.mu.Unlock()

	var checker indexer.LogsSubscriberChecker = hub
	var global, mirror, subscribed, other bool
	assertReturnsQuickly(t, time.Second, "a LogsSubscriberChecker method blocked while h.mu was held elsewhere", func() {
		global = checker.HasLogsSubscriberOrMirror()
		mirror = checker.MirrorsLogs()
		subscribed = checker.HasLogsSubscriber(idxAddrA)
		other = checker.HasLogsSubscriber(idxAddrB)
	})
	assert.True(t, global)
	assert.True(t, mirror)
	assert.True(t, subscribed)
	assert.False(t, other)

	locked := make(chan struct{})
	go func() {
		hub.mu.RLock()
		defer hub.mu.RUnlock()
		close(locked)
	}()
	select {
	case <-locked:
		t.Fatal("positive control: a reader taking h.mu must block while it is held")
	case <-time.After(50 * time.Millisecond):
	}
}

// TestLogsSubscriberIndex_ConcurrentReadsDuringChurn runs the lock-free checker methods the
// block-commit goroutine calls against concurrent insertions, removals and disconnects, so
// -race catches an unsynchronised read, then checks the index ends consistent.
func TestLogsSubscriberIndex_ConcurrentReadsDuringChurn(t *testing.T) {
	original := indexer.GetLogsSubscriberChecker()
	t.Cleanup(func() { indexer.SetLogsSubscriberChecker(original) })

	hub := NewHub("http://mirror.example", "", nil, Limits{MirrorLogs: true})
	logs := []indexer.EventType{indexer.LOGS}
	addrs := []string{idxAddrA, idxAddrB, idxAddrC}

	stop := make(chan struct{})
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			select {
			case <-stop:
				return
			default:
			}
			hub.HasLogsSubscriberOrMirror()
			hub.MirrorsLogs()
			for _, a := range addrs {
				hub.HasLogsSubscriber(a)
			}
		}
	}()

	stable := newTestClient(hub)
	require.NoError(t, hub.HandleClientInsertion(logs, addrs, stable))
	for i := 0; i < 200; i++ {
		c := newTestClient(hub)
		require.NoError(t, hub.HandleClientInsertion(logs, addrs[:1+i%3], c))
		if i%2 == 0 {
			hub.HandleClientRemoval(logs, addrs[:1], c)
		}
		killClient(c)
		hub.handleClientDelete(c)
	}

	// Mid-flight state: only the stable client is left.
	assertLogsIndex(t, hub, "after churn", map[string]int64{idxAddrA: 1, idxAddrB: 1, idxAddrC: 1})

	close(stop)
	<-readerDone

	hub.HandleClientRemoval(logs, addrs, stable)
	assertLogsIndex(t, hub, "everything removed", map[string]int64{})
	assert.Zero(t, hub.logsSubscriberCount.Load())
}

// TestLogsGate_AddressesMatchHubDelivery runs a block through the real events processor with
// a real hub as its checker. The indexer's gate and the hub's fan-out each derive an entry's
// addresses on their own; if they drift apart, a subscriber silently stops receiving logs.
func TestLogsGate_AddressesMatchHubDelivery(t *testing.T) {
	converter := mock.NewPubkeyConverterMock(32)
	logAddr, eventAddr := []byte("deployer"), []byte("newcontract")

	for name, subscribed := range map[string][]byte{"log address": logAddr, "event-only address": eventAddr} {
		t.Run(name, func(t *testing.T) {
			originalChecker, originalUseQueue := indexer.GetLogsSubscriberChecker(), indexer.UseEventQueue
			t.Cleanup(func() {
				indexer.SetLogsSubscriberChecker(originalChecker)
				indexer.UseEventQueue = originalUseQueue
			})
			indexer.UseEventQueue = true

			env := startServerEnv(t, nil)
			indexer.SetLogsSubscriberChecker(env.hub)
			c := newTestClient(env.hub)
			t.Cleanup(func() { killClient(c) }) // before the env's: the client has no conn to close
			address := converter.Encode(subscribed)
			require.NoError(t, env.hub.HandleClientInsertion([]indexer.EventType{indexer.LOGS}, []string{address}, c))

			ep, err := indexer.NewEventsProcessor(indexer.ArgEventsProcessor{
				Marshalizer:              &mock.MarshalizerMock{},
				Hasher:                   &mock.HasherMock{},
				AddressPubkeyConverter:   converter,
				ValidatorPubkeyConverter: converter,
			})
			require.NoError(t, err)

			ep.SaveBlock(&indexerData.ArgsSaveBlockData{
				Header: &block.Block{Header: &block.BlockHeader{Nonce: 1, Timestamp: 100}},
				TransactionsPool: &indexerData.Pool{Logs: []*nodeData.LogData{{
					TxHash: "txHash1",
					LogHandler: &transaction.Log{
						Address: logAddr,
						Events:  []*transaction.Event{{Address: eventAddr, Identifier: []byte("init")}},
					},
				}}},
			})

			s := awaitSend(t, c)
			assert.Equal(t, indexer.LOGS, s.Type)
			assert.Equal(t, address, s.Address)
		})
	}
}
