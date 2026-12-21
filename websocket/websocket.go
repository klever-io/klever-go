package websocket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/klever-io/klever-go/cmd/operator/utils"

	logger "github.com/klever-io/klever-go-logger"
	"github.com/klever-io/klever-go/core"
	indexer "github.com/klever-io/klever-go/indexer"
	"github.com/klever-io/klever-go/indexer/data"
	"github.com/klever-io/klever-go/statusHandler"
	atomicPkg "github.com/klever-io/klever-go/tools/atomic"
	"github.com/klever-io/klever-go/tools/check"
)

var log = logger.GetOrCreate("websocket")

const (
	errInvalidParams    = "invalid params: "
	errInvalidSubType   = "invalid subscription type: "
	errFacadeUnavail    = "query not supported: facade unavailable"
	errUnknownMethod    = "unknown method: "
	errMissingHash      = "missing required param: hash"
	errMissingNonceHash = "must provide nonce or hash"
	errTxNotFound       = "transaction not found"
	errBlockNotFound    = "block not found"
	// errInternal is the opaque answer for a panicked request. The value stays in the log (KLC-2596).
	errInternal = "internal error"

	// Client goroutines with their own log budget. See panicWarner.
	opLoopIn              = "ws.loopIn"
	opLoopOut             = "ws.loopOut"
	opHandleClientRequest = "ws.HandleClientRequest"
	opDynamicSubscribe    = "ws.dynamicSubscribe"

	postQueueDropLogIntervalSeconds = 10
	// subscribedAddressesGaugePeriod is how often StartServer exports MetricWSSubscribedAddresses.
	subscribedAddressesGaugePeriod = time.Second

	// peerFailLogOp labels the shutdown summaries for the peer-driven failure budgets.
	peerFailLogOp = "ws.peerFailures"

	// logCtxEventReceive labels the log lines emitted while handling a received event.
	logCtxEventReceive = "ws.EventReceive"

	// postMirrorLogOp labels every line about the HTTP mirror: queue drops, shutdown, and
	// post failures.
	postMirrorLogOp = "ws.EventReceive.postWSConnection"
)

var (
	// ErrClientClosed is returned by HandleClientInsertion when the client's connection is
	// already being torn down. Classify it with errors.Is, not by string equality.
	ErrClientClosed = errors.New("client connection is closed")
	// ErrHubClosed is returned by HandleClientInsertion once the hub has shut down.
	ErrHubClosed = errors.New("websocket hub is shutting down")
	// ErrPerIPAddressBudgetExhausted rejects a subscribe that would exceed the source IP's budget.
	ErrPerIPAddressBudgetExhausted = errors.New("address subscription budget reached")
	// ErrGlobalAddressBudgetExhausted rejects a subscribe that would exceed the node-wide budget.
	// Both share one peer-facing text so a peer learns neither the cap nor which budget is full.
	ErrGlobalAddressBudgetExhausted = errors.New("address subscription budget reached")
	// errPrefix48BudgetExhausted is the IPv6 /48 tier's refusal; peers see the per-IP error.
	errPrefix48BudgetExhausted = fmt.Errorf("%w", ErrPerIPAddressBudgetExhausted)
	// ErrSubscribeRateLimited is the reply to a subscribe/unsubscribe frame over the connection's rate.
	ErrSubscribeRateLimited = errors.New("subscribe rate limit exceeded")
)

// PeerDrivenLogWindow is the window behind every peer-driven warning: one line per window,
// carrying the count of what was folded into it. Shared with the /log routes, which have the
// same class of event and no hub of their own.
const PeerDrivenLogWindow = postQueueDropLogIntervalSeconds * time.Second

// clientAddrsRebuildFloor is the peak below which a drained client index is not rebuilt, nor
// its peak tracked. It stays small so the capacity a drained index keeps stays under the budgets.
const clientAddrsRebuildFloor = 8

// addrSubRebuildFloor is the same for one address's subscriber map. It stays small because the
// number of such maps is bounded only by live pairs, not by connections.
const addrSubRebuildFloor = 8

// dropWarner rate-limits a recurring warning behind a fixed window: every occurrence
// calls fire(), which folds the count since the last log into one summary line at most
// once per window instead of logging every single occurrence. Deliberately a per-instance
// value (unlike indexer.trySendEvent's package-global rate-limit vars, which use the same
// pattern but are intentionally left alone — see PR discussion) so two independent
// warning sources on the same hub (queue-full drops vs. post failures) can't share, or
// reset, each other's windows.
type dropWarner struct {
	count      atomicPkg.Counter
	lastLogged int64 // unix seconds; accessed only via sync/atomic
	windowSecs int64
}

// DropWarner is dropWarner for callers outside this package — the /log routes on the node and
// the seednode, and the log sender — which have the same class of peer-driven event and no hub
// of their own. It wraps rather than exports dropWarner so the hub's own call sites stay
// exactly as #68 left them.
type DropWarner struct {
	w dropWarner
}

// NewDropWarner builds a warner for callers outside this package. The zero value of the
// underlying warner is not a rate limiter — a zero window lets every occurrence through — so
// the window is taken explicitly and a non-positive one is clamped to a second rather than
// silently disabling it.
func NewDropWarner(window time.Duration) *DropWarner {
	secs := int64(window / time.Second)
	if secs < 1 {
		secs = 1
	}

	return &DropWarner{w: dropWarner{windowSecs: secs}}
}

// Fire records one occurrence and reports (count, true) with the number folded into the window
// at most once per window; otherwise (0, false). See dropWarner.fire. A nil warner budgets
// nothing: it reports every occurrence on its own, so a nil *DropWarner held as a
// panicguard.Budget still logs every panic instead of panicking inside the recover.
func (d *DropWarner) Fire() (int64, bool) {
	if d == nil {
		return 1, true
	}

	return d.w.fire()
}

// Flush reports any occurrences still pending in the current window. See dropWarner.flush.
// A nil warner never holds any.
func (d *DropWarner) Flush() (int64, bool) {
	if d == nil {
		return 0, false
	}

	return d.w.flush()
}

// fire records one occurrence and reports (count, true) with the number of occurrences
// folded into the window (including this one) at most once per windowSecs; otherwise
// reports (0, false).
func (w *dropWarner) fire() (int64, bool) {
	w.count.Increment()
	now := time.Now().Unix()
	last := atomic.LoadInt64(&w.lastLogged)
	if now-last < w.windowSecs {
		return 0, false
	}
	if !atomic.CompareAndSwapInt64(&w.lastLogged, last, now) {
		return 0, false
	}
	return w.count.Reset(), true
}

// flush reports any occurrences still pending in the current window (count > 0) — used
// on worker shutdown so a burst that never reaches another occurrence to trigger the next
// window doesn't sit unreported, or get misattributed to some unrelated later window.
func (w *dropWarner) flush() (int64, bool) {
	count := w.count.Reset()
	return count, count > 0
}

type userOptions struct {
	acceptAccount     bool
	acceptTransaction bool
	acceptLogs        bool
}

