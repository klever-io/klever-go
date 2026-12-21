package websocket

import (
	"time"
)

const (
	outChannelSize = 500
	maxWorkers     = 4

	// defaultMaxAddressesPerSubscribe caps addresses per subscribe call when unset.
	defaultMaxAddressesPerSubscribe = 10000

	// defaultMaxAddressesPerClient caps total addresses watched per connection when unset.
	defaultMaxAddressesPerClient = 50000

	// defaultMaxAddressesPerIP and defaultMaxTotalAddresses cap watched addresses per source
	// IP and node-wide when unset; the unit is one (address, connection) pair.
	defaultMaxAddressesPerIP = 100000
	defaultMaxTotalAddresses = 2000000
	// defaultMaxAddressesPerIPv6Prefix48 caps the pairs of every IPv6 source inside one /48.
	defaultMaxAddressesPerIPv6Prefix48 = 400000

	// minMaxMessageSize is the floor (and default) for the inbound frame read limit;
	// gorilla's default is unlimited (GHSA-4fwh-wrm6-97xm, GAP#2). resolve raises it to
	// fit a larger per-subscribe address cap.
	minMaxMessageSize = 1 << 20 // 1 MiB

	// addressJSONOverhead is the per-address byte budget (address + JSON separators, with
	// headroom) used to derive the read limit from the address cap.
	addressJSONOverhead = 96

	// maxEncodedAddressLength caps each retained subscription address by byte size: a klv
	// bech32 address is 62 chars (matches the node's own encoded-address cap), so a longer
	// string can never match a real address and would only feed a per-connection
	// memory-amplification path (GHSA-4fwh-wrm6-97xm).
	maxEncodedAddressLength = 62

	// defaultPostWorkerCount bounds how many postWSConnection mirror requests run
	// concurrently, when PostWorkers is unset. Without a cap, a slow or unresponsive
	// mirror endpoint turns every account/tx event into an unbounded pile of in-flight
	// goroutines and sockets, scaling with chain throughput rather than with the mirror's
	// actual capacity.
	defaultPostWorkerCount = 8

	// defaultPostQueueSize bounds how many pending mirror sends can queue behind
	// postWorkerCount before new ones are dropped (mirroring the EventQueue drop-on-full
	// pattern in indexer/events.go), when PostQueueSize is unset — so a stalled mirror
	// endpoint sheds load instead of growing without bound.
	defaultPostQueueSize = 1000

	// defaultPingPeriod/defaultPongWait are the /subscribe keepalive timings when unset.
	// pongWait (the lifetime read deadline) must exceed pingPeriod so a live client can
	// answer a server ping before it elapses.
	defaultPingPeriod = 15 * time.Second
	defaultPongWait   = 30 * time.Second

	// defaultSubscribeRatePerSec/defaultSubscribeBurst bound how fast one connection may send
	// subscribe/unsubscribe frames (token bucket) when unset.
	defaultSubscribeRatePerSec = 10
	defaultSubscribeBurst      = 20
)

// Limits bounds /subscribe resource usage. Zero-valued fields fall back to safe
// defaults, so a partial config can't disable the protection. The read limit is not a
// separate knob — it is derived from the per-subscribe cap (see resolve).
type Limits struct {
	MaxAddressesPerSubscribe int
	MaxAddressesPerClient    int
	// MaxAddressesPerIP and MaxTotalAddresses budget watched addresses across connections, per
	// source IP and node-wide (0 = defaults). perIP is raised to perClient and clamped to the total.
	MaxAddressesPerIP int
	MaxTotalAddresses int
	// MaxAddressesPerIPv6Prefix48 budgets every IPv6 source inside one /48 (0 = default, capped
	// at the total). Raised to perIP and clamped to the total.
	MaxAddressesPerIPv6Prefix48 int
	// PostWorkers bounds concurrent postWSConnection mirror requests; 0 uses
	// defaultPostWorkerCount.
	PostWorkers int
	// PostQueueSize bounds pending mirror sends queued behind PostWorkers; 0 uses
	// defaultPostQueueSize.
	PostQueueSize int
	// MirrorLogs also posts LOGS events to the mirror endpoint (one post per log entry).
	// Off by default: the mirror never subscribed to LOGS, and a post per entry on an
	// SC-heavy block shares the bounded post queue with ACCOUNTS/USER_TRANSACTIONS, which
	// could then be dropped. Ignored when no mirror URL is configured.
	MirrorLogs bool
	// PingPeriod/PongWait override the /subscribe keepalive timings (0 = defaults). A hub's
	// resolved values never change after construction, so client goroutines can read them
	// off c.hub.limits with no synchronization — tests that need short timings build a
	// dedicated hub instead of mutating shared state.
	PingPeriod time.Duration
	PongWait   time.Duration
	// SubscribeRatePerSec/SubscribeBurst rate-limit subscribe/unsubscribe frames per connection
	// (0 = defaults). Burst is raised to at least the rate.
	SubscribeRatePerSec int
	SubscribeBurst      int
}

