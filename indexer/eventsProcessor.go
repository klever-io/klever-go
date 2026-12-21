package indexer

import (
	"errors"
	"fmt"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core/kapp"
	nodeData "github.com/klever-io/klever-go/data"
	indexerData "github.com/klever-io/klever-go/data/indexer"
	dataState "github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/indexer/data"
	"github.com/klever-io/klever-go/indexer/logsevents"
	"github.com/klever-io/klever-go/indexer/workItems"
	"github.com/klever-io/klever-go/tools/check"
)

type eventsProcessor struct {
	*txDatabaseProcessor
	indexer           Indexer
	parser            *dataParser
	kappsController   kapp.KAppController
	accountsDB        dataState.AccountsAdapter
	logsAndEventsProc LogsAndEventsHandler
}

func NewEventsProcessor(arguments ArgEventsProcessor) (*eventsProcessor, error) {
	err := checkArgEventsProcessor(arguments)
	if err != nil {
		return nil, err
	}

	// Reuses the same converter (bech32 addresses, hex topics/data) already used to
	// prepare logs for the Elasticsearch index, so a LOGS websocket event and its
	// Elasticsearch counterpart for the same block never drift in shape.
	logsAndEventsProc, err := logsevents.NewLogsAndEventsProcessor(logsevents.ArgsLogsAndEventsProcessor{
		PubKeyConverter: arguments.AddressPubkeyConverter,
		Marshalizer:     arguments.Marshalizer,
		Hasher:          arguments.Hasher,
	})
	if err != nil {
		return nil, err
	}

	ep := &eventsProcessor{
		txDatabaseProcessor: newTxDatabaseProcessor(
			arguments.Hasher,
			arguments.Marshalizer,
			arguments.AddressPubkeyConverter,
			arguments.ValidatorPubkeyConverter,
			false,
		),
		indexer: arguments.Indexer,
		parser: &dataParser{
			hasher:      arguments.Hasher,
			marshalizer: arguments.Marshalizer,
		},
		kappsController:   arguments.KAppController,
		accountsDB:        arguments.AccountsDB,
		logsAndEventsProc: logsAndEventsProc,
	}

	return ep, nil
}

func checkArgEventsProcessor(arguments ArgEventsProcessor) error {
	if check.IfNil(arguments.Marshalizer) {
		return common.ErrNilMarshalizer
	}
	if check.IfNil(arguments.Hasher) {
		return common.ErrNilHasher
	}
	if check.IfNil(arguments.AddressPubkeyConverter) {
		return ErrNilPubkeyConverter
	}
	if check.IfNil(arguments.ValidatorPubkeyConverter) {
		return ErrNilPubkeyConverter
	}
	return nil
}

func (ep *eventsProcessor) Enabled() bool {
	return UseEventQueue || ep.indexerEnabled()
}

func (ep *eventsProcessor) indexerEnabled() bool {
	return !check.IfNil(ep.indexer) && !ep.indexer.IsNilIndexer()
}

func (ep *eventsProcessor) SaveBlock(args *indexerData.ArgsSaveBlockData) {
	wsEnabled := UseEventQueue
	indexerEnabled := ep.indexerEnabled()
	if !wsEnabled && !indexerEnabled {
		return
	}

	// Prep runs here only when websocket subscribers need it. Otherwise
	// dataIndexer.SaveBlock preps through PrepareBlockData, still on the
	// commit goroutine, whenever the accounts index is enabled (KLR-68).
	// The dispatched account documents ride along in prepared.Accounts so
	// PrepareBlockData does not resolve those accounts a second time.
	if wsEnabled {
		prepared := ep.prepare(args)
		ep.dispatchBlockEvent(args)
		var txsMap map[string]*data.Transaction
		if prepared != nil {
			txsMap = prepared.TxsMap
			// Run unconditionally (not just when indexerEnabled): this sets
			// tx.HasLogs/HasOperations/SCAddresses/Status, which the websocket payload itself
			// reports, so a ws-only node and a ws+ES node emit the same payload for a block.
			// It runs here, before dispatchTransactionEvents, because the hub marshals these
			// structs on its own goroutines afterwards. The ScDeploys/AlteredSCs extraction
			// is Elasticsearch-only, so the elastic worker runs it on its own
			// detached copies (detachPreparedBlockData) instead of the commit goroutine
			// paying for it, with or without subscribers.
			ep.logsAndEventsProc.ExtractTransactionDataFromLogs(args.TransactionsPool, prepared.Txs)
			ep.dispatchTransactionEvents(prepared.Txs)
			prepared.Accounts = ep.dispatchAccountEventsFromAlteredAccounts(args.Header.GetTimestamp(), prepared.Altered.Accounts)
		}
		// Dispatched outside the prepared-only branch: a tx-prep failure must not silently
		// drop a block's logs, same as BLOCKS already ships regardless of prepare().
		ep.dispatchLogEvents(args.TransactionsPool, txsMap, args.Header.GetTimestamp())
		if indexerEnabled {
			args.Prepared = detachPreparedBlockData(prepared)
		}
	}

	if indexerEnabled {
		ep.indexer.SaveBlock(args)
	}
}

