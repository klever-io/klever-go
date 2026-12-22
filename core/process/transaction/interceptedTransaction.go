package transaction

import (
	"bytes"
	"errors"
	"fmt"

	logger "github.com/klever-io/klever-go-logger"
	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/crypto"
	"github.com/klever-io/klever-go/crypto/hashing"
	"github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/tools/check"
	"github.com/klever-io/klever-go/tools/marshal"
)

var _ process.TxValidatorHandler = (*InterceptedTransaction)(nil)
var _ process.InterceptedData = (*InterceptedTransaction)(nil)

// InterceptedTransaction holds and manages a transaction based struct with extended functionality
type InterceptedTransaction struct {
	tx                     *transaction.Transaction
	protoMarshalizer       marshal.Marshalizer
	signMarshalizer        marshal.Marshalizer
	hasher                 hashing.Hasher
	txSignHasher           hashing.Hasher
	keyGen                 crypto.KeyGenerator
	singleSigner           crypto.SingleSigner
	pubkeyConv             core.PubkeyConverter
	hash                   []byte
	whiteListerVerifiedTxs process.WhiteListHandler
	feeHandler             process.EconomicsDataHandler
	txVersionChecker       process.TxVersionCheckerHandler
	forkController         core.ForkController
	chainID                []byte
}

type InterceptedTransactionArgs struct {
	TxBuff                 []byte
	ProtoMarshalizer       marshal.Marshalizer
	SignMarshalizer        marshal.Marshalizer
	Hasher                 hashing.Hasher
	KeyGen                 crypto.KeyGenerator
	Signer                 crypto.SingleSigner
	PubkeyConv             core.PubkeyConverter
	WhiteListerVerifiedTxs process.WhiteListHandler
	ChainID                []byte
	TxSignHasher           hashing.Hasher
	FeeHandler             process.EconomicsDataHandler
	TxVersionChecker       process.TxVersionCheckerHandler
	ForkController         core.ForkController
}

// NewInterceptedTransaction returns a new instance of InterceptedTransaction
func NewInterceptedTransaction(
	args *InterceptedTransactionArgs,
) (*InterceptedTransaction, error) {
	err := ValidateInterceptedTransactionArgs(args)
	if err != nil {
		return nil, err
	}

	tx, err := createTx(args.ProtoMarshalizer, args.TxBuff)
	if err != nil {
		return nil, err
	}

	inTx := &InterceptedTransaction{
		tx:                     tx,
		protoMarshalizer:       args.ProtoMarshalizer,
		signMarshalizer:        args.SignMarshalizer,
		hasher:                 args.Hasher,
		singleSigner:           args.Signer,
		pubkeyConv:             args.PubkeyConv,
		keyGen:                 args.KeyGen,
		whiteListerVerifiedTxs: args.WhiteListerVerifiedTxs,
		chainID:                args.ChainID,
		txSignHasher:           args.TxSignHasher,
		feeHandler:             args.FeeHandler,
		txVersionChecker:       args.TxVersionChecker,
		forkController:         args.ForkController,
	}

	txHeader, err := args.SignMarshalizer.Marshal(tx.GetRaw())
	if err != nil {
		return nil, err
	}

	err = inTx.processFields(args.TxBuff, txHeader)
	if err != nil {
		return nil, err
	}

	return inTx, nil
}

func ValidateInterceptedTransactionArgs(args *InterceptedTransactionArgs) error {
	if args.TxBuff == nil {
		return process.ErrNilBuffer
	}
	if check.IfNil(args.ProtoMarshalizer) {
		return process.ErrNilMarshalizer
	}
	if check.IfNil(args.SignMarshalizer) {
		return process.ErrNilMarshalizer
	}
	if check.IfNil(args.Hasher) {
		return common.ErrNilHasher
	}
	if check.IfNil(args.KeyGen) {
		return common.ErrNilKeyGen
	}
	if check.IfNil(args.Signer) {
		return common.ErrNilSingleSigner
	}
	if check.IfNil(args.PubkeyConv) {
		return common.ErrNilPubkeyConverter
	}
	if check.IfNil(args.WhiteListerVerifiedTxs) {
		return process.ErrNilWhiteListHandler
	}
	if len(args.ChainID) == 0 {
		return process.ErrInvalidChainID
	}
	if check.IfNil(args.TxSignHasher) {
		return common.ErrNilHasher
	}
	if check.IfNil(args.FeeHandler) {
		return process.ErrNilEconomicsFeeHandler
	}
	if check.IfNil(args.TxVersionChecker) {
		return process.ErrNilTransactionVersionChecker
	}
	if check.IfNil(args.ForkController) {
		return process.ErrNilForkController
	}
	return nil
}

