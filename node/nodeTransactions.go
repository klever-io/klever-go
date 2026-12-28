package node

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/klever-io/klever-go/kapps"
	"github.com/klever-io/klever-go/network/api/models"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/process/kda/kdautils"
	"github.com/klever-io/klever-go/data/api"
	"github.com/klever-io/klever-go/data/retriever"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/indexer"
	indexerData "github.com/klever-io/klever-go/indexer/data"
	"github.com/klever-io/klever-go/tools"
	"github.com/klever-io/klever-go/tools/check"
)

// GetTransaction gets the transaction based on the given hash. It will search in the cache and the storage and
// will return the transaction in a format which can be respected by all types of transactions (normal, reward or unsigned)
func (n *Node) GetTransaction(txHash string, withResults bool) (*api.Transaction, error) {
	hash, err := hex.DecodeString(txHash)
	if err != nil {
		return nil, err
	}

	// Committed storage first: a committed tx may still be pooled until
	// removeTxsFromPools runs, and only a storage hit reports on-chain.
	stx, errStorage := n.getTransactionFromStorage(hash)
	if errStorage != nil {
		tx, err := n.optionallyGetTransactionFromPool(hash)
		if err != nil {
			return nil, err
		}

		if tx == nil {
			return nil, errStorage
		}

		return n.prepareNormalTx(tx, api.TRANSACTION_STATUS_PENDING)
	}

	if withResults && stx.ResultCode != transaction.Transaction_AccountError {
		// check if any contract has SC txs
		for _, c := range stx.RawData.Contract {
			if c.Type == transaction.TXContract_SmartContractType {
				// skip error
				stx.Logs, _ = n.getLogsFromStorage(hash)
				break
			}
		}

	}

	return stx, nil
}

// TXPool gets the transaction list from mem pool
func (n *Node) TXPool(sender string, page int, pageSize int) ([]*api.Transaction, int, error) {
	var data []interface{}
	var total int

	txsPool := n.dataPool.Transactions()

	if len(sender) > 0 {
		addr, err := n.addressPubkeyConverter.Decode(sender)
		if err != nil {
			return nil, 0, err
		}
		data, total = txsPool.GetSenderPaginated("0", addr, page, pageSize)
	} else {
		data, total = txsPool.GetPaginated("0", page, pageSize)
	}

	txs := make([]*api.Transaction, 0, len(data))
	for _, txObj := range data {
		if txObj == nil {
			continue
		}
		tx, ok := txObj.(*transaction.Transaction)
		if !ok || tx == nil {
			continue
		}
		apiTx, err := n.prepareNormalTx(tx, api.TRANSACTION_STATUS_PENDING)
		if err != nil {
			continue
		}
		txs = append(txs, apiTx)
	}

	return txs, total, nil
}

// Helper function to validate transaction inputs
func (n *Node) validateTransactionInputs(base *transaction.TXBaseInfo, contracts []json.RawMessage) error {
	if check.IfNil(n.addressPubkeyConverter) {
		return common.ErrNilPubkeyConverter
	}
	if check.IfNil(n.accounts) {
		return common.ErrNilAccountsAdapter
	}
	if len(base.Sender) != n.encodedAddressLength {
		return fmt.Errorf("%w for sender", common.ErrInvalidAddressLength)
	}
	if len(base.SenderUsername) > core.MaxUserNameLength {
		return common.ErrInvalidSenderUsernameLength
	}

	totalSize := 0
	for _, slice := range base.DataField {
		totalSize += len(slice)
	}
	if totalSize > core.MaxDataSize {
		return common.ErrDataFieldTooBig
	}

	if len(contracts) == 0 || len(contracts) > core.MaxLengthOfContracts {
		return common.ErrInvalidContract
	}

	return nil
}

// Helper function to create the base transaction
func (n *Node) createBaseTransaction(base *transaction.TXBaseInfo, senderAddress []byte) (*transaction.Transaction, error) {
	tx := transaction.NewBaseTransaction(senderAddress, base.Nonce, base.DataField, 0, 0)
	err := tx.SetChainID(n.chainID)
	if err != nil {
		return nil, err
	}
	tx.RawData.PermissionID = base.PermID
	tx.RawData.Version = n.minTransactionVersion

	return tx, nil
}

// requestContractType is the type a contract of a request names, or the request's own type
func requestContractType(txType uint32, contract json.RawMessage) (uint32, error) {
	var info models.ContractInfo
	if err := json.Unmarshal(contract, &info); err != nil {
		return 0, err
	}
	if info.ContractType != nil {
		return *info.ContractType, nil
	}

	return txType, nil
}

