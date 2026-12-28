package dataValidators

import (
	"encoding/hex"
	"errors"
	"fmt"

	logger "github.com/klever-io/klever-go-logger"
	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/kapp"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/core/process/kda/kdautils"
	"github.com/klever-io/klever-go/crypto"
	disabledSig "github.com/klever-io/klever-go/crypto/signing/disabled/singlesig"
	"github.com/klever-io/klever-go/data/retriever"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/tools"
	"github.com/klever-io/klever-go/tools/check"
)

var _ process.TxValidator = (*txValidator)(nil)

var log = logger.GetOrCreate("process/dataValidator")

// txValidator represents a tx handler validator that doesn't check the validity of provided txHandler
type txValidator struct {
	accounts             state.AccountsAdapter
	txStorer             storage.Storer
	dataPool             retriever.PoolsHolder
	whiteListHandler     process.WhiteListHandler
	pubkeyConverter      core.PubkeyConverter
	singleSigner         crypto.SingleSigner
	keyGen               crypto.KeyGenerator
	kAppController       kapp.KAppController
	feeHandler           process.EconomicsDataHandler
	maxNonceDeltaAllowed int
}

// ArgsTxValidator holds what NewTxValidator needs
type ArgsTxValidator struct {
	Accounts             state.AccountsAdapter
	TxStorer             storage.Storer
	DataPool             retriever.PoolsHolder
	WhiteListHandler     process.WhiteListHandler
	PubkeyConverter      core.PubkeyConverter
	SingleSigner         crypto.SingleSigner
	KeyGen               crypto.KeyGenerator
	KAppController       kapp.KAppController
	FeeHandler           process.EconomicsDataHandler
	MaxNonceDeltaAllowed int
}

// NewTxValidator creates a new nil tx handler validator instance
func NewTxValidator(args ArgsTxValidator) (*txValidator, error) {
	if check.IfNil(args.Accounts) {
		return nil, common.ErrNilAccountsAdapter
	}
	if check.IfNil(args.WhiteListHandler) {
		return nil, process.ErrNilWhiteListHandler
	}
	if check.IfNil(args.TxStorer) {
		return nil, process.ErrNilStorage
	}
	if check.IfNil(args.DataPool) {
		return nil, common.ErrNilDataPoolHolder
	}
	if check.IfNil(args.PubkeyConverter) {
		return nil, fmt.Errorf("%w in NewTxValidator", common.ErrNilPubkeyConverter)
	}
	if check.IfNil(args.SingleSigner) {
		return nil, common.ErrNilSingleSigner
	}
	if check.IfNil(args.KeyGen) {
		return nil, common.ErrNilKeyGen
	}
	if check.IfNil(args.KAppController) {
		return nil, common.ErrNilKAppController
	}
	if check.IfNil(args.FeeHandler) {
		return nil, process.ErrNilEconomicsFeeHandler
	}

	return &txValidator{
		accounts:             args.Accounts,
		txStorer:             args.TxStorer,
		dataPool:             args.DataPool,
		whiteListHandler:     args.WhiteListHandler,
		pubkeyConverter:      args.PubkeyConverter,
		maxNonceDeltaAllowed: args.MaxNonceDeltaAllowed,
		singleSigner:         args.SingleSigner,
		kAppController:       args.KAppController,
		feeHandler:           args.FeeHandler,
		keyGen:               args.KeyGen,
	}, nil
}

// CheckTxValidity will filter transactions that needs to be added in pools
func (txv *txValidator) CheckTxValidity(interceptedTx process.TxValidatorHandler) error {
	var txHash []byte
	interceptedData, ok := interceptedTx.(process.InterceptedData)
	if ok {
		txHash = interceptedData.Hash()
	}
	isWhiteListed := ok && txv.whiteListHandler.IsWhiteListed(interceptedData)

	senderAddress := interceptedTx.SenderAddress()

	// Consensus account freeze: keep a frozen sender's tx out of this node's pool, so
	// this node never proposes it. Gossip has already relayed the message by the time
	// this runs, so it does not stop propagation. Local ingestion policy, applied from
	// binary rollout like the API check in node.SendTransaction; skipped for a
	// whitelisted tx, so a tx requested to process a block is still fetched. Returns a
	// generic rejection (not a freeze-specific error) because this validator also backs
	// the create / estimate endpoints, which must not reveal the frozen set. The
	// epoch-start bootstrap wires a disabled kApp controller with no fork controller;
	// skip it there.
	forkController := txv.kAppController.GetForkController()
	if !isWhiteListed && !check.IfNil(forkController) && common.IsAccountFrozenAtAPI(senderAddress, forkController) {
		log.Debug("rejected tx from frozen account", "sender", hex.EncodeToString(senderAddress))
		return process.ErrWrongTransaction
	}
	if !isWhiteListed && txv.listsSignersTooEarly(interceptedTx) {
		return process.ErrPostQuantumSignersNotEnabled
	}

	accountHandler, err := txv.accounts.GetExistingAccount(senderAddress)
	if err != nil {
		// during sync a requested tx may come from an account created in a block the
		// node hasn't processed yet; a new account starts with the default owner permission
		if isWhiteListed && errors.Is(err, common.ErrAccNotFound) {
			return txv.checkSignatures(interceptedTx, txHash, state.NewUserAccountNoCheck(senderAddress), false)
		}
		return fmt.Errorf("%w for address %s, err: %s",
			process.ErrAccountNotFound,
			txv.pubkeyConverter.Encode(senderAddress),
			err.Error(),
		)
	}

	if accountHandler == nil {
		log.Debug("CheckTxValidity disabled account")
		return nil
	}

	account, ok := accountHandler.(state.UserAccountHandler)
	if !ok {
		return fmt.Errorf("%w, account is not of type *state.Account, address: %s",
			process.ErrWrongTypeAssertion,
			txv.pubkeyConverter.Encode(senderAddress),
		)
	}

	// a requested tx skips the nonce and balance checks, which earlier txs
	// of its block may change, but never the signature check (KLR-74)
	if !isWhiteListed {
		err = txv.checkNonceAndBalance(interceptedTx, account)
		if err != nil {
			return err
		}
	}

	return txv.checkSignatures(interceptedTx, txHash, account, !isWhiteListed)
}