func createTx(marshalizer marshal.Marshalizer, txBuff []byte) (*transaction.Transaction, error) {
	tx := &transaction.Transaction{}
	err := marshalizer.Unmarshal(tx, txBuff)
	if err != nil {
		return nil, err
	}

	// A Transaction with RawData omitted unmarshals to a nil RawData; reject it so
	// downstream code can rely on RawData being set (GHSA-rm5c-5x2p-48wr).
	if tx.RawData == nil {
		return nil, process.ErrNilTransaction
	}

	return tx, nil
}

// CheckValidity checks if the received transaction is valid (not nil fields, fees and so on)
func (inTx *InterceptedTransaction) CheckValidity() error {
	err := inTx.integrity()
	if err != nil {
		return err
	}

	return nil
}

// CheckTXSignature checks if the received transaction has valid signature
func (inTx *InterceptedTransaction) CheckTXSignature() error {
	// check if disabledSignature check (size == 0)
	if inTx.singleSigner.SignatureSize() == 0 {
		return nil
	}

	// the field-9 envelope (PQSignaturesV1); a transaction uses it or the legacy field, never both
	if inTx.envelopeEnabled() {
		err := process.CheckSignatureFields(inTx.tx.Signature, inTx.tx.Signatures, true)
		if err != nil {
			return err
		}
		if len(inTx.tx.Signatures) > 0 {
			return process.CheckSignatureEnvelope(inTx.tx.Signatures, inTx.forkController)
		}
	}

	// check signature structure
	if len(inTx.tx.Signature) == 0 {
		return common.ErrNoSignatures
	}

	if len(inTx.tx.Signature) > core.MaxPermissionSigners {
		return common.ErrExceedsMaxSignatures
	}

	dupCheck := make(map[string]bool)
	for _, s1 := range inTx.tx.Signature {
		// check DUP sign
		if dupCheck[string(s1)] {
			// same signature was added more than one time
			return common.ErrDupSignature
		}
		dupCheck[string(s1)] = true

		// check signature length
		if len(s1) != inTx.singleSigner.SignatureSize() {
			return common.ErrInvalidSignatureLength
		}
	}

	return nil
}

// envelopeEnabled reports whether the field-9 signature envelope is accepted. Until it is, the
// envelope is not cleared before the size check, so a transaction carrying it is refused there.
func (inTx *InterceptedTransaction) envelopeEnabled() bool {
	return inTx.forkController.PQSignaturesV1()
}

func (inTx *InterceptedTransaction) processFields(txBuff []byte, txHeader []byte) error {
	inTx.hash = inTx.txSignHasher.Compute(string(txHeader))
	return nil
}

// integrity checks for not nil fields and negative value
func (inTx *InterceptedTransaction) integrity() error {
	err := inTx.txVersionChecker.CheckTxVersion(inTx.tx)
	if err != nil {
		return err
	}

	if !bytes.Equal(inTx.tx.RawData.GetChainID(), inTx.chainID) {
		return process.ErrInvalidChainID
	}

	if len(inTx.tx.RawData.Sender) != inTx.pubkeyConv.Len() ||
		bytes.Equal(inTx.tx.RawData.Sender, core.ZeroAddress) ||
		bytes.Equal(inTx.tx.RawData.Sender, core.BlackHoleAddress) {
		return process.ErrInvalidSndAddr
	}

	if core.IsSmartContractAddress(inTx.tx.RawData.Sender) {
		return process.ErrInvalidSndAddr
	}

	if len(inTx.tx.RawData.Contract) == 0 || len(inTx.tx.RawData.Contract) > core.MaxLengthOfContracts {
		return process.ErrInvalidTransactionNoContract
	}

	if err := inTx.CheckTXSignature(); err != nil {
		return err
	}

	// ensure that transaction is prepared for processing (remove unsigned fields)
	inTx.tx.PrepareForProcessing()

	// Validate Transaction Size
	err = inTx.validateTransactionSize()
	if err != nil {
		return err
	}

	if err := inTx.tx.Validate(inTx.forkController); err != nil {
		return err
	}

	transactionCost, err := inTx.feeHandler.CheckValidityTxValues(inTx.tx)
	if err != nil {
		return err
	}

	// validate fees
	gasLimit, gasMultiplier, err := inTx.computeGas(transactionCost)
	if err != nil {
		return err
	}
	inTx.tx.GasLimit = gasLimit
	inTx.tx.GasMultiplier = gasMultiplier

	return err
}