// checkPermissionLimits applies the limits of permission updates to all the contracts of a request
// before any of them is added. An error in a contract is left to the loop that adds them.
func (n *Node) checkPermissionLimits(txType uint32, contracts []json.RawMessage) error {
	var updates []json.RawMessage
	for _, c := range contracts {
		contractType, err := requestContractType(txType, c)
		if err == nil && contractType == uint32(transaction.TXContract_UpdateAccountPermissionContractType) {
			updates = append(updates, c)
		}
	}

	return transaction.CheckPermissionLimits(updates, n.forkController)
}

// Helper function to add contracts to the transaction
func (n *Node) addContractsToTransaction(
	tx *transaction.Transaction,
	txType uint32,
	base *transaction.TXBaseInfo,
	contracts []json.RawMessage,
	activeParameters map[int32]*kapps.Parameter,
	senderAddress []byte,
) error {
	if err := n.checkPermissionLimits(txType, contracts); err != nil {
		return err
	}

	for _, c := range contracts {
		contractType, err := requestContractType(txType, c)
		if err != nil {
			return err
		}

		txArgs := transaction.TXArgs{
			Type:             contractType,
			Sender:           senderAddress,
			Data:             base.DataField,
			Contract:         c,
			NodeHelper:       n,
			ActiveParameters: activeParameters,
		}

		if err := tx.AddTransaction(txArgs); err != nil {
			return err
		}
	}

	return nil
}

// Helper function to compute transaction fees
func (n *Node) computeTransactionFees(tx *transaction.Transaction, base *transaction.TXBaseInfo) (*transaction.FeesResponse, error) {
	cost, err := n.feeHandler.ComputeTransactionCost(tx, true)
	if err != nil {
		return nil, err
	}

	fees := &transaction.FeesResponse{
		CostResponse: cost,
	}

	// Add up estimated gas into BandwidthFee
	if fees.GasMultiplier > 0 && fees.GasEstimated > 0 {
		// Add safe gas margin
		value := fees.GasEstimated + fees.SafetyMargin
		value = value / fees.GasMultiplier
		if value > math.MaxInt64 {
			return nil, common.ErrEstimateGasTooBig
		}

		// Add FreeBandwidth to BandwidthFee to cover SC execution costs
		fees.BandwidthFee, err = tools.SafeAddI64(fees.BandwidthFee, value)
		if err != nil {
			return nil, err
		}
	}

	signatureFee, err := n.computeSignatureFee(tx)
	if err != nil {
		return nil, err
	}
	fees.BandwidthFee, err = tools.SafeAddI64(fees.BandwidthFee, signatureFee)
	if err != nil {
		return nil, err
	}

	// Compute KDAFee if any
	if len(base.KDAFee) > 0 && base.KDAFee != string(kdautils.KLVIdentifier) {
		fees.KDAFees = &transaction.Transaction_KDAFee{
			KDA: []byte(base.KDAFee),
		}

		totalFees := fees.BandwidthFee + fees.KAppFee

		// Check if KDA has a fee pool set
		kdaAmount, err := n.kappController.GetKDAFeesPoolKApp().ComputeUncached(totalFees, fees.KDAFees)
		if err != nil {
			return nil, err
		}

		if kdaAmount <= 0 {
			return nil, common.ErrAssetPoolAmountError
		}

		fees.KDAFees.Amount = kdaAmount
	}

	return fees, nil
}

// computeSignatureFee is the fee for the post-quantum signatures the sender's permission can need,
// as block processing charges it. An account that doesn't exist yet, or a permission it doesn't
// hold, pays nothing here: the first has only the default ed25519 owner, and the second fails in
// processing whatever the fee.
func (n *Node) computeSignatureFee(tx *transaction.Transaction) (int64, error) {
	if check.IfNil(n.accounts) {
		return 0, common.ErrNilAccountsAdapter
	}

	accountHandler, err := n.accounts.GetExistingAccount(tx.GetSender())
	if err != nil {
		if errors.Is(err, common.ErrAccNotFound) {
			return 0, nil
		}
		return 0, err
	}

	account, ok := n.castAccountToUserAccount(accountHandler)
	if !ok {
		return 0, nil
	}

	permission, _, err := account.GetPermission(tx.GetRawData().GetPermissionID())
	if err != nil {
		return 0, nil
	}

	return n.feeHandler.ComputeSignatureFee(permission)
}

// Helper function to compute transaction fees and set fees to the transaction
func (n *Node) computeAndSetTransactionFees(tx *transaction.Transaction, base *transaction.TXBaseInfo) error {
	cost, err := n.computeTransactionFees(tx, base)
	if err != nil {
		return err
	}

	tx.RawData.BandwidthFee = cost.BandwidthFee
	tx.RawData.KAppFee = cost.KAppFee
	tx.RawData.KDAFee = cost.KDAFees

	return nil
}

func (n *Node) computeTransactionHash(tx *transaction.Transaction) ([]byte, error) {
	txHash, err := tools.CalculateHash(n.internalMarshalizer, n.hasher, tx.GetRaw())
	if err != nil {
		return nil, err
	}

	return txHash, nil
}