// detachPreparedBlockData gives the indexer its own transaction structs. The websocket hub
// marshals the prepared transactions on its own goroutines while the indexer worker runs
// ExtractDataFromLogs on them, which writes hasLogs, hasOperations, scAddresses and the
// status onto the same structs; sharing the pointers is an unsynchronized write against a
// concurrent read. The copies keep the websocket stream the snapshot it was prepared as.
// Accounts and AccountsKDA ride along unchanged: they were resolved on this goroutine for
// the websocket dispatch, and PrepareBlockData reuses that snapshot instead of resolving
// the accounts a second time. Nil in, nil out, so a block without transactions needs no
// special case.
func detachPreparedBlockData(prepared *data.PreparedBlockData) *data.PreparedBlockData {
	if prepared == nil {
		return nil
	}

	txs := make([]*data.Transaction, len(prepared.Txs))
	txsMap := make(map[string]*data.Transaction, len(prepared.TxsMap))
	byOriginal := make(map[*data.Transaction]*data.Transaction, len(prepared.Txs))
	for i, tx := range prepared.Txs {
		detached := *tx
		txs[i] = &detached
		byOriginal[tx] = &detached
	}
	for hash, tx := range prepared.TxsMap {
		if detached, ok := byOriginal[tx]; ok {
			txsMap[hash] = detached
			continue
		}
		detached := *tx
		txsMap[hash] = &detached
	}

	return &data.PreparedBlockData{
		Txs:         txs,
		TxsMap:      txsMap,
		Altered:     prepared.Altered,
		Accounts:    prepared.Accounts,
		AccountsKDA: prepared.AccountsKDA,
	}
}

func (ep *eventsProcessor) prepare(args *indexerData.ArgsSaveBlockData) *data.PreparedBlockData {
	if args.TransactionsPool == nil || len(args.TransactionsPool.Txs) == 0 {
		return nil
	}
	txs, txsMap, ad, err := ep.prepareTransactionsForDatabase(args.Header, args.TransactionsPool)
	if err != nil {
		log.Error("eventsProcessor.SaveBlock: prepare failed", "nonce", args.Header.GetNonce(), "error", err)
		return nil
	}
	return &data.PreparedBlockData{Txs: txs, TxsMap: txsMap, Altered: ad}
}

func (ep *eventsProcessor) dispatchBlockEvent(args *indexerData.ArgsSaveBlockData) {
	// byte-size to match SaveHeader's SizeTxs.
	txsSize := 0
	if args.TransactionsPool != nil {
		txsSize = workItems.ComputeSizeOfTxs(args.TransactionsPool)
	}

	serializedBlock, _, err := ep.parser.getSerializedElasticBlockAndHeaderHash(
		args.Header,
		args.Signer,
		txsSize,
		args.Validators,
	)
	if err != nil {
		log.Warn("eventsProcessor.dispatchBlockEvent", "error", err.Error())
		return
	}

	trySendEvent(Event{
		EvType:  BLOCKS,
		Message: serializedBlock,
	})
}

