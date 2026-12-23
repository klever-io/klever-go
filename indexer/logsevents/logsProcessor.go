package logsevents

import (
	"encoding/hex"
	"sort"
	"strings"
	"time"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/crypto/hashing"
	nodeData "github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/indexer"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/indexer/converters"
	"github.com/klever-io/klever-go/indexer/data"
	"github.com/klever-io/klever-go/tools/check"
	"github.com/klever-io/klever-go/tools/marshal"
)

type logsData struct {
	timestamp int64
	txsMap    map[string]*data.Transaction
	scDeploys map[string][]*data.ScDeployInfo
	alteredSC data.AlteredSmartContractsHandler
	// encodedSC caches raw contract address -> bech32 for one extract call, so a contract
	// repeated across a block's logs is encoded once. It lives in logsData, which
	// newLogsData rebuilds per call, so it never grows across blocks.
	encodedSC map[string]string
}

// ArgsLogsAndEventsProcessor  holds all dependencies required to create new instances of logsAndEventsProcessor
type ArgsLogsAndEventsProcessor struct {
	PubKeyConverter core.PubkeyConverter
	Marshalizer     marshal.Marshalizer
	Hasher          hashing.Hasher
}

type logsAndEventsProcessor struct {
	hasher          hashing.Hasher
	pubKeyConverter core.PubkeyConverter
	// eventsProcessors is the full set (scDeploy/scInvocation extraction, plus the cheap
	// informative-status tracking); lightweightProcessors holds only the latter. Kept as
	// two slices sharing the same informativeLogsProcessor instance, rather than filtering
	// eventsProcessors per call, so ExtractTransactionDataFromLogs never even reaches the
	// scDeploy/scInvocation processors' address-decoding of contract-controlled event
	// topics — those results (ScDeploys/AlteredSCs) are Elasticsearch-only and unused by
	// the websocket payload, so paying their cost when no indexer will consume them is
	// pure waste, and on malformed/adversarial topics a real (if bounded) one.
	eventsProcessors      []eventsProcessor
	lightweightProcessors []eventsProcessor

	logsData *logsData
}

// ExtractDataFromLogs extracts data from the provided logs and events: the per-tx fields
// (see ExtractTransactionDataFromLogs) plus the ScDeploys/AlteredSCs the Elasticsearch
// indexer stores.
func (lep *logsAndEventsProcessor) ExtractDataFromLogs(
	pool *indexer.Pool,
	txs []*data.Transaction,
	timestamp int64,
) *data.PreparedLogsResults {
	return lep.extractDataFromLogs(lep.eventsProcessors, pool, txs, timestamp)
}

// ExtractTransactionDataFromLogs sets only the per-tx fields the logs determine
// (HasLogs/HasOperations/SCAddresses, and Status via informativeLogsProcessor), which the
// websocket payload reports. It skips the scDeploy/scInvocation processors, whose
// ScDeploys/AlteredSCs only the Elasticsearch indexer consumes.
func (lep *logsAndEventsProcessor) ExtractTransactionDataFromLogs(
	pool *indexer.Pool,
	txs []*data.Transaction,
) {
	lep.extractDataFromLogs(lep.lightweightProcessors, pool, txs, 0)
}

func (lep *logsAndEventsProcessor) extractDataFromLogs(
	procs []eventsProcessor,
	pool *indexer.Pool,
	txs []*data.Transaction,
	timestamp int64,
) *data.PreparedLogsResults {
	lep.logsData = newLogsData(timestamp, txs)

	for _, txLog := range pool.Logs {
		if txLog == nil || check.IfNil(txLog.LogHandler) {
			continue
		}

		txHashHexEncoded := hex.EncodeToString([]byte(txLog.TxHash))

		events := txLog.GetLogEvents()
		lep.processEvents(procs, txHashHexEncoded, txLog.GetAddress(), events)

		tx, ok := lep.logsData.txsMap[txHashHexEncoded]
		if ok {
			tx.HasLogs = true
			tx.SCAddresses = lep.smartContractAddresses(tx.SCAddresses, txLog.GetAddress(), events)
			continue
		}
	}

	return &data.PreparedLogsResults{
		ScDeploys:  lep.logsData.scDeploys,
		AlteredSCs: lep.logsData.alteredSC,
	}
}