// listsSignersTooEarly reports whether, before PQSignaturesV1, a transaction updates a permission
// with a post-quantum signer. Block processing ignores the signer's algorithm, key and proof until
// the fork and stores its key id as an ed25519 signer, which the key can't sign for. Only a new
// transaction is refused for it, here at admission: block processing still accepts one, and so
// must a node that requested it for a block. The epoch-start bootstrap has no fork controller.
func (txv *txValidator) listsSignersTooEarly(interceptedTx process.TxValidatorHandler) bool {
	forkController := txv.kAppController.GetForkController()
	if check.IfNil(forkController) || forkController.PQSignaturesV1() {
		return false
	}

	for _, contract := range interceptedTx.FeeTransaction().GetRawData().GetContract() {
		if contract.GetType() != transaction.TXContract_UpdateAccountPermissionContractType {
			continue
		}
		update, err := contract.GetUpdateAccountPermissionContract()
		if err != nil {
			continue // not this check's to refuse
		}
		if listsPostQuantumSigner(update.GetPermissions()) {
			return true
		}
	}

	return false
}

// listsPostQuantumSigner reports whether a signer sets any field only a post-quantum one uses
func listsPostQuantumSigner(permissions []*transaction.AccPermission) bool {
	for _, permission := range permissions {
		for _, signer := range permission.GetSigners() {
			if signer.GetAlgorithm() != transaction.SignatureAlgorithm_SigEd25519 ||
				len(signer.GetPublicKey()) > 0 || len(signer.GetProof()) > 0 {
				return true
			}
		}
	}

	return false
}

func (txv *txValidator) checkNonceAndBalance(
	interceptedTx process.TxValidatorHandler,
	account state.UserAccountHandler,
) error {
	senderAddress := interceptedTx.SenderAddress()
	accountNonce := account.GetNonce()
	txNonce := interceptedTx.Nonce()
	lowerNonceInTx := txNonce < accountNonce
	veryHighNonceInTx := txNonce > accountNonce+uint64(txv.maxNonceDeltaAllowed) // #nosec G115
	isTxRejected := lowerNonceInTx || veryHighNonceInTx
	if isTxRejected {
		return fmt.Errorf("%w lowerNonceInTx: %v, veryHighNonceInTx: %v",
			process.ErrWrongTransaction,
			lowerNonceInTx,
			veryHighNonceInTx,
		)
	}

	// if TX paying fees with KDA, check KDA balance
	txFee := interceptedTx.Fee()
	assetFee := []byte(nil)
	kdaFee := interceptedTx.KDAFee()
	if !check.IfNil(kdaFee) {
		// validate if asset +fee is valid
		err := txv.kAppController.GetKDAFeesPoolKApp().Validate(senderAddress, txFee, kdaFee)
		if err != nil {
			return fmt.Errorf("%w, fail to validate KDA fee", err)
		}

		assetFee = kdaFee.GetKDA()
		txFee = kdaFee.GetAmount()
	}

	accountBalance := account.GetBalance(
		assetFee,
		txv.kAppController.GetForkController().EnableSmartContracts(),
	)
	if accountBalance < txFee {
		if len(assetFee) == 0 {
			assetFee = kdautils.KLVIdentifier
		}

		return fmt.Errorf("%w, for address: %s, kda: %s, wanted %v, have %v",
			process.ErrInsufficientFunds,
			txv.pubkeyConverter.Encode(senderAddress),
			string(assetFee),
			txFee,
			accountBalance,
		)
	}

	return nil
}