func (ep *eventsProcessor) dispatchTransactionEvents(txs []*data.Transaction) {
	if len(txs) == 0 {
		return
	}
	trySendEvent(Event{
		EvType:  USER_TRANSACTIONS,
		Message: txs,
	})
	trySendEvent(Event{
		EvType:  TRANSACTIONS,
		Message: txs,
	})
}

// dispatchLogEvents converts the block's raw smart-contract logs into the same shape
// already used for the Elasticsearch index (bech32 addresses, hex topics/data) and
// dispatches them as one LOGS event; the websocket hub fans each entry out by its
// contract address, same as it does per-account for ACCOUNTS. The conversion is not
// handed to the elastic worker: a queued work item would keep it in memory for as long
// as Elasticsearch stalls, so the worker converts the logs itself when it takes the job.
//
// The conversion runs on the block-commit goroutine, so it is gated on someone receiving
// it (see logsHaveReceiver): a block none of whose addresses has a LOGS subscriber is
// neither converted nor sent. The gate is a block-level yes/no and the hub still filters
// per entry: a false positive only costs a conversion, a false negative would starve a
// subscriber.
func (ep *eventsProcessor) dispatchLogEvents(pool *indexerData.Pool, txsMap map[string]*data.Transaction, blockTimestamp int64) {
	if pool == nil || len(pool.Logs) == 0 {
		return
	}
	if !ep.logsHaveReceiver(pool.Logs) {
		return
	}

	logsDB := ep.logsAndEventsProc.PrepareLogsForDB(pool.Logs, txsMap, blockTimestamp)
	if len(logsDB) == 0 {
		return
	}

	trySendEvent(Event{
		EvType:  LOGS,
		Message: logsDB,
	})
}

// logsHaveReceiver reports whether converting logs would reach anyone, per the installed
// LogsSubscriberChecker: no checker (no hub wired) converts everything; a closed or empty
// hub skips without encoding anything; a mirror that takes every entry converts; otherwise
// the block converts only if one of its fan-out addresses has a LOGS subscriber.
func (ep *eventsProcessor) logsHaveReceiver(logs []*nodeData.LogData) bool {
	checker := GetLogsSubscriberChecker()
	if checker == nil {
		return true
	}
	if !checker.HasLogsSubscriberOrMirror() {
		return false
	}
	if checker.MirrorsLogs() {
		return true
	}
	return ep.anyLogAddressSubscribed(checker, logs)
}

// anyLogAddressSubscribed walks the addresses the hub fans each converted entry out to (see
// logEntryAddresses in the websocket package): the log's address plus every non-empty event
// address, so deploy/init and nested-contract events reach a subscriber of the event's
// contract. It stops at the first subscribed address. checked holds the raw addresses
// already looked up, so each distinct one is encoded at most once per block.
func (ep *eventsProcessor) anyLogAddressSubscribed(checker LogsSubscriberChecker, logs []*nodeData.LogData) bool {
	checked := make(map[string]struct{})
	for _, txLog := range logs {
		if txLog == nil || check.IfNil(txLog.LogHandler) {
			continue
		}
		if ep.logHandlerSubscribed(checker, txLog.LogHandler, checked) {
			return true
		}
	}
	return false
}

// logHandlerSubscribed checks one log's fan-out addresses. The log address is checked even
// when empty, as the hub keeps it; an event without an address is skipped, as the hub
// drops it.
func (ep *eventsProcessor) logHandlerSubscribed(checker LogsSubscriberChecker, logHandler nodeData.LogHandler, checked map[string]struct{}) bool {
	if ep.addressSubscribed(checker, logHandler.GetAddress(), checked) {
		return true
	}
	for _, event := range logHandler.GetLogEvents() {
		if check.IfNil(event) || len(event.GetAddress()) == 0 {
			continue
		}
		if ep.addressSubscribed(checker, event.GetAddress(), checked) {
			return true
		}
	}
	return false
}

// addressSubscribed encodes raw the way PrepareLogsForDB does and asks the checker about
// it, unless raw was already checked for this block (and so had no subscriber). An empty
// address encodes to "" without calling the converter, which would only log a size warning.
func (ep *eventsProcessor) addressSubscribed(checker LogsSubscriberChecker, raw []byte, checked map[string]struct{}) bool {
	key := string(raw)
	if _, done := checked[key]; done {
		return false
	}
	checked[key] = struct{}{}

	encoded := ""
	if len(raw) > 0 {
		encoded = ep.addressPubkeyConverter.Encode(raw)
	}
	return checker.HasLogsSubscriber(encoded)
}