type SocketHub struct {
	mu                      sync.RWMutex
	postConnectionURL       string
	postConnectionAPIKey    string
	facade                  WSFacade
	blockSubscription       map[*client]struct{}
	transactionSubscription map[*client]struct{}
	addressSubscription     map[string]map[*client]userOptions
	// clientAddrs indexes addressSubscription by client: addr is in clientAddrs[c] iff c is
	// in addressSubscription[addr]. Teardown walks it instead of the whole address map.
	clientAddrs map[*client]map[string]struct{}
	// clientAddrPeak is the largest len(clientAddrs[c]) since that set was last built: Go maps
	// never shrink, so removeClientFromAddress rebuilds a set that drained below a quarter of it.
	// Only peaks at or above clientAddrsRebuildFloor are recorded; smaller ones are never read.
	clientAddrPeak map[*client]int
	// addrSubPeak is the same high-water mark for each addressSubscription[addr].
	addrSubPeak map[string]int
	// ipAddresses, prefix48Addresses and totalAddresses count the same pairs as clientAddrs,
	// keyed by client.ipKey, by client.prefix48Key (IPv6 only) and node-wide.
	ipAddresses       map[string]int
	prefix48Addresses map[string]int
	totalAddresses    int
	// totalAddressesGauge mirrors totalAddresses for StartServer's ticker: the status facade
	// writes from a new goroutine per call, so publishing per event could land out of order.
	totalAddressesGauge atomic.Int64
	gaugePeriod         time.Duration
	limits              resolvedLimits
	// clients is every client the hub has accepted, so deleteAll can close all of them.
	// The subscription maps alone are not enough: an address-scoped subscribe with an
	// empty address list (or an unsubscribe that empties the last one) leaves a live
	// client in none of them, and shutdown would then never close its socket.
	clients map[*client]struct{}
	// closed is set by deleteAll (under mu) once StartServer's shutdown has torn the hub
	// down. A client created but not yet inserted is in no map and in no clients entry, so
	// deleteAll cannot reach it; without this flag its insertion would register into a dead
	// hub, and its map entries, goroutines and connection-limiter slot would outlive
	// shutdown for as long as the peer holds the socket.
	closed bool
	// logsSubscriberCount is the number of (address, client) entries currently accepting
	// LOGS, maintained incrementally alongside addressSubscription (and, per address, in
	// logsAddrs) by addLogsSubscriber/removeLogsSubscriber. Mutated only while mu
	// (Lock) is already held for the surrounding map edit, but read lock-free via Load() —
	// HasLogsSubscriberOrMirror runs synchronously on the block-commit goroutine for every
	// block with logs, so it must never be able to block on mu: a burst of client
	// disconnects holds mu (Lock) across a socket close and a map scan, and RWMutex's
	// fairness would park a new RLock behind that queue.
	logsSubscriberCount atomic.Int64
	// logsAddrs is the per-address side of logsSubscriberCount: address (bech32, as
	// subscribed) -> *atomic.Int64 counting the clients that accept LOGS for it. A key
	// exists only while its count is above zero. Same discipline as the count: written only
	// under mu, through addLogsSubscriber/removeLogsSubscriber so the two never drift, and
	// read lock-free by HasLogsSubscriber on the block-commit goroutine.
	logsAddrs sync.Map
	// postQueue feeds the bounded postWSConnection worker pool; nil when the mirror is
	// disabled (no URL configured — see NewHub), so asyncPost is a no-op and never
	// allocates a goroutine or channel slot for a feature nobody turned on.
	postQueue chan *Send
	// postWorkersWG tracks live post workers so StartServer's shutdown can wait for them
	// to actually exit rather than returning while one is still mid-request.
	postWorkersWG sync.WaitGroup
	// queueDropWarn/postFailWarn are per-hub (not package-global) rate-limited warning
	// state for, respectively, the mirror queue being full and a post to the mirror
	// failing — kept separate so a burst of one kind can't reset or share the other's
	// window.
	queueDropWarn dropWarner
	postFailWarn  dropWarner
	rejectWarn    dropWarner
	// One budget per peer-driven failure source; see logPeerDrivenFailure for why they
	// are not shared.
	upgradeFailWarn   dropWarner
	handshakeFailWarn dropWarner
	readFailWarn      dropWarner
	sendDropWarn      dropWarner
	writeFailWarn     dropWarner
	queryFailWarn     dropWarner
	// One stack budget per barrier, so a flood on one path cannot spend another's.
	// These bound the stack only; the panic line is always logged.
	loopInPanicWarn  dropWarner
	loopOutPanicWarn dropWarner
	requestPanicWarn dropWarner
	otherPanicWarn   dropWarner
	// appStatusHandler exports the mirror's cumulative drop/failure counts (see
	// MetricWSMirrorQueueDroppedTotal/MetricWSMirrorPostFailuresTotal) and the watched-pair
	// gauge (MetricWSSubscribedAddresses) alongside the
	// rate-limited WARN logs above — the log is a periodic sample, this is the exact
	// total. Defaults to a no-op handler (see NewHub) so it's always safe to call without
	// a nil check; SetAppStatusHandler swaps in a real one.
	appStatusHandler core.AppStatusHandler
}

// SetAppStatusHandler wires ash in to receive the mirror's drop/failure counters. Safe to
// call with a nil ash (no-op, keeps the current handler) so a caller can pass through
// whatever it has without its own nil check.
func (h *SocketHub) SetAppStatusHandler(ash core.AppStatusHandler) {
	if check.IfNil(ash) {
		return
	}
	h.appStatusHandler = ash
}

func NewHub(postConnectionURL, postConnectionAPIKey string, facade WSFacade, limits ...Limits) *SocketHub {
	var l Limits
	if len(limits) > 0 {
		l = limits[0]
	}
	resolved := l.resolve()

	// The mirror requires a URL: an API key with no URL can never succeed (every request
	// fails inside the HTTP client with "no Host in request URL"), so treating URL as the
	// single source of truth for whether the mirror is enabled means postWSConnection's
	// own now-removed URL/key check could never disagree with it.
	var postQueue chan *Send
	if postConnectionURL != "" {
		postQueue = make(chan *Send, resolved.postQueueSize)
	} else if postConnectionAPIKey != "" {
		log.Warn("ws.NewHub", "msg", "postConnectionAPIKey set without postConnectionURL; mirror stays disabled")
	}
	warnMirrorLogsWithoutURL(l.MirrorLogs, postConnectionURL)

	return &SocketHub{
		clients:                 make(map[*client]struct{}),
		addressSubscription:     make(map[string]map[*client]userOptions),
		clientAddrs:             make(map[*client]map[string]struct{}),
		clientAddrPeak:          make(map[*client]int),
		addrSubPeak:             make(map[string]int),
		ipAddresses:             make(map[string]int),
		prefix48Addresses:       make(map[string]int),
		blockSubscription:       make(map[*client]struct{}),
		transactionSubscription: make(map[*client]struct{}),
		postConnectionURL:       postConnectionURL,
		postConnectionAPIKey:    postConnectionAPIKey,
		facade:                  facade,
		limits:                  resolved,
		postQueue:               postQueue,
		queueDropWarn:           dropWarner{windowSecs: postQueueDropLogIntervalSeconds},
		postFailWarn:            dropWarner{windowSecs: postQueueDropLogIntervalSeconds},
		rejectWarn:              dropWarner{windowSecs: postQueueDropLogIntervalSeconds},
		upgradeFailWarn:         dropWarner{windowSecs: postQueueDropLogIntervalSeconds},
		handshakeFailWarn:       dropWarner{windowSecs: postQueueDropLogIntervalSeconds},
		readFailWarn:            dropWarner{windowSecs: postQueueDropLogIntervalSeconds},
		sendDropWarn:            dropWarner{windowSecs: postQueueDropLogIntervalSeconds},
		writeFailWarn:           dropWarner{windowSecs: postQueueDropLogIntervalSeconds},
		queryFailWarn:           dropWarner{windowSecs: postQueueDropLogIntervalSeconds},
		loopInPanicWarn:         dropWarner{windowSecs: postQueueDropLogIntervalSeconds},
		loopOutPanicWarn:        dropWarner{windowSecs: postQueueDropLogIntervalSeconds},
		requestPanicWarn:        dropWarner{windowSecs: postQueueDropLogIntervalSeconds},
		otherPanicWarn:          dropWarner{windowSecs: postQueueDropLogIntervalSeconds},
		appStatusHandler:        statusHandler.NewNilStatusHandler(),
		gaugePeriod:             subscribedAddressesGaugePeriod,
	}
}

// MaxMessageSize returns the inbound WebSocket frame read limit (bytes).
func (h *SocketHub) MaxMessageSize() int64 {
	return h.limits.maxMessageSize
}

// MaxAddressesPerSubscribe returns the per-call address cap for a subscribe request.
func (h *SocketHub) MaxAddressesPerSubscribe() int {
	return h.limits.maxAddressesPerSubscribe
}

// asyncPost hands parsed to the bounded post-mirror worker pool. It is a pure no-op when
// the mirror isn't configured, and drops (with a rate-limited warning) rather than block
// or grow without bound when postWorkerCount workers are all busy with a slow endpoint.
func (h *SocketHub) asyncPost(parsed *Send) {
	if h.postQueue == nil {
		return
	}
	select {
	case h.postQueue <- parsed:
	default:
		h.appStatusHandler.Increment(core.MetricWSMirrorQueueDroppedTotal)
		if count, ok := h.queueDropWarn.fire(); ok {
			log.Warn(postMirrorLogOp, "msg", "mirror queue full, dropping events", "droppedCount", count)
		}
	}
}

