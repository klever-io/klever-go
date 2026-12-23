package indexer

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	logger "github.com/klever-io/klever-go-logger"
	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/indexer/workItems"
	"github.com/klever-io/klever-go/tools/check"
)

var log = logger.GetOrCreate("core/indexer")

const durationBetweenErrorRetry = time.Second * 3

// metricsPeriod is how often the dispatcher exports its metrics
const metricsPeriod = time.Second * 5

// Options structure holds the indexer's configuration options
type Options struct {
	IndexerCacheSize int
	UseKibana        bool
}

const (
	backOffTime = time.Second * 10
	maxBackOff  = time.Minute * 5
)

type dataDispatcher struct {
	backOffTime   time.Duration
	retryInterval time.Duration
	metricsPeriod time.Duration
	stalled       atomic.Bool
	chanWorkItems chan workItems.WorkItemHandler
	statusHandler core.AppStatusHandler
	ctx           context.Context
	cancelFunc    func()
}

// NewDataDispatcher creates a new dataDispatcher instance, capable of saving sequentially data in elasticsearch database
func NewDataDispatcher(cacheSize int, statusHandler core.AppStatusHandler) (*dataDispatcher, error) {
	if cacheSize < 0 {
		return nil, ErrNegativeCacheSize
	}
	if check.IfNil(statusHandler) {
		return nil, common.ErrNilStatusHandler
	}

	ctx, cancelFunc := context.WithCancel(context.Background())
	dd := &dataDispatcher{
		retryInterval: durationBetweenErrorRetry,
		metricsPeriod: metricsPeriod,
		chanWorkItems: make(chan workItems.WorkItemHandler, cacheSize),
		statusHandler: statusHandler,
		ctx:           ctx,
		cancelFunc:    cancelFunc,
	}

	return dd, nil
}

// StartIndexData will start index data in database
func (d *dataDispatcher) StartIndexData() {
	go d.startWorker(d.ctx)
	go d.exportMetrics(d.ctx)
}

// exportMetrics exports the metrics periodically, not on each change: the node's status handler
// applies writes in any order, so an older value can land last and only a later write corrects it.
func (d *dataDispatcher) exportMetrics(ctx context.Context) {
	ticker := time.NewTicker(d.metricsPeriod)
	defer ticker.Stop()

	for {
		stalled := uint64(0)
		if d.stalled.Load() {
			stalled = 1
		}
		d.statusHandler.SetUInt64Value(core.MetricIndexerStalled, stalled)
		d.statusHandler.SetUInt64Value(core.MetricIndexerQueueLength, uint64(len(d.chanWorkItems)))
		d.statusHandler.SetUInt64Value(core.MetricIndexerQueueCapacity, uint64(cap(d.chanWorkItems)))

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (d *dataDispatcher) startWorker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			log.Debug("dispatcher's go routine is stopping...")
			return
		case wi := <-d.chanWorkItems:
			d.doWork(wi)
		}
	}
}

// Close stops the worker. Items not saved yet are lost, and Add no longer waits for room in the queue.
func (d *dataDispatcher) Close() error {
	d.cancelFunc()

	return nil
}

// Add will add a new item in queue. It waits while the queue is full, until the dispatcher is closed.
func (d *dataDispatcher) Add(item workItems.WorkItemHandler) {
	if check.IfNil(item) {
		log.Warn("dataDispatcher.Add nil item: will do nothing")
		return
	}

	select {
	case d.chanWorkItems <- item:
	case <-d.ctx.Done():
	}
}

func (d *dataDispatcher) doWork(wi workItems.WorkItemHandler) {
	reported := make(map[string]struct{}) // the rejected documents already logged
	for {
		err := wi.Save()
		d.reportStall(err, reported)
		if errors.Is(err, ErrBackOff) {
			log.Warn("dataDispatcher.doWork could not index item",
				"received back off:", err.Error())

			d.increaseBackOffTime()
			time.Sleep(d.backOffTime)

			continue
		}

		d.backOffTime = 0
		if err != nil {
			log.Warn("dataDispatcher.doWork could not index item (will retry)", "error", err.Error())
			time.Sleep(d.retryInterval)

			continue
		}

		return
	}

}

// reportStall tracks whether the indexer is stalled and logs the rejected documents not logged
// before. The stall ends when the item is saved: a temporary failure in between does not mean the
// documents were accepted.
func (d *dataDispatcher) reportStall(err error, reported map[string]struct{}) {
	if err == nil {
		if d.stalled.Swap(false) {
			log.Info("indexing resumed, Elasticsearch accepted what it had rejected")
		}
		return
	}

	var rejected *ErrDocumentsRejected
	if !errors.As(err, &rejected) {
		return
	}
	d.stalled.Store(true)

	unreported := make([]string, 0)
	reason := ""
	for _, document := range rejected.Documents {
		key := document.Index + "/" + document.ID
		if _, ok := reported[key]; ok {
			continue
		}
		reported[key] = struct{}{}
		if len(unreported) == 0 {
			reason = document.Reason
		}
		unreported = append(unreported, key)
	}
	if len(unreported) == 0 {
		return
	}

	log.Error("indexing has stopped: Elasticsearch rejected documents. "+
		"They are retried until accepted, and the node stops too once the indexer queue is full. "+
		"Fix the cause in Elasticsearch, do not restart the node: that loses the queued blocks",
		"documents", strings.Join(unreported, ", "),
		"first reason", reason,
		"queued", len(d.chanWorkItems),
		"queue capacity", cap(d.chanWorkItems),
		"error", err.Error(),
	)
}

func (d *dataDispatcher) increaseBackOffTime() {
	if d.backOffTime == 0 {
		d.backOffTime = backOffTime
		return
	}
	if d.backOffTime >= maxBackOff {
		return
	}

	d.backOffTime += d.backOffTime / 5
}

// IsInterfaceNil returns true if there is no value under the interface
func (d *dataDispatcher) IsInterfaceNil() bool {
	return d == nil
}