// computeGas turns the declared bandwidth fee above the cost into gas. Part of it may pay for
// post-quantum signatures instead, and only the sender's permission in state says how much, so a
// tx over the per-tx gas cap is let through when the most any tx can pay for its signatures
// explains the excess. The tx validator then prices the signatures from state, checks the exact
// cap and sets the exact gas; block processing does the same.
func (inTx *InterceptedTransaction) computeGas(cost *transaction.CostResponse) (uint64, uint64, error) {
	gasLimit, gasMultiplier, err := inTx.feeHandler.ComputeGas(inTx.tx, cost)
	if !errors.Is(err, process.ErrInvalidMaxGasLimitPerTx) {
		return gasLimit, gasMultiplier, err
	}

	maxSignatureFee, feeErr := inTx.feeHandler.MaxSignatureFee()
	if feeErr != nil || maxSignatureFee == 0 {
		return 0, 0, err
	}
	// the signature fee is part of the declared fee, so the bandwidth fee covered is at most that
	covered := inTx.tx.GetBandwidthFee()
	if maxSignatureFee < covered-cost.BandwidthFee {
		covered = cost.BandwidthFee + maxSignatureFee
	}
	withSignatures := &transaction.CostResponse{
		KAppFee:       cost.KAppFee,
		BandwidthFee:  covered,
		GasMultiplier: cost.GasMultiplier,
	}

	return inTx.feeHandler.ComputeGas(inTx.tx, withSignatures)
}

// Transaction returns the transaction pointer that actually holds the data
func (inTx *InterceptedTransaction) Transaction() data.TransactionHandler {
	return inTx.tx
}

// Hash gets the hash of this transaction
func (inTx *InterceptedTransaction) Hash() []byte {
	return inTx.hash
}

// Nonce returns the transaction nonce
func (inTx *InterceptedTransaction) Nonce() uint64 {
	if inTx.tx != nil && inTx.tx.RawData != nil {
		return inTx.tx.RawData.Nonce
	}
	return 0
}

// PermissionID returns the transaction permission ID
func (inTx *InterceptedTransaction) PermissionID() int32 {
	if inTx.tx != nil && inTx.tx.RawData != nil {
		return inTx.tx.RawData.PermissionID
	}
	return 0
}

// ValidatePermissionOperation -
func (inTx *InterceptedTransaction) ValidatePermissionOperation(permission []byte) error {
	if inTx.tx != nil {
		return inTx.tx.ValidatePermissionOperation(permission)
	}
	return common.ErrInvalidTransactionType
}

// Signature returns the transaction Signature
func (inTx *InterceptedTransaction) Signature() [][]byte {
	if inTx.tx != nil {
		return inTx.tx.Signature
	}
	return nil
}

// SignatureEnvelope returns the transaction's field-9 signature envelope
func (inTx *InterceptedTransaction) SignatureEnvelope() []*transaction.TxSignature {
	if inTx.tx != nil {
		return inTx.tx.Signatures
	}
	return nil
}

// FeeTransaction returns the transaction whose fees admission checks
func (inTx *InterceptedTransaction) FeeTransaction() *transaction.Transaction {
	return inTx.tx
}

// SenderAddress returns the transaction sender address
func (inTx *InterceptedTransaction) SenderAddress() []byte {
	if inTx.tx != nil && inTx.tx.RawData != nil {
		return inTx.tx.RawData.Sender
	}
	return nil
}