// smartContractAddresses returns the distinct smart contracts that took part in a
// transaction, bech32 encoded and sorted, merged into whatever an earlier log of the same
// transaction already contributed. The log's own address is the contract the transaction
// invoked; each event's address is the contract that emitted it, which differs from the
// log's address inside an inner call and is how a contract reached through another
// contract gets listed. Wallets are left out, and so is the empty system address, which
// IsSmartContractAddress accepts through its IsEmptyAddress branch. Nil when nothing
// qualifies, so the field stays off the document.
//
// This runs in the events loop rather than as an eventsProcessor on purpose: processEvent
// returns on the first processor that reports an event as processed, so a processor keyed
// on the same identifiers as an existing one would either shadow it or be shadowed by it.
func (lep *logsAndEventsProcessor) smartContractAddresses(
	existing []string,
	logAddress []byte,
	events []transaction.EventHandler,
) []string {
	// Allocated on the first qualifying address: most logs belong to plain transfers and
	// name no contract at all, and this runs once per log of every block.
	var seen map[string]struct{}
	add := func(encoded string) {
		if seen == nil {
			seen = make(map[string]struct{}, len(existing)+2)
			for _, address := range existing {
				seen[address] = struct{}{}
			}
		}
		seen[encoded] = struct{}{}
	}
	addIfContract := func(address []byte) {
		if core.IsEmptyAddress(address) || !core.IsSmartContractAddress(address) {
			return
		}
		add(lep.encodeContract(address))
	}

	addIfContract(logAddress)
	for _, event := range events {
		if check.IfNil(event) {
			continue
		}
		addIfContract(event.GetAddress())
	}

	if len(seen) == 0 {
		return existing
	}

	addresses := make([]string, 0, len(seen))
	for address := range seen {
		addresses = append(addresses, address)
	}
	sort.Strings(addresses)

	return addresses
}

func newLogsData(
	timestamp int64,
	txs []*data.Transaction,
) *logsData {
	ld := &logsData{}

	ld.txsMap = converters.ConvertTxsSliceIntoMap(txs)
	ld.timestamp = timestamp
	ld.scDeploys = make(map[string][]*data.ScDeployInfo)
	ld.alteredSC = data.NewAlteredSmartContracts()
	ld.encodedSC = make(map[string]string)

	return ld
}

func (lep *logsAndEventsProcessor) processEvents(procs []eventsProcessor, logHash string, logAddress []byte, events []transaction.EventHandler) {
	for _, event := range events {
		if check.IfNil(event) {
			continue
		}

		lep.processEvent(procs, logHash, logAddress, event)
	}

}

func (lep *logsAndEventsProcessor) processEvent(procs []eventsProcessor, logHashHexEncoded string, logAddress []byte, event transaction.EventHandler) {
	for _, proc := range procs {
		res := proc.processEvent(&argsProcessEvent{
			event:            event,
			txHashHexEncoded: logHashHexEncoded,
			logAddress:       logAddress,
			timestamp:        lep.logsData.timestamp,
			scDeploys:        lep.logsData.scDeploys,
			txs:              lep.logsData.txsMap,
			alteredSC:        lep.logsData.alteredSC,
		})

		tx, ok := lep.logsData.txsMap[logHashHexEncoded]
		if ok {
			tx.HasOperations = true
			continue
		}

		if res.processed {
			return
		}
	}
}

// PrepareLogsForDB will prepare logs for database
func (lep *logsAndEventsProcessor) PrepareLogsForDB(
	logsAndEvents []*nodeData.LogData,
	txsMap map[string]*data.Transaction,
	timestamp int64,
) []*data.Logs {
	logs := make([]*data.Logs, 0, len(logsAndEvents))

	for _, txLog := range logsAndEvents {
		if txLog == nil || check.IfNil(txLog.LogHandler) {
			continue
		}

		logHex := hex.EncodeToString([]byte(txLog.TxHash))
		// tx is nil on a txsMap miss; prepareLogsForDB degrades Caller/Status/ResultCode
		// to their zero values in that case, same as the existing Caller behavior.
		tx := txsMap[string(txLog.TxHash)]

		logs = append(logs, lep.prepareLogsForDB(logHex, txLog.LogHandler, timestamp, tx))
	}

	return logs
}