// startPostWorkers runs postWorkerCount goroutines draining postQueue until ctx is done.
// No-op when the mirror is disabled (postQueue == nil). Each worker is tracked in
// postWorkersWG so StartServer's shutdown can wait for them to actually exit — ctx is
// threaded into the HTTP call itself (via postWSConnection) so an in-flight request is
// aborted promptly on cancellation instead of running out its full timeout.
func (h *SocketHub) startPostWorkers(ctx context.Context) {
	if h.postQueue == nil {
		return
	}
	for i := 0; i < h.limits.postWorkers; i++ {
		h.postWorkersWG.Add(1)
		go func() {
			defer h.postWorkersWG.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case parsed := <-h.postQueue:
					// select has no case priority: ctx.Done() and postQueue can both be
					// ready at once, so a cancelled shutdown can still dequeue one more
					// item. Check ctx.Err() before posting instead of starting (and
					// immediately failing) a doomed request.
					if ctx.Err() != nil {
						log.Warn(postMirrorLogOp, "msg", "shutdown: abandoning mirror queue", "pending", len(h.postQueue)+1)
						return
					}
					if err := h.postWSConnection(ctx, parsed); err != nil {
						h.appStatusHandler.Increment(core.MetricWSMirrorPostFailuresTotal)
						if count, ok := h.postFailWarn.fire(); ok {
							log.Warn(postMirrorLogOp, append([]interface{}{"msg", "failed to post to mirror", "failedCount", count}, mirrorFailureFields(err)...)...)
						}
					}
				}
			}
		}()
	}
}

// subscribersFor snapshots the clients currently watching address whose userOptions
// filterFn accepts, under one read lock.
func (h *SocketHub) subscribersFor(address string, filterFn func(userOptions) bool) []*client {
	h.mu.RLock()
	defer h.mu.RUnlock()
	clients := h.addressSubscription[address]
	snapshot := make([]*client, 0, len(clients))
	for c, opts := range clients {
		if filterFn(opts) {
			snapshot = append(snapshot, c)
		}
	}
	return snapshot
}

// dispatchToAddress marshals message for evType/address/hash and sends it to every client
// currently watching address whose userOptions filterFn accepts, skipping the
// marshal/mirror-post cost entirely when nobody would receive it (no matching subscriber
// and no mirror configured). One lock/lookup snapshots the matching clients; shared by
// every address-scoped event handler (ACCOUNTS, tx sender/receipts) so the
// "is anybody listening" gate isn't special-cased to one event type.
func (h *SocketHub) dispatchToAddress(evType indexer.EventType, address, hash string, message interface{}, filterFn func(userOptions) bool) {
	snapshot := h.subscribersFor(address, filterFn)
	if len(snapshot) == 0 && h.postQueue == nil {
		return
	}

	parsed := h.marshalAndPost(evType, address, hash, message)
	if parsed == nil {
		return
	}
	for _, c := range snapshot {
		if c.IsAlive() {
			c.send(parsed)
		}
	}
}

// mirrorsLogs reports whether LOGS entries are posted to the mirror: a mirror endpoint is
// configured (postQueue != nil) and the operator opted in (Limits.MirrorLogs). Both are
// fixed at construction and never mutated, so it needs no lock.
func (h *SocketHub) mirrorsLogs() bool {
	return h.postQueue != nil && h.limits.mirrorLogs
}

// The hub is the indexer's LogsSubscriberChecker: wired through
// indexer.SetLogsSubscriberChecker (see network/api/api.go and StartServer) so the
// block-commit goroutine can skip the log-conversion cost for a block nobody would receive.
// Every method is lock-free (atomics and the logsAddrs sync.Map, never mu).
var _ indexer.LogsSubscriberChecker = (*SocketHub)(nil)

// HasLogsSubscriberOrMirror is the checker's global pre-check: whether a LOGS event could
// be delivered anywhere at all — the mirror receives LOGS (a mirror endpoint is configured
// and Limits.MirrorLogs is on; a mirror alone is not enough), or at least one client
// currently watches some address with LOGS accepted. When it is true and the mirror does
// not take LOGS, the indexer then asks HasLogsSubscriber for the block's own addresses.
func (h *SocketHub) HasLogsSubscriberOrMirror() bool {
	return h.mirrorsLogs() || h.logsSubscriberCount.Load() > 0
}

// MirrorsLogs reports whether every LOGS entry is posted to the mirror, so the commit
// goroutine converts a block's logs without checking its addresses. Lock-free; see
// mirrorsLogs.
func (h *SocketHub) MirrorsLogs() bool {
	return h.mirrorsLogs()
}

// HasLogsSubscriber reports whether at least one client accepts LOGS for address (a bech32
// string, as subscribed and as dispatchLogEntry fans out). Lock-free: reads logsAddrs.
func (h *SocketHub) HasLogsSubscriber(address string) bool {
	n, ok := h.logsAddrs.Load(address)
	return ok && n.(*atomic.Int64).Load() > 0
}

// addLogsSubscriber records one more (address, client) pair accepting LOGS, in both
// logsSubscriberCount and logsAddrs. The caller must hold h.mu.
func (h *SocketHub) addLogsSubscriber(address string) {
	h.logsSubscriberCount.Add(1)
	if n, ok := h.logsAddrs.Load(address); ok {
		n.(*atomic.Int64).Add(1)
		return
	}
	n := new(atomic.Int64)
	n.Store(1)
	h.logsAddrs.Store(address, n)
}

// removeLogsSubscriber undoes one addLogsSubscriber for address, dropping its index entry
// when the last LOGS client leaves. An address with no entry was never counted, so it
// changes nothing rather than driving the count negative. The caller must hold h.mu.
func (h *SocketHub) removeLogsSubscriber(address string) {
	v, ok := h.logsAddrs.Load(address)
	if !ok {
		return
	}
	h.logsSubscriberCount.Add(-1)
	if v.(*atomic.Int64).Add(-1) <= 0 {
		h.logsAddrs.Delete(address)
	}
}

func (h *SocketHub) broadcastToSubscription(parsed *Send, subscription map[*client]struct{}) {
	h.mu.RLock()
	snapshot := make([]*client, 0, len(subscription))
	for c := range subscription {
		snapshot = append(snapshot, c)
	}
	h.mu.RUnlock()

	for _, c := range snapshot {
		if c.IsAlive() {
			c.send(parsed)
		}
	}
}

func (h *SocketHub) marshalAndPost(evType indexer.EventType, address, hash string, message interface{}) *Send {
	parsed, err := marshalMessage(evType, address, hash, message)
	if err != nil {
		log.Error(logCtxEventReceive, "cannot marshal message", err.Error())
		return nil
	}
	h.asyncPost(parsed)
	return parsed
}