func (txv *txValidator) checkSignatures(
	interceptedTx process.TxValidatorHandler,
	txHash []byte,
	account state.UserAccountHandler,
	isNew bool,
) error {
	switch txv.singleSigner.(type) {
	case *disabledSig.DisabledSingleSig:
		return nil
	}

	// get permission by ID
	permission, _, err := account.GetPermission(interceptedTx.PermissionID())
	if err != nil {
		// permission not found for account
		return err
	}

	// the same checks as block processing, through the same helpers (KLR-74)
	err = process.CheckPermissionOperation(interceptedTx, permission)
	if err != nil {
		return err
	}

	// before the signatures, so an underpaid tx costs no post-quantum verification
	if isNew {
		err = txv.checkFees(interceptedTx, permission)
		if err != nil {
			return err
		}
	}

	signWeight, err := txv.verifySignatures(interceptedTx, txHash, permission, account, isNew)
	if err != nil {
		return err
	}

	return process.CheckPermissionThreshold(permission, signWeight)
}

// checkFees prices the tx as block processing does (KLC-2924): its bandwidth fee must cover the
// cost plus the post-quantum signatures its permission can need, and what is left becomes gas,
// within the per-tx cap. Block processing refuses a tx that fails either before it charges any
// fee, so without this check such a tx would cost its sender nothing. The interceptor can't tell
// the signature fee from gas, so the gas it set is replaced with the exact one. A requested tx
// skips this, like the balance check: earlier txs of its block may change the permission.
func (txv *txValidator) checkFees(interceptedTx process.TxValidatorHandler, permission *state.Permission) error {
	tx := interceptedTx.FeeTransaction()
	if tx == nil {
		return process.ErrNilTransaction
	}
	signatureFee, err := txv.feeHandler.ComputeSignatureFee(permission)
	if err != nil {
		return err
	}
	cost, err := txv.feeHandler.ComputeTransactionCost(tx, false)
	if err != nil {
		return err
	}
	required, err := tools.SafeAddI64(cost.BandwidthFee, signatureFee)
	if err != nil {
		return err
	}
	if tx.GetBandwidthFee() < required {
		return fmt.Errorf("%w: bandwidth fee %d is below %d, of which %d pays for post-quantum signatures",
			process.ErrInvalidTransactionFees, tx.GetBandwidthFee(), required, signatureFee)
	}

	gasLimit, gasMultiplier, err := txv.feeHandler.ComputeGas(tx, &transaction.CostResponse{
		KAppFee:       cost.KAppFee,
		BandwidthFee:  required,
		GasMultiplier: cost.GasMultiplier,
	})
	if err != nil {
		return err
	}
	tx.GasLimit = gasLimit
	tx.GasMultiplier = gasMultiplier

	return nil
}

// verifySignatures verifies the legacy signatures or the field-9 envelope, whichever the
// transaction carries, and returns the weight that signed. Only a new tx is refused for an envelope
// signature the threshold doesn't need: like the fee check, a requested tx skips that rule, because
// earlier txs of its block may change the permission.
func (txv *txValidator) verifySignatures(
	interceptedTx process.TxValidatorHandler,
	txHash []byte,
	permission *state.Permission,
	account state.UserAccountHandler,
	isNew bool,
) (int64, error) {
	envelope := interceptedTx.SignatureEnvelope()
	err := process.CheckSignatureFields(interceptedTx.Signature(), envelope, txv.envelopeEnabled())
	if err != nil {
		return 0, err
	}

	if len(envelope) > 0 {
		forkController := txv.kAppController.GetForkController()
		if isNew {
			err = process.CheckNoSurplusSignatures(permission, envelope, forkController)
			if err != nil {
				return 0, err
			}
		}
		_, signWeight, err := process.VerifyPermissionEnvelope(txv.keyGen, txv.singleSigner, account, permission, envelope, txHash, forkController)
		return signWeight, err
	}

	signerKeys, err := process.LoadPermissionSignerKeys(txv.keyGen, permission.Signers)
	if err != nil {
		return 0, err
	}

	_, signWeight, err := process.VerifyPermissionSignatures(txv.singleSigner, permission, signerKeys, interceptedTx.Signature(), txHash)
	return signWeight, err
}

// envelopeEnabled reports whether PQSignaturesV1 is active. The epoch-start bootstrap wires a
// disabled kApp controller with no fork controller; the envelope is refused there.
func (txv *txValidator) envelopeEnabled() bool {
	forkController := txv.kAppController.GetForkController()
	return !check.IfNil(forkController) && forkController.PQSignaturesV1()
}

// CheckTxWhiteList will check if the transactions are whitelisted and could be added in pools
func (txv *txValidator) CheckTxWhiteList(data process.InterceptedData) error {
	// TODO: refactor

	if txv.whiteListHandler.IsWhiteListed(data) {
		return nil
	}

	return common.ErrTransactionIsNotWhitelisted
}

// CheckDup will check if transactions are whitelisted and could be added in pools
func (txv *txValidator) CheckDup(txHash []byte) error {
	// check cache pool first for efficiency
	_, exist := txv.dataPool.Transactions().SearchFirstData(txHash)
	if exist {
		return common.ErrDupTransaction
	}

	// check storer
	if txv.txStorer.Has(txHash) == nil {
		return fmt.Errorf("%w: storer", common.ErrDupTransaction)
	}

	return nil
}

// IsInterfaceNil returns true if there is no value under the interface
func (txv *txValidator) IsInterfaceNil() bool {
	return txv == nil
}