// Fee returns the estimated cost of the transaction
func (inTx *InterceptedTransaction) Fee() int64 {
	if inTx.tx != nil && inTx.tx.RawData != nil {
		return inTx.tx.RawData.BandwidthFee + inTx.tx.RawData.KAppFee
	}
	return 0
}

// KDAFee -
func (inTx *InterceptedTransaction) KDAFee() data.KDAFeeHandler {
	if inTx.tx != nil && inTx.tx.RawData != nil {
		return inTx.tx.RawData.KDAFee
	}
	return nil
}

// Type returns the type of this intercepted data
func (inTx *InterceptedTransaction) Type() string {
	return "intercepted tx"
}

// String returns the transaction's most important fields as string
func (inTx *InterceptedTransaction) String() string {
	if inTx == nil || inTx.tx == nil || inTx.tx.RawData == nil {
		return ""
	}
	fees := inTx.tx.RawData.KAppFee
	return fmt.Sprintf("sender=%s, nonce=%d, fees=%d",
		logger.DisplayByteSlice(inTx.tx.RawData.Sender),
		inTx.tx.GetNonce(),
		fees,
	)
}

// Identifiers returns the identifiers used in requests
func (inTx *InterceptedTransaction) Identifiers() [][]byte {
	return [][]byte{inTx.hash}
}

// IsInterfaceNil returns true if there is no value under the interface
func (inTx *InterceptedTransaction) IsInterfaceNil() bool {
	return inTx == nil
}

func (inTx *InterceptedTransaction) validateDataFieldSize(tx *transaction.Transaction) error {
	// check data field size
	dataSize := 0
	for _, data := range tx.GetRawData().Data {
		dataSize += len(data)
	}

	maxSize := core.MaxDataSize
	if !inTx.forkController.EnableSmartContracts() {
		maxSize = core.MaxDataSizeOld
	}

	if dataSize >= maxSize {
		return common.ErrDataFieldTooBig
	}

	return nil
}

func (inTx *InterceptedTransaction) validateTransactionSize() error {
	tx := inTx.tx

	if err := inTx.validateDataFieldSize(tx); err != nil {
		return err
	}

	// check contracts field size
	contractsSize := 0
	for _, contract := range tx.GetContracts() {
		// only check contract size after fork
		if inTx.forkController.EnableSmartContracts() &&
			!transaction.IsContractSizeValid(contract.GetParameter().GetValue(), contract.GetType()) {
			return common.ErrInvalidContractSize
		}

		if !transaction.IsValidTypeURL(contract.GetParameter().GetTypeUrl(), contract.GetType()) {
			return common.ErrInvalidContractTypeURL
		}

		contractsSize += len(contract.GetParameter().GetValue()) + len(contract.GetParameter().GetTypeUrl()) + core.ContractSizeOverhead
	}

	// save fields and guarantee restore via defer
	savedData := tx.RawData.Data
	savedSignature := tx.Signature
	savedEnvelope := tx.Signatures
	savedRawData := tx.RawData
	defer func() {
		tx.RawData = savedRawData
		tx.RawData.Data = savedData
		tx.Signature = savedSignature
		tx.Signatures = savedEnvelope
	}()

	tx.RawData.Data = nil
	tx.Signature = nil
	if inTx.envelopeEnabled() {
		tx.Signatures = nil
	}

	// check raw data size without data and contracts
	transactionRaw, err := inTx.protoMarshalizer.Marshal(tx.RawData)
	if err != nil {
		return err
	}

	// remove expected contract size and check if transaction raw is bigger than allowed
	if len(transactionRaw)-contractsSize >= core.MaxTransactionRaw {
		return common.ErrInvalidTransactionRawSize
	}

	// remove transaction raw from invalid fields checker (prevent unchecked values)
	tx.RawData = nil
	txBytes, err := inTx.protoMarshalizer.Marshal(tx)
	if err != nil {
		return err
	}

	// transaction must be empty after `PrepareForProcessing`, removing raw data and signatures
	// (the envelope too, once PQSignaturesV1 accepts it)
	if len(txBytes) > 0 && string(txBytes) != common.EmptyJSonMarshalData {
		return common.ErrInvalidTransactionSize
	}

	return nil
}