func (h *SocketHub) StartServer(ctx context.Context) {
	// deleteAll sets closed on shutdown and nothing else clears it, so a hub whose context
	// was cancelled would reject every insertion forever. Clear it here rather than leaving
	// the type single-use — the drop-warner flush below already reasons about hub reuse.
	//
	// This makes a hub restartable after a previous StartServer has RETURNED, not while one
	// is still running. Overlapping calls are still wrong and always were: cancel A, start B
	// before A reaches its teardown, and A's deleteAll then closes B's clients and leaves
	// closed set under a running B — and A's postWorkersWG.Wait() can block on B's workers.
	// Serialising starts is the caller's contract; no production caller overlaps them
	// (network/api/api.go builds a fresh hub per registration).
	h.mu.Lock()
	h.closed = false
	h.mu.Unlock()

	// Wired here rather than at construction (network/api/api.go) so the global tracks
	// this hub only while it is actually running — deleteAll clears it again on shutdown,
	// so a later block never consults a stopped hub's stale subscriber state, and a
	// restarted hub (see the reuse note above) re-wires itself rather than staying unwired.
	indexer.SetLogsSubscriberChecker(h)

	h.startPostWorkers(ctx)
	gaugeTicker := time.NewTicker(h.gaugePeriod)
	defer gaugeTicker.Stop()
	h.emitTotalAddresses()
	for {
		select {
		case <-gaugeTicker.C:
			h.emitTotalAddresses()
		case <-ctx.Done():
			log.Info("delete all client and close gracefully")
			h.deleteAll()
			h.emitTotalAddresses()
			h.postWorkersWG.Wait()
			// A burst that never reaches another occurrence to trigger fire()'s next
			// window would otherwise sit unreported in the counter — possibly forever, if
			// the hub shuts down before the next log fires — or get misattributed to some
			// unrelated later window on hub reuse. Flush both here, once, after every
			// worker has actually exited.
			if count, ok := h.queueDropWarn.flush(); ok {
				log.Warn(postMirrorLogOp, "msg", "mirror queue full, dropping events (final)", "droppedCount", count)
			}
			if count, ok := h.postFailWarn.flush(); ok {
				log.Warn(postMirrorLogOp, "msg", "failed to post to mirror (final)", "failedCount", count)
			}
			// Same reasoning for the peer-driven budgets: without this, the tail of a burst
			// that stops before the next window opens is never reported at all.
			//
			// Best effort, not exhaustive: deleteAll closes clients but does not join their
			// reader, writer and request goroutines, so an occurrence that lands after this
			// point — a query still inside the facade, say — is counted into a window that
			// nothing will report. Joining them would need a lifecycle these types do not
			// have today.
			for _, final := range []struct {
				warner *dropWarner
				msg    string
			}{
				{&h.upgradeFailWarn, "websocket upgrades failed (final)"},
				{&h.handshakeFailWarn, "subscribe handshakes failed (final)"},
				{&h.readFailWarn, "connection reads failed without a close frame (final)"},
				{&h.sendDropWarn, "responses dropped on full client buffers (final)"},
				{&h.writeFailWarn, "connection writes failed (final)"},
				{&h.queryFailWarn, "client queries failed (final)"},
				{&h.rejectWarn, "subscription inserts rejected at a cap (final)"},
				{&h.loopInPanicWarn, "reader-loop panics omitted (final)"},
				{&h.loopOutPanicWarn, "writer-loop panics omitted (final)"},
				{&h.requestPanicWarn, "client-request panics omitted (final)"},
				{&h.otherPanicWarn, "other client panics omitted (final)"},
			} {
				if count, ok := final.warner.flush(); ok {
					log.Warn(peerFailLogOp, "msg", final.msg, "count", count)
				}
			}
			return
		case event := <-indexer.EventQueue:
			h.mu.RLock()
			blockCount, txCount := len(h.blockSubscription), len(h.transactionSubscription)
			h.mu.RUnlock()
			log.Debug("ws.EventReceived", "type", string(event.EvType), "blockSubs", blockCount, "txSubs", txCount)
			switch event.EvType {
			case indexer.ACCOUNTS:
				h.handleAccountsEvent(event)
			case indexer.USER_TRANSACTIONS:
				h.handleUserTransactionEvent(event)
			case indexer.LOGS:
				h.handleLogsEvent(event)
			case indexer.TRANSACTIONS:
				h.handleBroadcastEvent(event, h.transactionSubscription)
			default:
				h.handleBroadcastEvent(event, h.blockSubscription)
			}
		}
	}
}

func (h *SocketHub) handleAccountsEvent(event indexer.Event) {
	accounts := event.Message.(map[string]*data.AccountInfo)
	acceptAccount := func(opts userOptions) bool { return opts.acceptAccount }
	for account, info := range accounts {
		h.dispatchToAddress(event.EvType, account, "", info, acceptAccount)
	}
}

func (h *SocketHub) handleLogsEvent(event indexer.Event) {
	logs, ok := event.Message.([]*data.Logs)
	if !ok {
		log.Error(logCtxEventReceive, "err", "cannot convert message to []*data.Logs")
		return
	}
	acceptLogs := func(opts userOptions) bool { return opts.acceptLogs }
	for _, entry := range logs {
		if entry == nil || entry.Address == "" {
			continue
		}
		h.dispatchLogEntry(event.EvType, entry, acceptLogs)
	}
}

// dispatchLogEntry fans one log entry out to every subscriber of any address it is
// relevant to (see logEntryAddresses). Each client receives the entry at most once, under the
// first matched address in that order (entry.Address wins when the client watches it). The
// entry is marshalled once and the same bytes are shared by every per-address envelope, so K
// fan-out addresses cost K cheap envelope allocations rather than K full json.Marshal passes
// on the hub goroutine. The mirror, only when configured and opted in to LOGS
// (Limits.MirrorLogs), gets exactly one POST per entry (under entry.Address): it is a
// firehose copy of the entry, not a per-subscriber delivery, so extra copies differing only
// in the envelope address would just crowd the bounded postQueue.
//
// entry.ID is the hex-encoded hash of the transaction that produced this log (already
// computed for the Elasticsearch-facing shape), reused as the envelope hash so a subscriber
// can correlate a log back to its transaction.
func (h *SocketHub) dispatchLogEntry(evType indexer.EventType, entry *data.Logs, acceptLogs func(userOptions) bool) {
	targets := h.logTargets(entry, acceptLogs)
	mirror := h.mirrorsLogs()
	if len(targets) == 0 && !mirror {
		return
	}

	raw, err := json.Marshal(entry)
	if err != nil {
		log.Error(logCtxEventReceive, "cannot marshal message", err.Error())
		return
	}

	if mirror {
		h.asyncPost(&Send{Type: evType, Address: entry.Address, Hash: entry.ID, Data: raw})
	}
	for _, t := range targets {
		parsed := &Send{Type: evType, Address: t.address, Hash: entry.ID, Data: raw}
		for _, c := range t.clients {
			if c.IsAlive() {
				c.send(parsed)
			}
		}
	}
}

// logTarget is one envelope address and the clients that receive the entry under it.
type logTarget struct {
	address string
	clients []*client
}

// logTargets groups the subscribers of entry's addresses, in logEntryAddresses order, giving
// each client only under the first address it matched.
func (h *SocketHub) logTargets(entry *data.Logs, acceptLogs func(userOptions) bool) []logTarget {
	var targets []logTarget
	delivered := map[*client]struct{}{}
	for _, address := range logEntryAddresses(entry) {
		var fresh []*client
		for _, c := range h.subscribersFor(address, acceptLogs) {
			if _, done := delivered[c]; done {
				continue
			}
			delivered[c] = struct{}{}
			fresh = append(fresh, c)
		}
		if len(fresh) > 0 {
			targets = append(targets, logTarget{address: address, clients: fresh})
		}
	}
	return targets
}

// logEntryAddresses returns the ordered, de-duplicated addresses a log entry is relevant to
// (entry.Address first, then each non-empty event address in event order):
// entry.Address (for a deploy tx this is the deployer — see getLogAddressByTx in
// core/process/transactionLog — for any other tx, the invoked contract) plus each
// individual event's own Address. A deploy tx's init events carry the new contract's own
// address, which entry.Address alone never does, so a subscriber to the just-deployed
// contract would otherwise never see its own deploy/init events; the same gap applied to
// any nested cross-contract call's inner contract (see websocket/README.md's former "Known
// Limitations" entry on this, now resolved by delivering under both addresses).
//
// An entry can be relevant to up to 1+len(entry.Events) distinct addresses, but
// dispatchLogEntry sends each client at most one copy, under the first address in this
// order that the client watches; the entry is marshalled once and mirrored once regardless.
// Deliberately uncapped: an event.Address is not chosen freely by the tx sender — it is the
// contract that wrote the log (runtime.GetContextAddress()), or, for node-generated system
// logs, a wallet fixed by the protocol (a KDA transfer's caller, the sender of an internal
// VM error, the original sender of deploy return data). Distinct addresses in one entry
// therefore cost the tx real gas to produce, same as the event count itself already does —
// not a free amplification lever under current gas economics. Revisit if that ever changes
// (e.g. a gas-schedule change cheapening cross-contract calls or logging).
func logEntryAddresses(entry *data.Logs) []string {
	addresses := []string{entry.Address}
	seen := map[string]struct{}{entry.Address: {}}
	for _, evt := range entry.Events {
		if evt == nil || evt.Address == "" {
			continue
		}
		if _, dup := seen[evt.Address]; dup {
			continue
		}
		seen[evt.Address] = struct{}{}
		addresses = append(addresses, evt.Address)
	}
	return addresses
}