func (lep *logsAndEventsProcessor) prepareLogsForDB(
	logHashHex string,
	logHandler nodeData.LogHandler,
	timestamp int64,
	tx *data.Transaction,
) *data.Logs {
	events := logHandler.GetLogEvents()
	logsDB := &data.Logs{
		ID:         logHashHex,
		Address:    lep.pubKeyConverter.Encode(logHandler.GetAddress()),
		ContractID: logHandler.GetContractID(),
		Timestamp:  time.Duration(timestamp),
		Events:     make([]*data.Event, 0, len(events)),
	}
	if tx != nil {
		// Status/ResultCode let a subscriber tell a log produced by a reverted/failed
		// transaction apart from one whose effects actually committed (a tx can still
		// generate SC logs on its error path, see processIfErrorWithAddedLogs).
		logsDB.Caller = tx.Sender
		// Lowercased to match the "success"/"fail" the transactions index uses; the
		// informativeLogs override writes the enum's own casing. That override cannot fire
		// in production today (writeLog/signalError are protected function names in the VM,
		// see kvm/vmhost/contexts/validator.go), so the lowercasing is defensive.
		logsDB.Status = strings.ToLower(tx.Status)
		logsDB.ResultCode = tx.ResultCode
	}

	for idx, event := range events {
		if check.IfNil(event) {
			continue
		}

		topics := make([]string, 0, len(event.GetTopics()))
		for _, topic := range event.GetTopics() {
			topics = append(topics, hex.EncodeToString(topic))
		}
		logData := make([]string, 0, len(event.GetData()))
		for _, d := range event.GetData() {
			logData = append(logData, hex.EncodeToString(d))
		}

		logsDB.Events = append(logsDB.Events, &data.Event{
			Address:     lep.pubKeyConverter.Encode(event.GetAddress()),
			Identifier:  string(event.GetIdentifier()),
			Topics:      topics,
			Data:        logData,
			Order:       idx,
			IsSystemLog: event.GetIsSystemLog(),
		})

	}

	return logsDB
}

type argsProcessEvent struct {
	txHashHexEncoded string
	scDeploys        map[string][]*data.ScDeployInfo
	txs              map[string]*data.Transaction
	event            transaction.EventHandler
	timestamp        int64
	logAddress       []byte
	alteredSC        data.AlteredSmartContractsHandler
}

type argOutputProcessEvent struct {
	processed bool
}

type eventsProcessor interface {
	processEvent(args *argsProcessEvent) argOutputProcessEvent
}

// NewLogsAndEventsProcessor will create a new instance for the logsAndEventsProcessor
func NewLogsAndEventsProcessor(args ArgsLogsAndEventsProcessor) (*logsAndEventsProcessor, error) {
	err := checkArgsLogsAndEventsProcessor(args)
	if err != nil {
		return nil, err
	}

	eventsProcessors, lightweightProcessors := createEventsProcessors(args)

	return &logsAndEventsProcessor{
		pubKeyConverter:       args.PubKeyConverter,
		eventsProcessors:      eventsProcessors,
		lightweightProcessors: lightweightProcessors,
		hasher:                args.Hasher,
	}, nil
}

func checkArgsLogsAndEventsProcessor(args ArgsLogsAndEventsProcessor) error {
	if check.IfNil(args.PubKeyConverter) {
		return common.ErrNilPubkeyConverter
	}
	if check.IfNil(args.Marshalizer) {
		return common.ErrNilMarshalizer
	}
	if check.IfNil(args.Hasher) {
		return common.ErrNilHasher
	}

	return nil
}

// createEventsProcessors returns the full processor set and, sharing the same
// informativeLogsProcessor instance, a lightweight subset used when the caller won't
// consume ScDeploys/AlteredSCs (ExtractTransactionDataFromLogs).
func createEventsProcessors(args ArgsLogsAndEventsProcessor) (full, lightweight []eventsProcessor) {
	scDeploysProc := newSCDeploysProcessor(args.PubKeyConverter)
	scInvocationsProc := newSCInvocationsProcessor(args.PubKeyConverter)
	informativeProc := newInformativeLogsProcessor()

	full = []eventsProcessor{
		scDeploysProc,
		scInvocationsProc,
		informativeProc,
	}
	lightweight = []eventsProcessor{
		informativeProc,
	}

	return full, lightweight
}

// encodeContract returns the bech32 form of a contract address, encoding each distinct
// address once per call and serving repeats from the per-call cache.
func (lep *logsAndEventsProcessor) encodeContract(address []byte) string {
	encoded, ok := lep.logsData.encodedSC[string(address)]
	if !ok {
		encoded = lep.pubKeyConverter.Encode(address)
		lep.logsData.encodedSC[string(address)] = encoded
	}
	return encoded
}
