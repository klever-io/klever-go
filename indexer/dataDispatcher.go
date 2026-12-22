package indexer

import (
	"context"
	"errors"
	"time"

	logger "github.com/klever-io/klever-go-logger"
	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/indexer/workItems"
	"github.com/klever-io/klever-go/tools/check"
)

var log = logger.GetOrCreate("core/indexer")

const durationBetweenErrorRetry = time.Second * 3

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
	chanWorkItems chan workItems.WorkItemHandler
	statusHandler core.AppStatusHandler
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

	dd := &dataDispatcher{
		retryInterval: durationBetweenErrorRetry,
		chanWorkItems: make(chan workItems.WorkItemHandler, cacheSize),
		statusHandler: statusHandler,
	}

	statusHandler.SetUInt64Value(core.MetricIndexerStalled, 0)
	statusHandler.SetUInt64Value(core.MetricIndexerQueueCapacity, uint64(cacheSize))
	dd.reportQueueLength()

	return dd, nil
}

// StartIndexData will start index data in database
func (d *dataDispatcher) StartIndexData() {
	var ctx context.Context
	ctx, d.cancelFunc = context.WithCancel(context.Background())

	go d.startWorker(ctx)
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

// Close will close the endless running go routine
func (d *dataDispatcher) Close() error {
	if d.cancelFunc != nil {
		d.cancelFunc()
	}

	return nil
}

// Add will add a new item in queue
func (d *dataDispatcher) Add(item workItems.WorkItemHandler) {
	if check.IfNil(item) {
		log.Warn("dataDispatcher.Add nil item: will do nothing")
		return
	}

	d.chanWorkItems <- item
	d.reportQueueLength()
}

func (d *dataDispatcher) reportQueueLength() {
	d.statusHandler.SetUInt64Value(core.MetricIndexerQueueLength, uint64(len(d.chanWorkItems)))
}

func (d *dataDispatcher) doWork(wi workItems.WorkItemHandler) {
	rejected := make(map[string]struct{}) // the documents already reported
	for {
		d.reportQueueLength()

		err := wi.Save()
		d.reportStall(err, rejected)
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

// reportStall sets the stall metric and logs each rejected document once. The stall ends when the
// item is saved: a temporary failure in between does not mean the document was accepted.
func (d *dataDispatcher) reportStall(err error, reported map[string]struct{}) {
	if err == nil {
		if len(reported) > 0 {
			d.statusHandler.SetUInt64Value(core.MetricIndexerStalled, 0)
			log.Info("indexing resumed, Elasticsearch accepted what it had rejected")
		}
		return
	}

	var rejected *ErrDocumentRejected
	if !errors.As(err, &rejected) {
		return
	}
	// a retry rebuilds the request in a different order, so the first rejected document can change
	document := rejected.Index + "/" + rejected.ID
	if _, ok := reported[document]; ok {
		return
	}
	reported[document] = struct{}{}

	d.statusHandler.SetUInt64Value(core.MetricIndexerStalled, 1)
	log.Error("indexing has stopped: Elasticsearch rejected a document. "+
		"It is retried until accepted, and the node stops too once the indexer queue is full. "+
		"Fix the cause in Elasticsearch, do not restart the node: that loses the queued blocks",
		"index", rejected.Index,
		"id", rejected.ID,
		"reason", rejected.Reason,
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