func (h *SocketHub) handleUserTransactionEvent(event indexer.Event) {
	transactions := event.Message.([]*data.Transaction)
	acceptTx := func(opts userOptions) bool { return opts.acceptTransaction }
	for _, tx := range transactions {
		var wg sync.WaitGroup
		wg.Add(3)
		go h.notifyTxSender(&wg, event.EvType, tx, acceptTx)
		go h.notifyTxReceipts(&wg, event.EvType, tx, acceptTx)
		go h.postTxHash(&wg, event.EvType, tx)
		wg.Wait()
	}
}

func (h *SocketHub) notifyTxSender(wg *sync.WaitGroup, evType indexer.EventType, tx *data.Transaction, acceptTx func(userOptions) bool) {
	defer wg.Done()
	h.dispatchToAddress(evType, tx.Sender, "", tx, acceptTx)
}

func (h *SocketHub) notifyTxReceipts(wg *sync.WaitGroup, evType indexer.EventType, tx *data.Transaction, acceptTx func(userOptions) bool) {
	defer wg.Done()
	for _, receipts := range tx.Receipts {
		to := receipts["to"]
		if to == nil {
			continue
		}
		address, ok := to.(string)
		if !ok {
			continue
		}
		h.dispatchToAddress(evType, address, "", tx, acceptTx)
	}
}

func (h *SocketHub) postTxHash(wg *sync.WaitGroup, evType indexer.EventType, tx *data.Transaction) {
	defer wg.Done()
	h.marshalAndPost(evType, "", tx.Hash, tx)
}

func (h *SocketHub) handleBroadcastEvent(event indexer.Event, subscription map[*client]struct{}) {
	parsed := h.marshalAndPost(event.EvType, "", "", event.Message)
	if parsed == nil {
		return
	}
	h.broadcastToSubscription(parsed, subscription)
}

// postWSConnection is only ever invoked from startPostWorkers's dequeue loop, which only
// runs at all when postQueue != nil — and NewHub only allocates postQueue when
// postConnectionURL is set — so postConnectionURL is guaranteed non-empty here; no local
// empty-config guard needed (the direct-call tests exercise that invariant instead, see
// TestNewHub_PostQueueAllocatedOnlyWhenConfigured).
func (h *SocketHub) postWSConnection(ctx context.Context, message *Send) error {
	b, err := json.Marshal(message)
	if err != nil {
		return err
	}

	return utils.PostURLWithContext(ctx, h.postConnectionURL, string(b), []string{"x-api-key", h.postConnectionAPIKey}, nil)
}

type Send struct {
	Type    indexer.EventType `json:"type"`
	Address string            `json:"address"`
	Hash    string            `json:"hash"`
	Data    json.RawMessage   `json:"data"`
}

func marshalMessage(evType indexer.EventType, address string, hash string, message interface{}) (*Send, error) {
	var messageBytes []byte
	if evType == indexer.BLOCKS {
		m, ok := message.([]byte)
		if !ok {
			err := errors.New("failed to convert block")
			log.Error("ws.Send", "err", err.Error())
			return nil, err
		}
		messageBytes = m
	} else {
		m, err := json.Marshal(&message)
		if err != nil {
			log.Error("ws.Send", "err", err.Error())
			return nil, err
		}
		messageBytes = m
	}

	return &Send{
		Type:    evType,
		Address: address,
		Hash:    hash,
		Data:    messageBytes,
	}, nil
}

// logPeerDrivenFailure folds a failure a peer can provoke at will into at most one line per
// window: one line per occurrence would hand a peer control of the node's log volume.
//
// Each source owns its budget rather than sharing one, because only the caller that opens a
// window has its op and err logged — every other occurrence survives as a bare count under
// that caller's message. Sharing would let a flood of the cheapest failure (a bare GET to
// /subscribe) hide the identity of a rarer one (an established connection's read fault) for
// as long as the flood lasts, not merely for one window.
//
// Warn rather than Error because these are usually the peer's doing, though not always: an
// upgrade can fail on this side, and a transport error does not say which end broke.
func (h *SocketHub) logPeerDrivenFailure(warner *dropWarner, op string, err error) {
	if count, ok := warner.fire(); ok {
		log.Warn(op, "err", loggableError(err), "similarSinceLastLog", count)
	}
}

// LogUpgradeFailure reports a websocket upgrade that never completed — a request with no
// upgrade headers reaches it, so anyone who can open a TCP connection can drive it.
func (h *SocketHub) LogUpgradeFailure(op string, err error) {
	h.logPeerDrivenFailure(&h.upgradeFailWarn, op, err)
}

// LogHandshakeFailure reports a subscribe handshake that never produced a usable request:
// malformed JSON, a wrong-typed field, or a close before it arrived.
func (h *SocketHub) LogHandshakeFailure(op string, err error) {
	h.logPeerDrivenFailure(&h.handshakeFailWarn, op, err)
}

// logReadFailure reports a read on an established connection that failed with no close
// frame at all. Gorilla's IsUnexpectedCloseError answers false for every one of these, so
// before they were routed here they were dropped silently rather than logged.
func (h *SocketHub) logReadFailure(op string, err error) {
	h.logPeerDrivenFailure(&h.readFailWarn, op, err)
}

// logSendDrop reports a response dropped because the client's output buffer was full. A
// peer that keeps sending requests while never draining its socket fills the buffer and
// then earns a line per dropped response, so this needs the same bound as the rest.
func (h *SocketHub) logSendDrop(op string, msg string) {
	if count, ok := h.sendDropWarn.fire(); ok {
		log.Warn(op, "msg", msg, "similarSinceLastLog", count)
	}
}

// logWriteFailure reports a failed write or ping on an established connection. Each one
// tears the connection down, so it is bounded per connection — but a peer reconnecting in
// a loop repeats it, and that is what the shared window bounds.
func (h *SocketHub) logWriteFailure(op string, err error) {
	h.logPeerDrivenFailure(&h.writeFailWarn, op, err)
}

// logQueryFailure reports a failed get_transaction/get_block lookup. Asking for something
// that is not there is ordinary client behaviour and a peer can repeat it indefinitely on
// one connection, so the volume is bounded and the peer-supplied hash is not logged raw:
// it is capped only by the inbound message limit and could otherwise carry newlines into
// the log. See loggableHash.
func (h *SocketHub) logQueryFailure(op string, key string, value interface{}, err error) {
	if count, ok := h.queryFailWarn.fire(); ok {
		log.Warn(op, key, value, "err", loggableError(err), "similarSinceLastLog", count)
	}
}

// loggableError renders an error the peer had a hand in producing. Sanitising only the
// fields we choose is not enough, because the error text carries peer input back out on its
// own: a storage miss quotes the whole key it was handed, so bounding the hash field alone
// still let a 100KB hash reach the log through err. A websocket close reason arrives the
// same way — gorilla puts it verbatim in CloseError.Error(), and the logger's formatter
// passes CR/LF through, so a reason of "\nWARN ..." forges a log line of its own.
func loggableError(err error) string {
	if err == nil {
		return ""
	}

	return loggableText(err.Error(), maxLoggableErrorLength)
}

// maxLoggableErrorLength bounds any one log field that peer input may have reached.
const maxLoggableErrorLength = 256

// mirrorFailureFields renders a failed mirror post for the log. A non-2xx answer goes in
// field by field, each bounded on its own, with the body — the only text the mirror
// wrote — last: the logger prints "key = value" unquoted, so a body can imitate a field,
// but with nothing after it there is no real field for the imitation to displace. Any
// other error (transport, context) is one bounded text.
func mirrorFailureFields(err error) []interface{} {
	var statusErr *utils.HTTPStatusError
	if !errors.As(err, &statusErr) {
		return []interface{}{"lastError", loggableError(err)}
	}

	// The URL is operator configuration (credentials already redacted), not peer input,
	// but it has no length limit and repeats on every warning; bound it like the rest.
	fields := []interface{}{"status", statusErr.Status, "url", loggableText(statusErr.URL, maxLoggableErrorLength)}
	if statusErr.ReadErr != "" {
		fields = append(fields, "readError", loggableText(statusErr.ReadErr, maxLoggableErrorLength))
	}
	if statusErr.Truncated {
		fields = append(fields, "bodyTruncated", true)
	}

	// The body already went through the operator helper's 64 KiB cap; loggableText's
	// "... (N bytes)" counts that sanitised body, not the bytes the mirror sent.
	return append(fields, "body", loggableText(statusErr.Body, maxLoggableErrorLength))
}