// CreateTransaction will return a transaction from all the required fields
func (n *Node) CreateTransaction(
	txType uint32,
	base *transaction.TXBaseInfo,
	contracts []json.RawMessage,
	skipValidate bool,
) (*transaction.Transaction, []byte, error) {
	if err := n.validateTransactionInputs(base, contracts); err != nil {
		return nil, nil, err
	}

	senderAddress, err := n.addressPubkeyConverter.Decode(base.Sender)
	if err != nil {
		return nil, nil, common.ErrBech32ConvertError
	}

	tx, err := n.createBaseTransaction(base, senderAddress)
	if err != nil {
		return nil, nil, err
	}

	activeParameters, err := n.GetProposalParameters()
	if err != nil {
		return nil, nil, err
	}

	if err := n.addContractsToTransaction(tx, txType, base, contracts, activeParameters, senderAddress); err != nil {
		return nil, nil, err
	}

	if err := n.computeAndSetTransactionFees(tx, base); err != nil {
		return tx, nil, err
	}

	// Optionally skip validation and return transaction (only for estimate fee)
	if skipValidate {
		return tx, nil, nil
	}

	// review validation
	if err := n.ValidateTransaction(tx, false); err != nil {
		return tx, nil, err
	}

	txHash, err := n.computeTransactionHash(tx)
	if err != nil {
		return tx, nil, err
	}

	return tx, txHash, nil

}

// EstimateTransactionFees will return a transaction with estimated fees
func (n *Node) EstimateTransactionFees(tx *transaction.Transaction) (*transaction.FeesResponse, error) {
	if tx.IsInterfaceNil() {
		return nil, common.ErrNilTransaction
	}

	txRawData := tx.GetRawData()
	if txRawData == nil {
		return nil, common.ErrNilRawTransaction
	}
	// a nil contract would be dereferenced while computing the fees
	for _, contract := range txRawData.Contract {
		if contract == nil {
			return nil, common.ErrInvalidContract
		}
	}

	sender := n.addressPubkeyConverter.Encode(tx.GetSender())

	base := &transaction.TXBaseInfo{
		Sender:    sender,
		Nonce:     tx.GetNonce(),
		DataField: tx.GetData(),
		PermID:    txRawData.GetPermissionID(),
		KDAFee:    string(txRawData.GetKDAFee().GetKDA()),
	}

	var contracts []json.RawMessage
	for _, c := range tx.GetContracts() {
		contracts = append(contracts, []byte(c.String()))
	}

	if err := n.validateTransactionInputs(base, contracts); err != nil {
		return nil, err
	}

	fees, err := n.computeTransactionFees(tx, base)
	if err != nil {
		return nil, err
	}

	return fees, nil
}

// DecodeTransaction sends the provided transaction to the network
func (n *Node) DecodeTransaction(tx *transaction.Transaction) (*indexerData.Transaction, error) {
	if tx.IsInterfaceNil() {
		return nil, common.ErrNilTransaction
	}
	if tx.GetRawData() == nil {
		return nil, common.ErrNilRawTransaction
	}
	if len(tx.RawData.Contract) > core.MaxLengthOfContracts {
		return nil, common.ErrInvalidContract
	}
	for _, contract := range tx.RawData.Contract {
		if contract == nil {
			return nil, common.ErrInvalidContract
		}
	}
	// the chain accepts at most this many signatures in either field; the body is caller-controlled,
	// and every entry, even an empty one, would add a signer to the response
	if len(tx.Signature) > core.MaxPermissionSigners || len(tx.Signatures) > core.MaxPermissionSigners {
		return nil, common.ErrExceedsMaxSignatures
	}

	// the body is caller-controlled, so wrong-size addresses must not reach the
	// converter's per-call warning and stack trace
	addressConverter := &quietPubkeyConverter{PubkeyConverter: n.addressPubkeyConverter}
	// the transaction is not in a block yet: it would be processed under the fork as it is now
	pqSigners := !check.IfNil(n.forkController) && n.forkController.PQSignaturesV1()
	cp, err := indexer.NewCommonProcessor(addressConverter, n.validatorPubkeyConverter, pqSigners)
	if err != nil {
		return nil, err
	}

	var parsedData []string
	for _, d := range tx.RawData.Data {
		parsedData = append(parsedData, hex.EncodeToString(d))
	}

	signature, signatures := indexer.TransactionSignatures(addressConverter, tx)
	decodedTX := &indexerData.Transaction{
		Sender:       addressConverter.Encode(tx.RawData.Sender),
		Nonce:        tx.RawData.Nonce,
		PermissionID: tx.RawData.PermissionID,
		Data:         parsedData,
		KAppFee:      tx.RawData.KAppFee,
		BandwidthFee: tx.RawData.BandwidthFee,
		ResultCode:   tx.ResultCode.String(),
		Version:      tx.RawData.Version,
		ChainID:      string(tx.RawData.ChainID),
		// both signature fields, as sent: the legacy one (field 2) and the envelope (field 9)
		Signature:  signature,
		Signatures: signatures,
	}

	err = cp.DecodeContract(decodedTX, tx, nil, nil, nil, time.Now().Unix())
	if err != nil {
		return nil, err
	}

	hash, err := tools.CalculateHash(n.txSignMarshalizer, n.txSignHasher, tx.RawData)
	if err != nil {
		return nil, err
	}

	decodedTX.Hash = hex.EncodeToString(hash)

	return decodedTX, nil
}

