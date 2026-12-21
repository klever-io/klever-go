package indexer

import (
	"errors"
	"sync/atomic"
	"time"
)

const eventQueueBufferSize = 1000

var EventQueue = make(chan Event, eventQueueBufferSize)
var UseEventQueue bool

// LogsSubscriberChecker answers, for the block-commit goroutine, whether converting a
// block's smart-contract logs into a LOGS event would reach anyone. dispatchLogEvents calls
// it for every block with logs, synchronously, so every method must be lock-free: it must
// never wait on the websocket hub's mutex. Addresses are the encoded (bech32) strings the
// converted entries carry, the same strings the hub keys its subscriptions by.
type LogsSubscriberChecker interface {
	// HasLogsSubscriberOrMirror is the cheap global pre-check: false means nothing would
	// receive a LOGS event, so the block is skipped without encoding any address.
	HasLogsSubscriberOrMirror() bool
	// MirrorsLogs reports whether the mirror receives every entry, in which case the block
	// is converted without the per-address check.
	MirrorsLogs() bool
	// HasLogsSubscriber reports whether at least one client accepts LOGS for address.
	HasLogsSubscriber(address string) bool
}

// logsSubscriberChecker backs SetLogsSubscriberChecker/GetLogsSubscriberChecker. An
// atomic.Value instead of a plain package-level var: it is written by the websocket hub
// when it starts and replaced again on hub shutdown, but read on every block from the
// commit goroutine — a bare var would race between that write and those reads. It always
// holds a *LogsSubscriberChecker, because atomic.Value rejects nil and a change of concrete
// type; boxing keeps one stored type whatever implementation is installed, so a swap is a
// single atomic store.
var logsSubscriberChecker atomic.Value // holds a *LogsSubscriberChecker

// SetLogsSubscriberChecker installs the checker dispatchLogEvents consults before paying
// the full bech32/hex-encoding conversion cost on the block-commit goroutine, so that
// conversion is skipped when nobody would receive the logs. The gate skips only that
// conversion: the per-tx log pass (ExtractTransactionDataFromLogs in
// eventsProcessor.SaveBlock) still runs on every websocket block, because the transactions
// payload reports the fields it sets. A nil checker
// means "no hub wired" and converts every block; a hub that is shutting down must install
// NoLogsSubscribers() instead, so later blocks skip the conversion rather than pay for a
// LOGS event nothing drains.
func SetLogsSubscriberChecker(checker LogsSubscriberChecker) {
	logsSubscriberChecker.Store(&checker)
}

// noLogsSubscribers is the closed gate: nobody receives logs.
type noLogsSubscribers struct{}

func (noLogsSubscribers) HasLogsSubscriberOrMirror() bool { return false }
func (noLogsSubscribers) MirrorsLogs() bool               { return false }
func (noLogsSubscribers) HasLogsSubscriber(string) bool   { return false }

// NoLogsSubscribers returns the checker for a stopped hub: nobody can receive logs, so skip.
// A function rather than a package variable so no importer can reassign the closed gate.
func NoLogsSubscribers() LogsSubscriberChecker { return noLogsSubscribers{} }

// GetLogsSubscriberChecker returns the currently installed checker, or nil if none is set
// (no hub wired yet, or this indexer package used outside the websocket feature).
func GetLogsSubscriberChecker() LogsSubscriberChecker {
	stored, _ := logsSubscriberChecker.Load().(*LogsSubscriberChecker)
	if stored == nil {
		return nil
	}
	return *stored
}

type Event struct {
	EvType  EventType
	Message interface{}
}

type EventType string

const (
	UNKNOWN           EventType = ""
	USER_TRANSACTIONS EventType = "user_transactions"
	ACCOUNTS          EventType = "accounts"
	BLOCKS            EventType = "blocks"
	TRANSACTIONS      EventType = "transactions"
	LOGS              EventType = "logs"
)

const dropLogIntervalSeconds = 10

var (
	droppedEventCount int64
	lastDropLogTime   int64
)

func trySendEvent(event Event) {
	select {
	case EventQueue <- event:
	default:
		atomic.AddInt64(&droppedEventCount, 1)
		now := time.Now().Unix()
		if last := atomic.LoadInt64(&lastDropLogTime); now-last >= dropLogIntervalSeconds {
			if atomic.CompareAndSwapInt64(&lastDropLogTime, last, now) {
				count := atomic.SwapInt64(&droppedEventCount, 0)
				log.Warn("event queue full, dropping events", "type", string(event.EvType), "droppedCount", count)
			}
		}
	}
}

var ErrUnknownEventType = errors.New("unknown event type")

func NewEventTypeStrict(evType string) (EventType, error) {
	switch evType {
	case "transactions":
		return TRANSACTIONS, nil
	case "accounts":
		return ACCOUNTS, nil
	case "blocks":
		return BLOCKS, nil
	case "user_transactions":
		return USER_TRANSACTIONS, nil
	case "logs":
		return LOGS, nil
	default:
		return UNKNOWN, ErrUnknownEventType
	}
}

// Deprecated: use NewEventTypeStrict, which reports an unknown type as an error. Kept so
// external importers of this exported helper keep building.
func NewEventType(evType string) EventType {
	t, _ := NewEventTypeStrict(evType)
	return t
}