// loggableText bounds and scrubs one field of text that peer input may have reached. Shared
// by loggableError, loggablePanic and mirrorFailureFields, which differ only in where the
// text comes from.
func loggableText(text string, maxLength int) string {
	if len(text) > maxLength {
		// Step the cut back to a rune start so it does not split a sequence into U+FFFD in
		// front of the marker — at most UTFMax-1 steps, so a run of stray continuation bytes
		// cannot walk the cut back through the head. Invalid bytes inside the head are left
		// to the Map pass below, which renders them as U+FFFD exactly as it does for text
		// under the bound.
		cut := maxLength
		for steps := 0; steps < utf8.UTFMax-1 && cut > 0 && !utf8.RuneStart(text[cut]); steps++ {
			cut--
		}
		// ASCII marker: the node's logger renders any string value holding a non-ASCII
		// byte as hex (convertStringIfNotASCII with ToHex), so a U+2026 ellipsis would turn
		// every truncated field into an unreadable hex dump.
		text = text[:cut] + fmt.Sprintf("... (%d bytes)", len(text))
	}

	// Anything that could end a log line becomes a space: CR/LF, the other control runes,
	// and the Unicode line/paragraph separators, which IsControl does not cover and some
	// aggregators treat as newlines. This guards line structure only. The logger renders
	// "name = value", so an "=" inside a value can still read as an extra field to a human;
	// mapping it would mangle ordinary errors ("key=value not found") to defend against a
	// far weaker forgery than a line break, so it is left alone.
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return ' '
		}

		return r
	}, text)
}

// loggablePanic scrubs a recovered panic value. It can quote peer input, so it gets the
// same bound and control-rune scrub as loggableError (KLC-2596).
func loggablePanic(r interface{}) string {
	return loggableText(fmt.Sprintf("%v", r), maxLoggableErrorLength)
}

// panicWarner is the log budget for one barrier. An unknown op shares otherPanicWarn.
func (h *SocketHub) panicWarner(op string) *dropWarner {
	switch op {
	case opLoopIn:
		return &h.loopInPanicWarn
	case opLoopOut:
		return &h.loopOutPanicWarn
	case opHandleClientRequest:
		return &h.requestPanicWarn
	default:
		return &h.otherPanicWarn
	}
}

// logRecoveredPanic logs a panic from a client goroutine outside gin.Recovery (KLC-2596).
// The whole line folds through the warner, like the other peer-driven sites: the request
// barrier leaves the socket open, so budgeting the stack alone still bought a line per frame.
// A second, distinct panic value inside a window survives only as the counter.
func (h *SocketHub) logRecoveredPanic(op string, r interface{}) {
	if count, ok := h.panicWarner(op).fire(); ok {
		log.Error(op+" panicked",
			"panic", loggablePanic(r),
			"stack", string(debug.Stack()),
			"similarSinceLastLog", count,
		)
	}
}