// dispatchAccountEventsFromAlteredAccounts uses GetExistingAccount so that
// addresses with no persisted state (e.g. ZeroAddress) are silently dropped
// rather than broadcast as empty ghost accounts. It returns the dispatched
// documents; the map is shared with the websocket hub and must not be written.
func (ep *eventsProcessor) dispatchAccountEventsFromAlteredAccounts(blockTimestamp int64, alteredAccounts data.AlteredAccountsHandler) map[string]*data.AccountInfo {
	if check.IfNil(ep.accountsDB) || alteredAccounts.Len() == 0 {
		return nil
	}

	accountsMap := make(map[string]*data.AccountInfo, alteredAccounts.Len())
	for address := range alteredAccounts.GetAll() {
		info, err := ep.buildAlteredAccountInfo(address, blockTimestamp)
		if err != nil {
			log.Warn("eventsProcessor.dispatchAccountEventsFromAlteredAccounts", "address", address, "error", err)
			continue
		}
		if info == nil {
			continue
		}
		accountsMap[info.Address] = info
	}

	dispatchAccountEvents(accountsMap)

	return accountsMap
}

// buildAlteredAccountInfo resolves an altered address into an AccountInfo.
// Returns (nil, nil) when the account doesn't exist — a normal no-op skip.
func (ep *eventsProcessor) buildAlteredAccountInfo(address string, blockTimestamp int64) (*data.AccountInfo, error) {
	addrBytes, err := ep.addressPubkeyConverter.Decode(address)
	if err != nil {
		return nil, fmt.Errorf("decode address: %w", err)
	}

	accountHandler, err := ep.accountsDB.GetExistingAccount(addrBytes)
	if err != nil {
		if errors.Is(err, common.ErrAccNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("load account: %w", err)
	}

	userAccount, ok := accountHandler.(dataState.UserAccountHandler)
	if !ok {
		return nil, fmt.Errorf("account is not a UserAccountHandler")
	}

	return buildAccountInfo(ep.addressPubkeyConverter, ep.kappsController, userAccount, blockTimestamp)
}

func (ep *eventsProcessor) RevertIndexedBlock(header nodeData.HeaderHandler) {
	if !ep.indexerEnabled() {
		return
	}
	ep.indexer.RevertIndexedBlock(header)
}

func (ep *eventsProcessor) SaveValidatorsRating(validators []kapp.ValidatorAccountInfoHandler) {
	if !ep.indexerEnabled() {
		return
	}
	ep.indexer.SavePeersAccounts(validators)
}

func (ep *eventsProcessor) SaveEpochInfo(epoch uint32, validators []kapp.ValidatorAccountInfoHandler) {
	if !ep.indexerEnabled() {
		return
	}
	ep.indexer.SaveEpochInfo(epoch, validators)
}

func (ep *eventsProcessor) UpdateProposalsAndParameters(proposalIDs []string) {
	if !ep.indexerEnabled() {
		return
	}
	ep.indexer.UpdateProposalsAndParameters(proposalIDs)
}

func (ep *eventsProcessor) SaveAccounts(blockTimestamp int64, acc []dataState.UserAccountHandler) {
	if UseEventQueue && len(acc) > 0 {
		accountsMap := make(map[string]*data.AccountInfo, len(acc))
		for _, userAccount := range acc {
			info, err := buildAccountInfo(ep.addressPubkeyConverter, ep.kappsController, userAccount, blockTimestamp)
			if err != nil {
				log.Warn("eventsProcessor.SaveAccounts", "error", err.Error())
				continue
			}
			accountsMap[info.Address] = info
		}
		dispatchAccountEvents(accountsMap)
	}

	if !ep.indexerEnabled() {
		return
	}
	ep.indexer.SaveAccounts(blockTimestamp, acc)
}

func (ep *eventsProcessor) IsInterfaceNil() bool {
	return ep == nil
}