// quietPubkeyConverter returns an empty string for wrong-size input instead of
// letting the wrapped converter log it
type quietPubkeyConverter struct {
	core.PubkeyConverter
}

// Encode -
func (q *quietPubkeyConverter) Encode(pkBytes []byte) string {
	if len(pkBytes) != q.Len() {
		return ""
	}
	return q.PubkeyConverter.Encode(pkBytes)
}

// IsInterfaceNil -
func (q *quietPubkeyConverter) IsInterfaceNil() bool {
	return q == nil || check.IfNil(q.PubkeyConverter)
}

func (n *Node) unmarshalTransaction(txBytes []byte) (*api.Transaction, error) {
	var tx transaction.Transaction
	err := n.internalMarshalizer.Unmarshal(&tx, txBytes)
	if err != nil {
		return nil, err
	}
	return n.prepareNormalTx(&tx, api.TRANSACTION_STATUS_ON_CHAIN)
}

func (n *Node) prepareNormalTx(tx *transaction.Transaction, status string) (*api.Transaction, error) {

	hash, err := tools.CalculateHash(n.internalMarshalizer, n.hasher, tx.RawData)
	if err != nil {
		return nil, err
	}

	signature := make([]string, 0)
	for _, s := range tx.Signature {
		signature = append(signature, hex.EncodeToString(s))
	}

	return &api.Transaction{
		Transaction: tx,
		Hash:        hex.EncodeToString(hash),
		Signature:   signature,
		Status:      status,
	}, nil
}

func (n *Node) optionallyGetTransactionFromPool(hash []byte) (*transaction.Transaction, error) {
	txsPool := n.dataPool.Transactions()
	txObj, found := txsPool.SearchFirstData(hash)
	if !found || txObj == nil {
		return nil, nil
	}

	tx, ok := txObj.(*transaction.Transaction)
	if !ok {
		log.Debug("optionallyGetTransactionFromPool", "error", common.ErrWrongTypeAssertion.Error())
		return nil, common.ErrWrongTypeAssertion
	}

	return tx, nil
}

func (n *Node) getTransactionFromStorage(hash []byte) (*api.Transaction, error) {
	txsStorer := n.store.GetStorer(retriever.TransactionUnit)
	txBytes, err := txsStorer.SearchFirst(hash)
	if err != nil || txBytes == nil {
		return nil, common.ErrTransactionNotFound
	}

	return n.unmarshalTransaction(txBytes)
}

func (n *Node) getLogsFromStorage(hash []byte) (*api.Logs, error) {
	logsStorer := n.store.GetStorer(retriever.TxLogsUnit)
	logsBytes, err := logsStorer.SearchFirst(hash)
	if err != nil {
		return nil, fmt.Errorf("%v: %w", common.ErrTransactionNotFound, err)
	}

	return n.unmarshalLogs(logsBytes)
}

func (n *Node) unmarshalLogs(logsBytes []byte) (*api.Logs, error) {
	if len(logsBytes) == 0 {
		return nil, nil
	}

	var log transaction.Log
	err := n.internalMarshalizer.Unmarshal(&log, logsBytes)
	if err != nil {
		return nil, err
	}

	return n.prepareNormalLog(&log)
}

func (n *Node) prepareNormalLog(log *transaction.Log) (*api.Logs, error) {

	events := make([]*api.Events, 0)
	for _, e := range log.Events {
		topics := make([]string, 0)
		for _, t := range e.Topics {
			topics = append(topics, hex.EncodeToString(t))
		}

		data := make([]string, 0)
		for _, d := range e.Data {
			data = append(data, hex.EncodeToString(d))
		}

		address := ""
		if len(e.Address) > 0 {
			address = n.addressPubkeyConverter.Encode(e.Address)
		}

		events = append(events, &api.Events{
			Address:    address,
			Identifier: string(e.Identifier),
			Topics:     topics,
			Data:       data,
		})
	}

	return &api.Logs{
		Address:    n.addressPubkeyConverter.Encode(log.Address),
		ContractID: log.ContractID,
		Events:     events,
	}, nil
}