// loggableHash renders a peer-supplied hash safely: a well-formed one is returned as-is,
// and anything else is reduced to its length. A hash is hex, so a value that is not is
// already not a hash — logging its bytes would only put peer-controlled content, newlines
// included, into the log.
func loggableHash(hash string) string {
	const maxLoggableHashLength = 64

	if len(hash) > maxLoggableHashLength {
		return fmt.Sprintf("<%d bytes>", len(hash))
	}

	for _, r := range hash {
		isHex := (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')
		if !isHex {
			return fmt.Sprintf("<%d bytes, not hex>", len(hash))
		}
	}

	return hash
}

// LogRejectedInsertion reports a rejected insertion at the level its cause deserves.
// Losing a race with teardown is routine and peer-triggerable, so it stays at Debug. The
// cap rejections are the abuse signal (GHSA-4fwh-wrm6-97xm) and stay at Warn, where a
// default *:INFO node still sees them — but a peer can provoke them too, so they are
// folded into one summary line per window instead of one line per occurrence.
func (h *SocketHub) LogRejectedInsertion(op string, err error) {
	if errors.Is(err, ErrClientClosed) || errors.Is(err, ErrHubClosed) {
		log.Debug(op, "err", err.Error())
		return
	}

	if count, ok := h.rejectWarn.fire(); ok {
		args := []interface{}{"err", loggableError(err), "rejectedSinceLastLog", count}
		// Peers see one budget message; the log still tells the two apart.
		switch {
		case errors.Is(err, errPrefix48BudgetExhausted):
			args = append(args, "budget", "per-ipv6-48")
		case errors.Is(err, ErrPerIPAddressBudgetExhausted):
			args = append(args, "budget", "per-ip")
		case errors.Is(err, ErrGlobalAddressBudgetExhausted):
			args = append(args, "budget", "node-wide")
		}
		log.Warn(op, args...)
	}
}

// RemoveClient closes c and removes it from the hub. It runs the teardown inline rather
// than handing it to StartServer, so it stays safe to call once the hub has shut down.
func (h *SocketHub) RemoveClient(c *client) {
	h.handleClientDelete(c)
}

// ValidateSubscription applies the input caps HandleClientInsertion enforces before it
// touches any state. It is exported so a route can reject a bad subscribe with a reason
// frame while it still owns the raw connection — once NewClient has started loopIn/loopOut
// there is no longer a safe way to write one. HandleClientInsertion repeats the checks
// rather than trusting callers: it is also reached from handleDynamicSubscribe.
func (h *SocketHub) ValidateSubscription(eventType []indexer.EventType, addresses []string) error {
	// Addresses are only meaningful for the address-scoped types (ACCOUNTS,
	// USER_TRANSACTIONS, LOGS). A blocks/transactions-only subscribe must not count or
	// store them, or it would burn the per-connection address budget on entries
	// that never match anything (GHSA-4fwh-wrm6-97xm, Impact C).
	if !containsAddressScoped(eventType) {
		return nil
	}

	if len(addresses) > h.limits.maxAddressesPerSubscribe {
		return fmt.Errorf("too many addresses in a single subscribe: %d (max %d)", len(addresses), h.limits.maxAddressesPerSubscribe)
	}

	// Bound each address by byte size before it is retained as a subscription key. The count
	// caps alone leave a memory-amplification path: a long-lived connection could otherwise
	// keep sending unique oversized strings that can never match a real address yet are
	// retained per connection (GHSA-4fwh-wrm6-97xm).
	for _, address := range addresses {
		if len(address) > maxEncodedAddressLength {
			return fmt.Errorf("subscription address exceeds the maximum length of %d bytes", maxEncodedAddressLength)
		}
	}

	return nil
}

func (h *SocketHub) HandleClientInsertion(eventType []indexer.EventType, addresses []string, c *client) error {
	wantsAddresses := containsAddressScoped(eventType)

	if err := h.ValidateSubscription(eventType, addresses); err != nil {
		return err
	}
	// Dedup before the write lock, so a refused frame does not pay for it under h.mu.
	addresses = uniqueAddresses(addresses)

	h.mu.Lock()
	defer h.mu.Unlock()

	if h.closed {
		return ErrHubClosed
	}

	if !c.IsAlive() {
		return ErrClientClosed
	}

	// Reject before mutating if a cap would be exceeded; only addresses new to this client count.
	if wantsAddresses {
		if err := h.checkAddressBudgets(h.countNewAddresses(addresses, c), c); err != nil {
			return err
		}
	}

	// Track the client itself, not just its subscriptions: an address-scoped subscribe with
	// an empty address list writes to no map, and deleteAll must still close it.
	h.clients[c] = struct{}{}

	opts := h.applyEventTypes(eventType, c)
	if wantsAddresses {
		h.addAddressSubscriptions(addresses, c, opts)
	}
	return nil
}

// checkAddressBudgets reports whether adding n new pairs for c fits the per-connection,
// per-IP, IPv6 /48 and node-wide budgets. The caller must hold h.mu.
func (h *SocketHub) checkAddressBudgets(n int, c *client) error {
	if len(h.clientAddrs[c])+n > h.limits.maxAddressesPerClient {
		return fmt.Errorf("address subscription limit reached for this connection (max %d)", h.limits.maxAddressesPerClient)
	}
	if h.ipAddresses[c.ipKey]+n > h.limits.maxAddressesPerIP {
		return ErrPerIPAddressBudgetExhausted
	}
	if c.prefix48Key != "" && h.prefix48Addresses[c.prefix48Key]+n > h.limits.maxAddressesPerIPv6Prefix48 {
		return errPrefix48BudgetExhausted
	}
	if h.totalAddresses+n > h.limits.maxTotalAddresses {
		return ErrGlobalAddressBudgetExhausted
	}
	return nil
}

// PrecheckAddressBudget reports whether a fresh connection from remote can take addresses,
// so the route can refuse with a reason before NewClient. HandleClientInsertion still decides.
func (h *SocketHub) PrecheckAddressBudget(eventType []indexer.EventType, addresses []string, remote net.Addr) error {
	if !containsAddressScoped(eventType) {
		return nil
	}
	probe := &client{ipKey: remoteIPKey(remote), prefix48Key: remotePrefix48Key(remote)}
	addresses = uniqueAddresses(addresses)

	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.checkAddressBudgets(h.countNewAddresses(addresses, probe), probe)
}

// containsAddressScoped reports whether eventType includes a type for which the
// request's addresses are meaningful (ACCOUNTS, USER_TRANSACTIONS or LOGS).
func containsAddressScoped(eventType []indexer.EventType) bool {
	for _, t := range eventType {
		if t == indexer.ACCOUNTS || t == indexer.USER_TRANSACTIONS || t == indexer.LOGS {
			return true
		}
	}
	return false
}

// countNewAddresses returns how many of addresses, already deduplicated by uniqueAddresses,
// are not yet watched by c. The caller must hold h.mu.
func (h *SocketHub) countNewAddresses(addresses []string, c *client) int {
	held := h.clientAddrs[c]
	count := 0
	for _, address := range addresses {
		if _, has := held[address]; !has {
			count++
		}
	}
	return count
}

// uniqueAddresses returns addresses without duplicates, keeping the first occurrence order.
func uniqueAddresses(addresses []string) []string {
	seen := make(map[string]struct{}, len(addresses))
	unique := addresses[:0:0]
	for _, address := range addresses {
		if _, dup := seen[address]; dup {
			continue
		}
		seen[address] = struct{}{}
		unique = append(unique, address)
	}
	return unique
}

// applyEventTypes registers the global block/transaction subscriptions for c and returns
// the per-address accept flags as a userOptions value. The caller must hold h.mu.
func (h *SocketHub) applyEventTypes(eventType []indexer.EventType, c *client) userOptions {
	var opts userOptions
	for _, t := range eventType {
		switch t {
		case indexer.BLOCKS:
			h.blockSubscription[c] = struct{}{}
		case indexer.TRANSACTIONS:
			h.transactionSubscription[c] = struct{}{}
		case indexer.USER_TRANSACTIONS:
			opts.acceptTransaction = true
		case indexer.ACCOUNTS:
			opts.acceptAccount = true
		case indexer.LOGS:
			opts.acceptLogs = true
		}
	}
	return opts
}

// addAddressSubscriptions adds c to each address, merging opts' set flags into any
// existing subscription instead of replacing it, indexing newly added (address, client)
// pairs and counting them per IP and node-wide. The caller must hold h.mu.
func (h *SocketHub) addAddressSubscriptions(addresses []string, c *client, opts userOptions) {
	held := h.clientAddrs[c]
	for _, address := range addresses {
		value, ok := h.addressSubscription[address]
		if !ok {
			value = make(map[*client]userOptions)
			h.addressSubscription[address] = value
		}

		if _, has := value[c]; !has {
			if held == nil {
				held = make(map[string]struct{})
				h.clientAddrs[c] = held
			}
			held[address] = struct{}{}
			h.reserveAddress(c)
		}

		h.mergeAddressOptions(value, address, c, opts)
		if n := len(value); n >= addrSubRebuildFloor && n > h.addrSubPeak[address] {
			h.addrSubPeak[address] = n
		}
	}
	if n := len(held); n >= clientAddrsRebuildFloor && n > h.clientAddrPeak[c] {
		h.clientAddrPeak[c] = n
	}
	h.storeTotalAddresses()
}

// mergeAddressOptions sets opts' set flags on c's subscription at address, leaving the
// others as they were, and counts the pair if it newly accepts LOGS. The caller must hold
// h.mu.
func (h *SocketHub) mergeAddressOptions(subs map[*client]userOptions, address string, c *client, opts userOptions) {
	existing := subs[c]
	if opts.acceptAccount {
		existing.acceptAccount = true
	}
	if opts.acceptTransaction {
		existing.acceptTransaction = true
	}
	if opts.acceptLogs && !existing.acceptLogs {
		h.addLogsSubscriber(address)
		existing.acceptLogs = true
	}
	subs[c] = existing
}

// storeTotalAddresses updates the gauge mirror. The caller must hold h.mu.
func (h *SocketHub) storeTotalAddresses() {
	h.totalAddressesGauge.Store(int64(h.totalAddresses))
}

// emitTotalAddresses exports the node-wide pair count so a full budget can be alerted on.
// Only StartServer's goroutine calls it, so each emit carries the latest value.
func (h *SocketHub) emitTotalAddresses() {
	v := max(h.totalAddressesGauge.Load(), 0)
	h.appStatusHandler.SetUInt64Value(core.MetricWSSubscribedAddresses, uint64(v))
}

func (h *SocketHub) deleteAll() {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.closed = true
	h.logsSubscriberCount.Store(0)
	h.logsAddrs.Clear()
	// Closed, not nil: nil means "no hub wired" and dispatchLogEvents treats that as
	// "convert everything", while UseEventQueue stays true after shutdown — so unwiring
	// would make every later block pay the full conversion for a LOGS event nothing drains.
	indexer.SetLogsSubscriberChecker(indexer.NoLogsSubscribers())

	for c := range h.clients {
		c.Close()
	}
	clear(h.clients)

	clear(h.addressSubscription)
	clear(h.clientAddrs)
	clear(h.clientAddrPeak)
	clear(h.addrSubPeak)
	clear(h.ipAddresses)
	clear(h.prefix48Addresses)
	h.totalAddresses = 0
	h.storeTotalAddresses()
	clear(h.blockSubscription)
	clear(h.transactionSubscription)
}

func (h *SocketHub) handleClientDelete(c *client) {
	h.mu.Lock()
	defer h.mu.Unlock()

	delete(h.clients, c)
	delete(h.blockSubscription, c)
	delete(h.transactionSubscription, c)
	c.Close()
	// Remove the client from every address it watches and reclaim the outer key when its
	// inner map empties. Without this, a disconnect leaks one map entry per address
	// permanently (GHSA-4fwh-wrm6-97xm, Impact C).
	held := h.clientAddrs[c]
	for addr := range held {
		clients := h.addressSubscription[addr]
		if opts, has := clients[c]; has && opts.acceptLogs {
			h.removeLogsSubscriber(addr)
		}
		delete(clients, c)
		h.shrinkAddrSub(addr, clients)
	}
	delete(h.clientAddrs, c)
	delete(h.clientAddrPeak, c)
	h.releaseAddresses(c, len(held))
	h.storeTotalAddresses()
}

func (h *SocketHub) HandleClientRequest(c *client, req WSRequest) {
	switch req.Method {
	case MethodGetTransaction:
		h.handleGetTransaction(c, req)
	case MethodGetBlock:
		h.handleGetBlock(c, req)
	case MethodSubscribe:
		h.handleDynamicSubscribe(c, req)
	case MethodUnsubscribe:
		h.handleDynamicUnsubscribe(c, req)
	default:
		c.send(WSResponse{ID: req.ID, Error: errUnknownMethod + req.Method})
	}
}

func (h *SocketHub) handleGetTransaction(c *client, req WSRequest) {
	if h.facade == nil {
		c.send(WSResponse{ID: req.ID, Error: errFacadeUnavail})
		return
	}

	var params GetTransactionParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		c.send(WSResponse{ID: req.ID, Error: errInvalidParams + err.Error()})
		return
	}

	if params.Hash == "" {
		c.send(WSResponse{ID: req.ID, Error: errMissingHash})
		return
	}

	tx, err := h.facade.GetTransaction(params.Hash, params.WithResults)
	if err != nil {
		h.logQueryFailure("ws.handleGetTransaction", "hash", loggableHash(params.Hash), err)
		c.send(WSResponse{ID: req.ID, Error: errTxNotFound})
		return
	}

	c.send(WSResponse{ID: req.ID, Data: tx})
}