// resolvedLimits holds the effective limits after defaults are applied.
type resolvedLimits struct {
	maxAddressesPerSubscribe    int
	maxAddressesPerClient       int
	maxAddressesPerIP           int
	maxAddressesPerIPv6Prefix48 int
	maxTotalAddresses           int
	maxMessageSize              int64
	postWorkers                 int
	postQueueSize               int
	mirrorLogs                  bool
	pingPeriod                  time.Duration
	pongWait                    time.Duration
	subscribeRatePerSec         int
	subscribeBurst              int
}

func (l Limits) resolve() resolvedLimits {
	// The node-wide total is the memory bound: it is never raised, and the inner tiers are
	// clamped down to it, so perSubscribe <= perClient <= perIP <= per-/48 <= total.
	total := l.MaxTotalAddresses
	if total <= 0 {
		total = defaultMaxTotalAddresses
	}
	perSubscribe := l.MaxAddressesPerSubscribe
	if perSubscribe <= 0 {
		perSubscribe = defaultMaxAddressesPerSubscribe
	}
	perSubscribe = clampToTotal("maxAddressesPerSubscribe", perSubscribe, total, l.MaxAddressesPerSubscribe > 0)
	perClient := l.MaxAddressesPerClient
	if perClient <= 0 {
		perClient = defaultMaxAddressesPerClient
	}
	// A per-connection cap below the per-call cap is incoherent (one max subscribe could
	// never fit); clamp it up so a fresh client's first subscribe always fits.
	perClient = raiseToTier("maxAddressesPerClient", perClient, perSubscribe, l.MaxAddressesPerClient > 0)
	perClient = clampToTotal("maxAddressesPerClient", perClient, total, l.MaxAddressesPerClient > 0)
	perIP := l.MaxAddressesPerIP
	if perIP <= 0 {
		perIP = defaultMaxAddressesPerIP
	}
	perIP = raiseToTier("maxAddressesPerIP", perIP, perClient, l.MaxAddressesPerIP > 0)
	perIP = clampToTotal("maxAddressesPerIP", perIP, total, l.MaxAddressesPerIP > 0)
	perPrefix48 := l.MaxAddressesPerIPv6Prefix48
	if perPrefix48 <= 0 {
		perPrefix48 = min(defaultMaxAddressesPerIPv6Prefix48, total)
	}
	perPrefix48 = raiseToTier("maxAddressesPerIPv6Prefix48", perPrefix48, perIP, l.MaxAddressesPerIPv6Prefix48 > 0)
	perPrefix48 = clampToTotal("maxAddressesPerIPv6Prefix48", perPrefix48, total, l.MaxAddressesPerIPv6Prefix48 > 0)

	readLimit := int64(minMaxMessageSize)
	if derived := int64(perSubscribe)*addressJSONOverhead + 1024; derived > readLimit {
		readLimit = derived
	}

	postWorkers := l.PostWorkers
	if postWorkers <= 0 {
		postWorkers = defaultPostWorkerCount
	}
	postQueueSize := l.PostQueueSize
	if postQueueSize <= 0 {
		postQueueSize = defaultPostQueueSize
	}

	pingPeriod := l.PingPeriod
	if pingPeriod <= 0 {
		pingPeriod = defaultPingPeriod
	}
	pongWait := l.PongWait
	if pongWait <= 0 {
		pongWait = defaultPongWait
	}
	// An incoherent override (pongWait <= pingPeriod) is clamped up rather than left to
	// reclaim connections that are still answering pings on time.
	if pongWait <= pingPeriod {
		pongWait = pingPeriod * 2
	}

	subscribeRate := l.SubscribeRatePerSec
	if subscribeRate <= 0 {
		subscribeRate = defaultSubscribeRatePerSec
	}
	subscribeBurst := l.SubscribeBurst
	if subscribeBurst <= 0 {
		subscribeBurst = defaultSubscribeBurst
	}
	// Keep at least one second of quota in the bucket, so a client may send it in one go.
	if subscribeBurst < subscribeRate {
		subscribeBurst = subscribeRate
	}

	return resolvedLimits{
		maxAddressesPerSubscribe:    perSubscribe,
		maxAddressesPerClient:       perClient,
		maxAddressesPerIP:           perIP,
		maxAddressesPerIPv6Prefix48: perPrefix48,
		maxTotalAddresses:           total,
		maxMessageSize:              readLimit,
		postWorkers:                 postWorkers,
		postQueueSize:               postQueueSize,
		mirrorLogs:                  l.MirrorLogs,
		pingPeriod:                  pingPeriod,
		pongWait:                    pongWait,
		subscribeRatePerSec:         subscribeRate,
		subscribeBurst:              subscribeBurst,
	}
}

// raiseToTier lifts an address budget to the tier below it, warning when the value was configured.
func raiseToTier(name string, value, floor int, configured bool) int {
	if value >= floor {
		return value
	}
	if configured {
		log.Warn("websocket address budget raised to the tier below it",
			"limit", name, "configured", value, "effective", floor)
	}
	return floor
}

// clampToTotal lowers an inner address budget to the node-wide total, warning when the value was configured.
func clampToTotal(name string, value, total int, configured bool) int {
	if value <= total {
		return value
	}
	if !configured {
		return total
	}
	log.Warn("websocket address budget clamped to the node-wide total",
		"limit", name, "configured", value, "effective", total)
	return total
}