func (h *SocketHub) handleGetBlock(c *client, req WSRequest) {
	if h.facade == nil {
		c.send(WSResponse{ID: req.ID, Error: errFacadeUnavail})
		return
	}

	var params GetBlockParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		c.send(WSResponse{ID: req.ID, Error: errInvalidParams + err.Error()})
		return
	}

	if params.Nonce == nil && params.Hash == "" {
		c.send(WSResponse{ID: req.ID, Error: errMissingNonceHash})
		return
	}

	if params.Nonce != nil {
		blk, err := h.facade.GetBlockByNonce(*params.Nonce, params.WithTxs)
		if err != nil {
			h.logQueryFailure("ws.handleGetBlock", "nonce", *params.Nonce, err)
			c.send(WSResponse{ID: req.ID, Error: errBlockNotFound})
			return
		}
		c.send(WSResponse{ID: req.ID, Data: blk})
		return
	}

	blk, err := h.facade.GetBlockByHash(params.Hash, params.WithTxs)
	if err != nil {
		h.logQueryFailure("ws.handleGetBlock", "hash", loggableHash(params.Hash), err)
		c.send(WSResponse{ID: req.ID, Error: errBlockNotFound})
		return
	}
	c.send(WSResponse{ID: req.ID, Data: blk})
}

func parseStrictEventTypes(c *client, reqID string, types []string) ([]indexer.EventType, bool) {
	var eventTypes []indexer.EventType
	for _, t := range types {
		parsed, err := indexer.NewEventTypeStrict(t)
		if err != nil {
			c.send(WSResponse{ID: reqID, Error: errInvalidSubType + t})
			return nil, false
		}
		eventTypes = append(eventTypes, parsed)
	}
	return eventTypes, true
}

func (h *SocketHub) handleDynamicSubscribe(c *client, req WSRequest) {
	var params SubscribeParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		c.send(WSResponse{ID: req.ID, Error: errInvalidParams + err.Error()})
		return
	}

	eventTypes, ok := parseStrictEventTypes(c, req.ID, params.Types)
	if !ok {
		return
	}

	if err := h.HandleClientInsertion(eventTypes, params.Addresses, c); err != nil {
		// Answer with the state of the client's own connection rather than the node's
		// shutdown state. Defensive only: reaching here means the client completed its
		// initial insertion, so it is in h.clients and deleteAll always closes it before
		// closed can be observed — c.send is then a no-op and no peer sees either error.
		if errors.Is(err, ErrHubClosed) {
			err = ErrClientClosed
		}
		h.LogRejectedInsertion(opDynamicSubscribe, err)
		c.send(WSResponse{ID: req.ID, Error: err.Error()})
		return
	}
	c.send(WSResponse{ID: req.ID, Data: "subscribed"})
}

func (h *SocketHub) handleDynamicUnsubscribe(c *client, req WSRequest) {
	var params UnsubscribeParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		c.send(WSResponse{ID: req.ID, Error: errInvalidParams + err.Error()})
		return
	}

	eventTypes, ok := parseStrictEventTypes(c, req.ID, params.Types)
	if !ok {
		return
	}

	h.HandleClientRemoval(eventTypes, params.Addresses, c)
	c.send(WSResponse{ID: req.ID, Data: "unsubscribed"})
}

func (h *SocketHub) HandleClientRemoval(eventTypes []indexer.EventType, addresses []string, c *client) {
	h.mu.Lock()
	defer h.mu.Unlock()

	var remove userOptions
	for _, t := range eventTypes {
		switch t {
		case indexer.BLOCKS:
			delete(h.blockSubscription, c)
		case indexer.TRANSACTIONS:
			delete(h.transactionSubscription, c)
		case indexer.ACCOUNTS:
			remove.acceptAccount = true
		case indexer.USER_TRANSACTIONS:
			remove.acceptTransaction = true
		case indexer.LOGS:
			remove.acceptLogs = true
		}
	}

	for _, addr := range addresses {
		h.removeClientFromAddress(addr, c, remove)
	}
	h.storeTotalAddresses()
}

// removeClientFromAddress clears each set flag in remove from c's subscription at addr.
// The caller must hold h.mu.
func (h *SocketHub) removeClientFromAddress(addr string, c *client, remove userOptions) {
	clients, ok := h.addressSubscription[addr]
	if !ok {
		return
	}
	existing, ok := clients[c]
	if !ok {
		return
	}
	if remove.acceptAccount {
		existing.acceptAccount = false
	}
	if remove.acceptTransaction {
		existing.acceptTransaction = false
	}
	if remove.acceptLogs && existing.acceptLogs {
		h.removeLogsSubscriber(addr)
		existing.acceptLogs = false
	}
	if !existing.acceptAccount && !existing.acceptTransaction && !existing.acceptLogs {
		delete(clients, c)
		held := h.clientAddrs[c]
		delete(held, addr)
		h.shrinkClientAddrs(c, held)
		h.releaseAddresses(c, 1)
		h.shrinkAddrSub(addr, clients)
	} else {
		clients[c] = existing
	}
}

// shrinkAddrSub drops addr's emptied subscriber map, or rebuilds one that drained below a
// quarter of its peak, so churn on shared addresses cannot retain capacity outside the budgets.
// The caller must hold h.mu.
func (h *SocketHub) shrinkAddrSub(addr string, clients map[*client]userOptions) {
	switch peak := h.addrSubPeak[addr]; {
	case len(clients) == 0:
		delete(h.addressSubscription, addr)
		delete(h.addrSubPeak, addr)
	case peak >= addrSubRebuildFloor && len(clients) < peak/4:
		fresh := make(map[*client]userOptions, len(clients))
		for c, opts := range clients {
			fresh[c] = opts
		}
		h.addressSubscription[addr] = fresh
		if len(clients) >= addrSubRebuildFloor {
			h.addrSubPeak[addr] = len(clients)
		} else {
			delete(h.addrSubPeak, addr)
		}
	}
}

// shrinkClientAddrs drops c's emptied index, or rebuilds one that drained below a quarter of
// its peak, so the map's capacity cannot outlive the budgets. The caller must hold h.mu.
func (h *SocketHub) shrinkClientAddrs(c *client, held map[string]struct{}) {
	switch peak := h.clientAddrPeak[c]; {
	case len(held) == 0:
		delete(h.clientAddrs, c)
		delete(h.clientAddrPeak, c)
	case peak >= clientAddrsRebuildFloor && len(held) < peak/4:
		fresh := make(map[string]struct{}, len(held))
		for addr := range held {
			fresh[addr] = struct{}{}
		}
		h.clientAddrs[c] = fresh
		if len(held) >= clientAddrsRebuildFloor {
			h.clientAddrPeak[c] = len(held)
		} else {
			delete(h.clientAddrPeak, c)
		}
	}
}

// reserveAddress raises c's per-IP, /48 and node-wide counts for one newly added pair; the
// inverse of releaseAddresses. The caller must hold h.mu.
func (h *SocketHub) reserveAddress(c *client) {
	h.ipAddresses[c.ipKey]++
	if c.prefix48Key != "" {
		h.prefix48Addresses[c.prefix48Key]++
	}
	h.totalAddresses++
}

// releaseAddresses lowers c's per-IP, /48 and node-wide counts by n released pairs, dropping
// an entry at zero. The caller must hold h.mu and has already unindexed the pairs.
func (h *SocketHub) releaseAddresses(c *client, n int) {
	h.totalAddresses -= n
	releaseKey(h.ipAddresses, c.ipKey, n)
	if c.prefix48Key != "" {
		releaseKey(h.prefix48Addresses, c.prefix48Key, n)
	}
}

// releaseKey lowers counts[key] by n, deleting it at zero.
func releaseKey(counts map[string]int, key string, n int) {
	if left := counts[key] - n; left > 0 {
		counts[key] = left
	} else {
		delete(counts, key)
	}
}

// warnMirrorLogsWithoutURL flags a mirror-logs request that can never take effect: without
// a mirror URL there is no mirror to post to.
func warnMirrorLogsWithoutURL(mirrorLogs bool, postConnectionURL string) {
	if mirrorLogs && postConnectionURL == "" {
		log.Warn("ws.NewHub", "msg", "MirrorLogs set without postConnectionURL; logs are not mirrored")
	}
}
