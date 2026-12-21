package accounts

import (
	"bytes"
	"encoding/hex"
	"errors"
	"math"
	"slices"
	"strconv"
	"sync"
	"unicode/utf8"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/types"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/kapp"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/core/process/kda/kdautils"
	txProcess "github.com/klever-io/klever-go/core/process/transaction"
	"github.com/klever-io/klever-go/crypto/hashing"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/kapps"
	"github.com/klever-io/klever-go/tools"
	"github.com/klever-io/klever-go/tools/check"
	"github.com/klever-io/klever-go/tools/marshal"
)

var _ kapp.AccountsKapp = (*accountsKapp)(nil)

type accountsKapp struct {
	hasher         hashing.Hasher
	marshalizer    marshal.Marshalizer
	pubkeyConv     core.PubkeyConverter
	accountsCacher state.AccountsCacher
	forkController core.ForkController
	addressLen     int
	KAppController kapp.KAppController
}

// ArgsNewAccountKApp holds the arguments needed to create a AccountKapp
type ArgsNewAccountKApp struct {
	Hasher         hashing.Hasher
	Marshalizer    marshal.Marshalizer
	PubkeyConv     core.PubkeyConverter
	ForkController core.ForkController
}

// NewAccountKApp creates a validator KApp
func NewAccountKApp(
	args *ArgsNewAccountKApp,
) (*accountsKapp, error) {
	if check.IfNil(args.Marshalizer) {
		return nil, common.ErrNilMarshalizer
	}
	if check.IfNil(args.PubkeyConv) {
		return nil, common.ErrNilPubkeyConverter
	}

	v := &accountsKapp{
		hasher:         args.Hasher,
		marshalizer:    args.Marshalizer,
		addressLen:     args.PubkeyConv.Len(),
		pubkeyConv:     args.PubkeyConv,
		forkController: args.ForkController,
	}

	return v, nil
}

// IsInterfaceNil verifies if the underlying object is nil or not
func (a *accountsKapp) IsInterfaceNil() bool {
	return a == nil
}

func (a *accountsKapp) SetKAppController(controller kapp.KAppController) error {
	a.KAppController = controller

	return nil
}

func (a *accountsKapp) SetAccountsCacher(cacher state.AccountsCacher) error {
	if check.IfNil(cacher) {
		return common.ErrNilAccountsAdapter
	}

	a.accountsCacher = cacher

	return nil
}

func (a *accountsKapp) GetAccountsCacher() state.AccountsCacher {
	return a.accountsCacher
}

func (a *accountsKapp) GetExistingUserAccount(pubkey []byte) (state.UserAccountHandler, error) {
	acc, err := a.accountsCacher.GetExistingUser(pubkey)
	if err != nil {
		return nil, err
	}

	return acc, nil
}

func (a *accountsKapp) LoadUserAccount(pubkey []byte) (state.UserAccountHandler, error) {
	acc, err := a.accountsCacher.LoadUser(pubkey)
	if err != nil {
		return nil, err
	}

	return acc, nil
}

// isUninitializedContractAddress checks if an address is a smart contract address
// that has not been initialized (no code or codeMeta present)
func (a *accountsKapp) isUninitializedContractAddress(address []byte) bool {
	if !core.IsSmartContractAddress(address) {
		return false
	}

	// Try to get the existing account - if it doesn't exist, it's uninitialized
	userAcc, err := a.accountsCacher.GetExistingUser(address)
	if err != nil {
		// Account doesn't exist, so it's uninitialized
		return true
	}

	// we need to check code, hash and metadata because deleted contracts
	// still keep some properties, and deleted contracts are considered initialized
	codeHash := userAcc.GetCodeHash()
	codeMeta := userAcc.GetCodeMetadata()
	return len(codeHash) == 0 && len(codeMeta) == 0
}

// checkReadOnly fails closed when a state-mutating accounts operation is attempted
// from a read-only execution context (e.g. a VM query). Defense in depth behind the
// guard in BlockChainHookImpl.ProcessBuiltInFunction: it also covers accounts calls
// that do not come through the built-in dispatch. A nil controller is refused too,
// since an unknown execution context must not be assumed writable.
func (a *accountsKapp) checkReadOnly() error {
	if check.IfNil(a.KAppController) || a.KAppController.IsReadOnly() {
		return process.ErrReadOnlyKAppMutation
	}

	return nil
}

// Transfer moves one asset from sender to tc.ToAddress. Once FixAuditChangesV7 is active it checks
// the whole transfer before moving anything, as a batch of one (see TransferBatch).
func (a *accountsKapp) Transfer(cType transaction.TXContract_ContractType, sender []byte, tc *transaction.TransferContract) (transaction.Transaction_TXResultCode, error) {
	if !a.forkController.FixAuditChangesV7() {
		return a.transferLegacy(cType, sender, tc)
	}

	return a.TransferBatch(cType, sender, []*transaction.TransferContract{tc})
}

// transferLegacy is Transfer before FixAuditChangesV7, where each step checks and then moves value
// before the next step runs. Its behaviour is kept unchanged, with the opening checks in
// resolveTransfer, to replay blocks before the fork activation epoch.
func (a *accountsKapp) transferLegacy(cType transaction.TXContract_ContractType, sender []byte, tc *transaction.TransferContract) (transaction.Transaction_TXResultCode, error) {
	target, resultCode, err := a.resolveTransfer(cType, sender, tc)
	if err != nil {
		return resultCode, err
	}

	acntSrc, acntDst := target.acntSrc, target.acntDst
	assetID, internalID, kda := target.assetID, target.internalID, target.kda
	ctx := a.KAppController.GetCurrentKAppContext()

	resultCode, err = a.processFixedRoyaltiesTransfer(tc, acntSrc, acntDst, kda)
	if err != nil {
		return resultCode, err
	}

	switch kda.AssetType {
	case kapps.KDAData_NonFungible:
		if a.forkController.FixAuditChangesV3() && tc.Amount != 1 {
			ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidAmount, common.ErrInvalidValue.Error())
			return transaction.Transaction_ContractInvalid, common.ErrInvalidValue
		}
		return a.processNonFungibleTransfer(assetID, internalID, acntSrc, acntDst)
	case kapps.KDAData_SemiFungible:
		resultCode, err := a.processPercentageRoyaltiesTransfer(tc, assetID, internalID, acntSrc, acntDst, kda)
		if err != nil {
			return resultCode, err
		}

		return a.processSemiFungibleTransfer(tc, assetID, internalID, acntSrc, acntDst, kda)
	case kapps.KDAData_Fungible:
		resultCode, err := a.processPercentageRoyaltiesTransfer(tc, assetID, internalID, acntSrc, acntDst, kda)
		if err != nil {
			return resultCode, err
		}

		return a.processFungibleTransfer(tc, assetID, acntSrc, acntDst, kda)
	default:
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidAssetType, common.ErrAssetTypeInvalid.Error())
		return transaction.Transaction_AssetTypeInvalid, common.ErrAssetTypeInvalid
	}
}

// resolvedTransfer is what Transfer has loaded and checked before it moves anything.
type resolvedTransfer struct {
	acntSrc    state.UserAccountHandler
	acntDst    state.UserAccountHandler
	assetID    []byte
	internalID []byte
	kda        *kapps.KDAData
}

// resolveTransfer runs the checks a transfer makes before anything else: execution mode, addresses,
// accounts, asset, pause state, transfer roles and the destination contract state. Both the legacy
// path and planTransfer start with it.
func (a *accountsKapp) resolveTransfer(cType transaction.TXContract_ContractType, sender []byte, tc *transaction.TransferContract) (*resolvedTransfer, transaction.Transaction_TXResultCode, error) {
	if err := a.checkReadOnly(); err != nil {
		return nil, transaction.Transaction_KAPPError, err
	}

	acntSrc, acntDst, resultCode, err := a.validateAndLoadAccounts(sender, tc)
	if err != nil {
		return nil, resultCode, err
	}

	assetID, internalID, kda, resultCode, err := a.loadKDA(tc.GetAssetID())
	if err != nil {
		return nil, resultCode, err
	}

	ctx := a.KAppController.GetCurrentKAppContext()

	if kda.Attributes.IsPaused {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldAssetPaused, process.ErrAssetIsPaused.Error())
		return nil, transaction.Transaction_AssetPaused, process.ErrAssetIsPaused
	}

	if a.forkController.EnableSmartContracts() {
		// check for transfer roles if SC fork enabled
		if !kda.IsTransferAllowed(sender, tc.GetToAddress()) {
			ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldTransferNotAllowed, process.ErrKDATransferNotAllowed.Error())
			return nil, transaction.Transaction_KDATransferNotAllowed, process.ErrKDATransferNotAllowed
		}
		// block transfer to uninitialized contract addresses
		// but only block on transfer actions, smart contract actions (such deploy or call) are allowed
		if cType != transaction.TXContract_SmartContractType &&
			a.isUninitializedContractAddress(tc.GetToAddress()) {
			ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldUninitializedContract, process.ErrContractAccountNotAllowed.Error())
			return nil, transaction.Transaction_AccountError, process.ErrContractAccountNotAllowed
		}
	}

	return &resolvedTransfer{
		acntSrc:    acntSrc,
		acntDst:    acntDst,
		assetID:    assetID,
		internalID: internalID,
		kda:        kda,
	}, transaction.Transaction_Ok, nil
}

func (a *accountsKapp) validateAndLoadAccounts(sender []byte, tc *transaction.TransferContract) (state.UserAccountHandler, state.UserAccountHandler, transaction.Transaction_TXResultCode, error) {
	ctx := a.KAppController.GetCurrentKAppContext()

	if len(tc.GetToAddress()) != a.pubkeyConv.Len() {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidToAddress, process.ErrInvalidRcvAddr.Error())
		return nil, nil, transaction.Transaction_AccountError, process.ErrInvalidRcvAddr
	}

	if bytes.Equal(sender, tc.GetToAddress()) {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldSameAddress, process.ErrSameSenderAndReceiverAddress.Error())
		return nil, nil, transaction.Transaction_SameAccountError, process.ErrSameSenderAndReceiverAddress
	}

	acntSrc, err := a.LoadUserAccount(sender)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldLoadSenderAccount, err.Error())
		return nil, nil, transaction.Transaction_LoadAccountError, err
	}

	acntDst, err := a.LoadUserAccount(tc.GetToAddress())
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldLoadReceiverAccount, err.Error())
		return nil, nil, transaction.Transaction_LoadAccountError, err
	}

	return acntSrc, acntDst, transaction.Transaction_Ok, nil
}

func (a *accountsKapp) loadKDA(kdaID []byte) ([]byte, []byte, *kapps.KDAData, transaction.Transaction_TXResultCode, error) {
	ctx := a.KAppController.GetCurrentKAppContext()
	parsedKDA := bytes.Split(kdaID, []byte(kapps.Sp))

	assetID := parsedKDA[0]
	if assetID == nil {
		assetID = kdautils.KLVIdentifier
	}

	_, kda, err := a.KAppController.GetKDAKApp().GetKDA(assetID)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldAssetNotFound, err.Error())
		return nil, nil, nil, transaction.Transaction_KAPPError, err
	}

	var internalID []byte
	if len(parsedKDA) > 1 {
		if !a.TokenTypeHasNonce(kda.AssetType) || len(parsedKDA) != 2 {
			ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidAssetID, common.ErrInvalidValue.Error())
			return nil, nil, nil, transaction.Transaction_ParameterInvalid, common.ErrInvalidValue
		}

		internalID = parsedKDA[1]
	}

	return assetID, internalID, kda, transaction.Transaction_Ok, nil
}

func (a *accountsKapp) ComputeRoyalties(kdaID []byte, amountToTransfer int64) (klvRoyalties int64, assetRoyalties int64, err error) {
	_, _, kda, _, err := a.loadKDA(kdaID)
	if err != nil {
		return 0, 0, err
	}

	return a.computeRoyalties(kda, amountToTransfer)
}

func (a *accountsKapp) computeRoyalties(kda *kapps.KDAData, amountToTransfer int64) (klvRoyalties int64, assetRoyalties int64, err error) {
	if kda.Royalties == nil {
		return 0, 0, nil
	}

	if kda.Royalties.TransferFixed > 0 {
		klvRoyalties = kda.Royalties.TransferFixed
	}

	if len(kda.Royalties.TransferPercentage) > 0 {
		assetRoyalties, err = kda.GetTransferRoyaltyByAmount(amountToTransfer, a.forkController.KdaFpr(), a.forkController.EnableSmartContracts())
		if err != nil {
			return 0, 0, err
		}
	}

	return klvRoyalties, assetRoyalties, nil
}

// computeSplitRoyalties pays one split its share of value: the checks of planSplitRoyalty, then the
// credit, cacher update and receipt of payRoyalty, which the batch path uses too.
func (a *accountsKapp) computeSplitRoyalties(address string, assetID []byte, assetType kapps.KDAData_EnumAssetType, acntSrc state.UserAccountHandler, value int64, percentage int64, royaltiesToPay *int64) (transaction.Transaction_TXResultCode, error) {
	split, resultCode, err := a.planSplitRoyalty(address, value, percentage, royaltiesToPay)
	if err != nil {
		return resultCode, err
	}

	return a.payRoyalty(&royaltyPlan{assetID: assetID, assetType: assetType}, split, acntSrc)
}

// paySplitRoyalties pays each split its share of value, in sorted key order. percentOf picks which split
// percentage applies: the fixed or the percentage transfer royalty.
//
// Royalties are skipped for SC senders, so these receipts never become a contract's output transfers;
// sorting changes receipt order only and needs no fork gate.
func (a *accountsKapp) paySplitRoyalties(
	splits map[string]*kapps.RoyaltySplitData,
	assetID []byte,
	assetType kapps.KDAData_EnumAssetType,
	acntSrc state.UserAccountHandler,
	value int64,
	percentOf func(*kapps.RoyaltySplitData) uint32,
	royaltiesToPay *int64,
) (transaction.Transaction_TXResultCode, error) {
	for _, key := range types.OrderedKeys(splits, true) {
		percentage := int64(percentOf(splits[key]))
		status, err := a.computeSplitRoyalties(key, assetID, assetType, acntSrc, value, percentage, royaltiesToPay)
		if err != nil {
			return status, err
		}
	}

	return transaction.Transaction_Ok, nil
}

func (a *accountsKapp) processFixedRoyaltiesTransfer(tc *transaction.TransferContract, acntSrc, acntDst state.UserAccountHandler, kda *kapps.KDAData) (transaction.Transaction_TXResultCode, error) {
	if core.IsSmartContractAddress(acntSrc.AddressBytes()) ||
		kda.Royalties == nil ||
		kda.Royalties.TransferFixed <= 0 {
		return transaction.Transaction_Ok, nil
	}

	ctx := a.KAppController.GetCurrentKAppContext()

	if a.forkController.EnableSmartContracts() && tc.KLVRoyalties != kda.Royalties.TransferFixed {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidRoyalties, common.ErrInvalidValue.Error())
		return transaction.Transaction_ParameterInvalid, common.ErrInvalidValue
	}

	balance := acntSrc.GetBalance(kdautils.KLVIdentifier, a.forkController.EnableSmartContracts())
	if balance < kda.Royalties.TransferFixed {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInsufficientFunds, process.ErrInsufficientFunds.Error())
		return transaction.Transaction_OutOfFunds, process.ErrInsufficientFunds
	}

	err := acntSrc.SubFromBalance(kda.Royalties.TransferFixed, kdautils.KLVIdentifier, a.forkController.EnableSmartContracts())
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldBalanceError, err.Error())
		return transaction.Transaction_BalanceError, err
	}

	if err := a.accountsCacher.UpdateUser(acntSrc); err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldSaveAccountError, err.Error())
		return transaction.Transaction_SaveAccountError, err
	}

	royaltiesFixedToPay := kda.Royalties.TransferFixed
	status, err := a.paySplitRoyalties(
		kda.Royalties.SplitRoyalties,
		kdautils.KLVIdentifier,
		kapps.KDAData_Fungible,
		acntSrc,
		kda.Royalties.TransferFixed,
		(*kapps.RoyaltySplitData).GetPercentTransferFixed,
		&royaltiesFixedToPay,
	)
	if err != nil {
		return status, err
	}

	if royaltiesFixedToPay <= 0 {
		return transaction.Transaction_Ok, nil
	}

	royaltyOwner, err := a.LoadUserAccount(kda.Royalties.Address)
	if !a.forkController.KdaFpr() {
		royaltyOwner, err = a.GetExistingUserAccount(kda.OwnerAddress)
	}
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldLoadRoyaltyAccount, err.Error())
		return transaction.Transaction_LoadAccountError, err
	}

	err = royaltyOwner.AddToBalance(royaltiesFixedToPay, kdautils.KLVIdentifier, a.forkController.EnableSmartContracts())
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldBalanceError, err.Error())
		return transaction.Transaction_BalanceError, err
	}

	if err := a.accountsCacher.UpdateUser(royaltyOwner); err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldSaveAccountError, err.Error())
		return transaction.Transaction_SaveAccountError, err
	}

	ctx.Receipts().Add(txProcess.NewReceipt(
		txProcess.Transfer,
		ctx.ContractID(),
		acntSrc.AddressBytes(),
		royaltyOwner.AddressBytes(),
		[]byte(strconv.FormatInt(royaltiesFixedToPay, 10)),
		kdautils.KLVIdentifier,
		nil,
		[]byte{byte(kapps.KDAData_Fungible)},
	))

	return transaction.Transaction_Ok, nil
}

// validatePercentageRoyaltiesTransfer checks the sender can pay the transfer and its percentage
// royalty out of its balance of assetID, less spent: the amount earlier transfers of the same
// batch already take from that balance (zero on the legacy path).
func (a *accountsKapp) validatePercentageRoyaltiesTransfer(tc *transaction.TransferContract, kda *kapps.KDAData, acntSrc state.UserAccountHandler, assetID []byte, spent int64) (int64, transaction.Transaction_TXResultCode, error) {
	if core.IsSmartContractAddress(acntSrc.AddressBytes()) ||
		kda.Royalties == nil ||
		len(kda.Royalties.TransferPercentage) <= 0 {
		return 0, transaction.Transaction_Ok, nil
	}

	ctx := a.KAppController.GetCurrentKAppContext()

	value := tc.GetAmount()
	if value <= 0 {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidAmount, common.ErrInvalidValue.Error())
		return 0, transaction.Transaction_ContractInvalid, common.ErrInvalidValue
	}

	royaltyAmount := int64(0)
	var err error

	if kda.Royalties != nil && len(kda.Royalties.TransferPercentage) > 0 {
		royaltyAmount, err = kda.GetTransferRoyaltyByAmount(value, a.forkController.KdaFpr(), a.forkController.EnableSmartContracts())
		if err != nil {
			ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidRoyalties, err.Error())
			return 0, transaction.Transaction_AccountError, err
		}
	}

	balance := acntSrc.GetBalance(assetID, a.forkController.EnableSmartContracts()) - spent
	if balance < value+royaltyAmount {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInsufficientFunds, process.ErrInsufficientFunds.Error())
		return 0, transaction.Transaction_OutOfFunds, process.ErrInsufficientFunds
	}

	return royaltyAmount, transaction.Transaction_Ok, nil
}

func (a *accountsKapp) processPercentageRoyaltiesTransfer(tc *transaction.TransferContract, assetID, internalID []byte, acntSrc, acntDst state.UserAccountHandler, kda *kapps.KDAData) (transaction.Transaction_TXResultCode, error) {
	royaltyAmount, status, err := a.validatePercentageRoyaltiesTransfer(tc, kda, acntSrc, assetID, 0)
	if err != nil {
		return status, err
	}

	if royaltyAmount <= 0 {
		return transaction.Transaction_Ok, nil
	}

	ctx := a.KAppController.GetCurrentKAppContext()

	if royaltyAmount != tc.GetKDARoyalties() {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidRoyalties, common.ErrInvalidValue.Error())
		return transaction.Transaction_ParameterInvalid, common.ErrInvalidValue
	}

	royaltiesToPay := royaltyAmount

	if a.forkController.FixMarketBuyOverflow() {
		err = acntSrc.SubFromBalance(royaltyAmount, assetID, a.forkController.EnableSmartContracts())
		if err != nil {
			ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldBalanceError, err.Error())
			return transaction.Transaction_BalanceError, err
		}
	}

	status, err = a.paySplitRoyalties(
		kda.Royalties.SplitRoyalties,
		assetID,
		kda.AssetType,
		acntSrc,
		royaltyAmount,
		(*kapps.RoyaltySplitData).GetPercentTransferPercentage,
		&royaltiesToPay,
	)
	if err != nil {
		return status, err
	}

	if royaltiesToPay <= 0 {
		return transaction.Transaction_Ok, nil
	}

	royaltyReceiver, err := a.LoadUserAccount(kda.Royalties.Address)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldLoadRoyaltyAccount, err.Error())
		return transaction.Transaction_LoadAccountError, err
	}

	if !a.forkController.FixMarketBuyOverflow() {
		err = acntSrc.SubFromBalance(royaltyAmount, assetID, a.forkController.EnableSmartContracts())
		if err != nil {
			ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldBalanceError, err.Error())
			return transaction.Transaction_BalanceError, err
		}
	}

	err = royaltyReceiver.AddToBalance(royaltiesToPay, assetID, a.forkController.EnableSmartContracts())
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldBalanceError, err.Error())
		return transaction.Transaction_BalanceError, err
	}

	if err := a.accountsCacher.UpdateUser(royaltyReceiver); err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldSaveAccountError, err.Error())
		return transaction.Transaction_SaveAccountError, err
	}

	ctx.Receipts().Add(txProcess.NewReceipt(
		txProcess.Transfer,
		ctx.ContractID(),
		acntSrc.AddressBytes(),
		royaltyReceiver.AddressBytes(),
		[]byte(strconv.FormatInt(royaltiesToPay, 10)),
		assetID,
		internalID,
		[]byte{byte(kda.AssetType)},
	))

	return transaction.Transaction_Ok, nil
}

func (a *accountsKapp) processNonFungibleTransfer(assetID, internalID []byte, acntSrc, acntDst state.UserAccountHandler) (transaction.Transaction_TXResultCode, error) {
	ctx := a.KAppController.GetCurrentKAppContext()

	data, err := acntSrc.SubInternalKDA(assetID, internalID, a.forkController)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldBalanceError, err.Error())
		return transaction.Transaction_BalanceError, err
	}

	if err := a.accountsCacher.UpdateUser(acntSrc); err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldSaveAccountError, err.Error())
		return transaction.Transaction_SaveAccountError, err
	}

	err = acntDst.AddInternalKDA(assetID, internalID, data)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldAssetError, err.Error())
		return transaction.Transaction_AssetError, err
	}

	if err := a.accountsCacher.UpdateUser(acntDst); err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldSaveAccountError, err.Error())
		return transaction.Transaction_SaveAccountError, err
	}

	ctx.Receipts().Add(txProcess.NewReceipt(
		txProcess.Transfer,
		ctx.ContractID(),
		acntSrc.AddressBytes(),
		acntDst.AddressBytes(),
		[]byte("1"),
		assetID,
		internalID,
		[]byte{byte(kapps.KDAData_NonFungible)},
	))

	return transaction.Transaction_Ok, nil
}

func (a *accountsKapp) processSemiFungibleTransfer(tc *transaction.TransferContract, assetID, internalID []byte, acntSrc, acntDst state.UserAccountHandler, kda *kapps.KDAData) (transaction.Transaction_TXResultCode, error) {
	ctx := a.KAppController.GetCurrentKAppContext()

	if !a.forkController.EnableSmartContracts() {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidAssetType, common.ErrAssetTypeInvalid.Error())
		return transaction.Transaction_AssetTypeInvalid, common.ErrAssetTypeInvalid
	}

	value := tc.GetAmount()
	if value <= 0 {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidAmount, common.ErrInvalidValue.Error())
		return transaction.Transaction_ContractInvalid, common.ErrInvalidValue
	}

	balance := acntSrc.GetBalanceWithNonce(assetID, internalID, a.forkController.EnableSmartContracts())
	if balance < value {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInsufficientFunds, process.ErrInsufficientFunds.Error())
		return transaction.Transaction_OutOfFunds, process.ErrInsufficientFunds
	}

	err := acntSrc.SubFromBalanceWithNonce(value, assetID, internalID, a.forkController.EnableSmartContracts())
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldBalanceError, err.Error())
		return transaction.Transaction_BalanceError, err
	}

	err = acntDst.AddToBalanceWithNonce(value, assetID, internalID, a.forkController.EnableSmartContracts())
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldBalanceError, err.Error())
		return transaction.Transaction_BalanceError, err
	}

	ctx.Receipts().Add(txProcess.NewReceipt(
		txProcess.Transfer,
		ctx.ContractID(),
		acntSrc.AddressBytes(),
		acntDst.AddressBytes(),
		[]byte(strconv.FormatInt(value, 10)),
		assetID,
		internalID,
		[]byte{byte(kapps.KDAData_SemiFungible)},
	))

	return transaction.Transaction_Ok, nil
}

func (a *accountsKapp) processFungibleTransfer(tc *transaction.TransferContract, assetID []byte, acntSrc, acntDst state.UserAccountHandler, kda *kapps.KDAData) (transaction.Transaction_TXResultCode, error) {
	ctx := a.KAppController.GetCurrentKAppContext()

	value := tc.GetAmount()
	if value <= 0 {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidAmount, common.ErrInvalidValue.Error())
		return transaction.Transaction_ContractInvalid, common.ErrInvalidValue
	}

	balance := acntSrc.GetBalance(assetID, a.forkController.EnableSmartContracts())
	if balance < value {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInsufficientFunds, process.ErrInsufficientFunds.Error())
		return transaction.Transaction_OutOfFunds, process.ErrInsufficientFunds
	}

	err := acntSrc.SubFromBalance(value, assetID, a.forkController.EnableSmartContracts())
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldBalanceError, err.Error())
		return transaction.Transaction_BalanceError, err
	}

	if err := a.accountsCacher.UpdateUser(acntSrc); err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldSaveAccountError, err.Error())
		return transaction.Transaction_SaveAccountError, err
	}

	err = acntDst.AddToBalance(value, assetID, a.forkController.EnableSmartContracts())
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldBalanceError, err.Error())
		return transaction.Transaction_BalanceError, err
	}

	if err := a.accountsCacher.UpdateUser(acntDst); err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldSaveAccountError, err.Error())
		return transaction.Transaction_SaveAccountError, err
	}

	ctx.Receipts().Add(txProcess.NewReceipt(
		txProcess.Transfer,
		ctx.ContractID(),
		acntSrc.AddressBytes(),
		acntDst.AddressBytes(),
		[]byte(strconv.FormatInt(value, 10)),
		assetID,
		nil,
		[]byte{byte(kapps.KDAData_Fungible)},
	))

	return transaction.Transaction_Ok, nil
}

type claimRecords struct {
	staking *kapps.StakingData
	kda     *kapps.KDAData
	userKDA *kapps.UserKDA
}

func (a *accountsKapp) ClaimBalance(
	claimType transaction.ClaimContract_EnumClaimType,
	assetID []byte,
	block *block.Block,
	acc state.UserAccountHandler,
	staking *kapps.StakingData,
	kda *kapps.KDAData,
	userKDA *kapps.UserKDA,
) (map[string]int64, error) {
	return a.claimBalance(claimType, assetID, block, acc, claimRecords{staking: staking, kda: kda, userKDA: userKDA}, true)
}

func (a *accountsKapp) claimBalance(
	claimType transaction.ClaimContract_EnumClaimType,
	assetID []byte,
	block *block.Block,
	acc state.UserAccountHandler,
	rec claimRecords,
	dropUncreditedAPRGain bool,
) (map[string]int64, error) {
	// Market claim does not update balance based on staking process, return here
	if claimType == transaction.ClaimContract_MarketClaim {
		return nil, nil
	}

	blockTime := block.GetTimestamp()
	epoch := block.GetEpoch()

	// compute gains
	gains, err := acc.Claim(claimType,
		assetID,
		epoch,
		blockTime,
		rec.staking,
		rec.kda,
		rec.userKDA,
		a.forkController,
	)
	gains, err = a.recordDroppedAPRGain(gains, err, assetID, dropUncreditedAPRGain)
	if err != nil {
		return nil, err
	}

	if claimType == transaction.ClaimContract_StakingClaim {
		if a.forkController.ClaimKFI() ||
			gains[string(assetID)] > 0 {
			rec.userKDA.LastClaim.Timestamp = blockTime
			rec.userKDA.LastClaim.Epoch = epoch
		}
	}

	// From FixAuditChangesV7 the gains are credited in asset order, so the first failing credit is the same on every node.
	for _, key := range a.gainAssets(gains) {
		value := gains[key]
		if value > 0 {
			var userKDAToUpdate *kapps.UserKDA
			if bytes.Equal([]byte(key), assetID) {
				userKDAToUpdate = rec.userKDA
			}

			err = acc.AddToBalance(value, []byte(key), a.forkController.EnableSmartContracts(), userKDAToUpdate)
			if err != nil {
				return nil, err
			}
		}
	}

	return gains, nil
}

// gainAssets returns the assets of a claim's gains, in asset order from FixAuditChangesV7 and in map order before.
func (a *accountsKapp) gainAssets(gains map[string]int64) []string {
	return types.OrderedKeys(gains, a.forkController.FixAuditChangesV7())
}

// checkPausedStakingAsset refuses, once FixAuditChangesV6 is active, the staking operations on a
// paused asset, whatever the interest type of its pool. ClaimStaking, Freeze, Unfreeze and Withdraw
// all run the claim, so refusing only the first would let a Freeze top-up collect the rewards
// anyway. A paused reward currency of another asset's pool refuses nothing here: that pool keeps
// paying it.
func (a *accountsKapp) checkPausedStakingAsset(kda *kapps.KDAData) (transaction.Transaction_TXResultCode, error) {
	if !a.forkController.FixAuditChangesV6() ||
		!kda.GetAttributes().GetIsPaused() {
		return transaction.Transaction_Ok, nil
	}

	ctx := a.KAppController.GetCurrentKAppContext()
	ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldAssetPaused, process.ErrAssetIsPaused.Error())

	return transaction.Transaction_AssetPaused, process.ErrAssetIsPaused
}

// stakingClaimState is what a claim on an asset's staking pool reads and writes back.
type stakingClaimState struct {
	stakingKapp state.KAppAccountHandler
	kdaKapp     state.KAppAccountHandler
	claimRecords
}

// loadStakingClaimState loads the staking, asset and holder records of a claim on the asset's pool,
// and refuses a paused asset.
func (a *accountsKapp) loadStakingClaimState(
	ownerAcc state.UserAccountHandler,
	assetID []byte,
) (*stakingClaimState, transaction.Transaction_TXResultCode, error) {
	stakingKapp, staking, err := a.KAppController.GetKDAKApp().GetStaking(assetID)
	if err != nil {
		return nil, transaction.Transaction_AssetError, err
	}

	kdaKapp, kda, err := a.KAppController.GetKDAKApp().GetKDA(assetID)
	if err != nil {
		return nil, transaction.Transaction_KAPPError, err
	}

	userKDA, err := ownerAcc.GetUserKDA(assetID, nil, a.forkController.EnableSmartContracts())
	if err != nil {
		return nil, transaction.Transaction_AccountError, err
	}

	if resultCode, errPaused := a.checkPausedStakingAsset(kda); errPaused != nil {
		return nil, resultCode, errPaused
	}

	return &stakingClaimState{
		stakingKapp:  stakingKapp,
		kdaKapp:      kdaKapp,
		claimRecords: claimRecords{staking: staking, kda: kda, userKDA: userKDA},
	}, transaction.Transaction_Ok, nil
}

func (a *accountsKapp) recordDroppedAPRGain(gains map[string]int64, err error, assetID []byte, drop bool) (map[string]int64, error) {
	if !drop || !errors.Is(err, state.ErrAPRGainDropped) {
		return gains, err
	}

	ctx := a.KAppController.GetCurrentKAppContext()
	ctx.Receipts().Add(txProcess.NewReceipt(txProcess.Warning, ctx.ContractID(), []byte(common.ErrFieldAPRGainDropped), assetID))

	return nil, nil
}

func (a *accountsKapp) updateFPRTotalStake(
	block *block.Block,
	assetID []byte,
	staking *kapps.StakingData,
) error {
	if !a.forkController.BigBucketsCompute() {
		return nil
	}

	if bytes.Equal(assetID, kdautils.KLVIdentifier) ||
		bytes.Equal(assetID, kdautils.KFIIdentifier) ||
		staking.InterestType != kapps.StakingData_FPRI {
		return nil
	}

	for _, fpr := range staking.FPR {
		if fpr.Epoch == block.GetEpoch()+1 {
			fpr.TotalStaked = staking.TotalStaked
			break
		}
	}

	return nil
}

func (a *accountsKapp) Freeze(sender []byte, tc *transaction.FreezeContract) (transaction.Transaction_TXResultCode, error) {
	if err := a.checkReadOnly(); err != nil {
		return transaction.Transaction_KAPPError, err
	}

	ctx := a.KAppController.GetCurrentKAppContext()

	assetID := tc.GetAssetID()
	if assetID == nil {
		assetID = kdautils.KLVIdentifier
	}

	minAmount := a.KAppController.GetProposalController().GetParameterInt(kapps.EnumParameter_MinKLVBucketAmount)
	value := tc.GetAmount()
	if (bytes.Equal(assetID, kdautils.KLVIdentifier) &&
		value < minAmount) ||
		value <= 0 {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidAmount, common.ErrInvalidValue.Error())
		return transaction.Transaction_ValueInvalid, common.ErrInvalidValue
	}

	ownerAcc, err := a.GetExistingUserAccount(sender)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldLoadSenderAccount, err.Error())
		return transaction.Transaction_LoadAccountError, err
	}

	buckets := ownerAcc.GetBuckets(tc.GetAssetID(), a.forkController.EnableSmartContracts())
	if len(buckets) >= int(a.KAppController.GetProposalController().GetParameterInt(kapps.EnumParameter_MaxBucketSize)) {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldMaxBucketsExceeded, common.ErrMaxBucketsExceeded.Error())
		return transaction.Transaction_BucketsExceeded, common.ErrMaxBucketsExceeded
	}

	kdaKapp, kda, err := a.KAppController.GetKDAKApp().GetKDA(assetID)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldAssetNotFound, err.Error())
		return transaction.Transaction_KAPPError, err
	}

	if kda.AssetType != kapps.KDAData_Fungible {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidAssetType, common.ErrAssetTypeInvalid.Error())
		return transaction.Transaction_AssetTypeInvalid, common.ErrAssetTypeInvalid
	}

	stakingKapp, staking, err := a.KAppController.GetKDAKApp().GetStaking(assetID)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldStakingError, err.Error())
		return transaction.Transaction_KAPPError, err
	}

	userKDA, err := ownerAcc.GetUserKDA(assetID, nil, a.forkController.EnableSmartContracts())
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldAssetNotFound, err.Error())
		return transaction.Transaction_AssetError, err
	}

	if resultCode, errPaused := a.checkPausedStakingAsset(kda); errPaused != nil {
		return resultCode, errPaused
	}

	var bucketID = assetID
	if bytes.Equal(assetID, kdautils.KLVIdentifier) || bytes.Equal(assetID, kdautils.KFIIdentifier) {
		bucketID = kdautils.ToBucketID(a.hasher, ctx.Block().GetRandSeed(), sender, assetID, ctx.TxNonce(), ctx.ContractID(), tc.GetAmount())

		// Inside a contract call the ID ignores the outer sender and tx, so equal freezes in one tx, or by
		// two users at the same nonce in one block, collide. Merging into a delegated bucket would drop
		// its delegation while the validator still books it.
		if a.forkController.FixAuditChangesV6() && len(userKDA.GetBuckets()[hex.EncodeToString(bucketID)].GetDelegation()) > 0 {
			ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidBucketID, common.ErrBucketAlreadyDelegated.Error())
			return transaction.Transaction_BucketIDInvalid, common.ErrBucketAlreadyDelegated
		}
	}

	gains, err := a.ClaimBalance(transaction.ClaimContract_StakingClaim, assetID, ctx.Block(), ownerAcc, staking, kda, userKDA)
	if err != nil && !errors.Is(err, state.ErrClaimNotAvailable) {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldClaimError, err.Error())
		return transaction.Transaction_ClaimError, err
	}

	balance := ownerAcc.GetBalance(assetID, a.forkController.EnableSmartContracts())
	if balance < value {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInsufficientFunds, process.ErrInsufficientFunds.Error())
		return transaction.Transaction_OutOfFunds, process.ErrInsufficientFunds
	}

	err = ownerAcc.SubFromBalance(value, assetID, a.forkController.EnableSmartContracts(), userKDA)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldBalanceError, err.Error())
		return transaction.Transaction_BalanceError, err
	}

	err = ownerAcc.Freeze(assetID, bucketID, value, staking, userKDA, state.FreezeOptions{
		BlockEpoch:       ctx.Block().GetEpoch(),
		BlockTime:        ctx.Block().GetTimestamp(),
		NewStakingFlow:   a.forkController.FixStakingBuckets(),
		KeepStakeHistory: a.forkController.FixAuditChangesV5(),
	})
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldFreezeError, err.Error())
		return transaction.Transaction_FreezeError, err
	}

	err = ownerAcc.SetUserKDA(assetID, nil, userKDA)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldKAppError, err.Error())
		return transaction.Transaction_AssetError, err
	}

	if err := a.accountsCacher.UpdateUser(ownerAcc); err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldSaveAccountError, err.Error())
		return transaction.Transaction_SaveAccountError, err
	}

	err = a.updateFPRTotalStake(ctx.Block(), assetID, staking)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldStakingError, err.Error())
		return transaction.Transaction_SetStakingErr, err
	}

	err = a.KAppController.GetKDAKApp().SetStaking(stakingKapp, assetID, staking)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldStakingError, err.Error())
		return transaction.Transaction_SetStakingErr, err
	}

	if err := a.accountsCacher.UpdateKapp(stakingKapp); err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldSaveAccountError, err.Error())
		return transaction.Transaction_SaveAccountError, err
	}

	err = a.KAppController.GetKDAKApp().SetKDA(kdaKapp, assetID, kda)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldKAppError, err.Error())
		return transaction.Transaction_KAPPError, err
	}

	if err := a.accountsCacher.UpdateKapp(kdaKapp); err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldSaveAccountError, err.Error())
		return transaction.Transaction_SaveAccountError, err
	}

	a.addStakingGainReceipts(ctx, sender, assetID, gains, staking.InterestType, kda, false)

	ctx.SetReturnData([][]byte{bucketID})

	ctx.Receipts().Add(txProcess.NewReceipt(
		txProcess.Freeze,
		ctx.ContractID(),
		bucketID,
		ownerAcc.AddressBytes(),
		assetID,
		[]byte(strconv.FormatInt(value, 10)),
	))

	return transaction.Transaction_Ok, nil
}

func (a *accountsKapp) Unfreeze(
	sender []byte,
	tc *transaction.UnfreezeContract,
) (transaction.Transaction_TXResultCode, error) {
	if err := a.checkReadOnly(); err != nil {
		return transaction.Transaction_KAPPError, err
	}

	ctx := a.KAppController.GetCurrentKAppContext()

	// Retrieve owner account
	ownerAcc, err := a.GetExistingUserAccount(sender)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldLoadSenderAccount, err.Error())
		return transaction.Transaction_LoadAccountError, err
	}

	assetID := tc.GetAssetID()
	if assetID == nil {
		assetID = kdautils.KLVIdentifier
	}

	kdaKapp, kda, err := a.KAppController.GetKDAKApp().GetKDA(assetID)
	if err != nil {
		return transaction.Transaction_KAPPError, err
	}

	if kda.AssetType != kapps.KDAData_Fungible {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidAssetType, common.ErrAssetTypeInvalid.Error())
		return transaction.Transaction_AssetError, common.ErrAssetTypeInvalid
	}

	stakingKapp, staking, err := a.KAppController.GetKDAKApp().GetStaking(assetID)
	if err != nil {
		return transaction.Transaction_AssetError, err
	}

	// Retrieve user KDA
	userKDA, err := ownerAcc.GetUserKDA(assetID, nil, a.forkController.EnableSmartContracts())
	if err != nil {
		return transaction.Transaction_AssetError, err
	}

	if resultCode, errPaused := a.checkPausedStakingAsset(kda); errPaused != nil {
		return resultCode, errPaused
	}

	// Claim any pending rewards
	gains, err := a.ClaimBalance(
		transaction.ClaimContract_StakingClaim,
		assetID,
		ctx.Block(),
		ownerAcc,
		staking,
		kda,
		userKDA,
	)
	if err != nil && !errors.Is(err, state.ErrClaimNotAvailable) {
		return transaction.Transaction_ClaimError, err
	}

	// Perform the unfreeze operation
	delegationAddress, unfrozenAmount, txResCode, err := a.processUnfreezeLogic(
		ownerAcc,
		assetID,
		tc,
		staking,
		userKDA,
	)
	if err != nil {
		return txResCode, err
	}

	// Update KDA and Staking info
	if txResCode, err := a.updateAccountState(ownerAcc, assetID, userKDA, stakingKapp, kdaKapp, kda, staking); err != nil {
		return txResCode, err
	}

	// Receipts for unfreezing
	ctx.Receipts().Add(txProcess.NewReceipt(
		txProcess.Unfreeze,
		ctx.ContractID(),
		tc.GetBucketID(),
		[]byte(
			strconv.FormatInt(int64(ctx.Block().GetEpoch()+staking.GetMinEpochsToWithdraw()), 10),
		),
		ownerAcc.AddressBytes(),
		assetID,
		[]byte(strconv.FormatInt(unfrozenAmount, 10)),
	))

	// Receipts for gains
	a.addStakingGainReceipts(ctx, ownerAcc.AddressBytes(), assetID, gains, staking.InterestType, kda, true)

	// Receipts for delegation if applicable
	if delegationAddress != nil {
		ctx.Receipts().Add(txProcess.NewReceipt(
			txProcess.Delegate,
			ctx.ContractID(),
			ownerAcc.AddressBytes(),
			tc.GetBucketID(),
			nil,
			[]byte(strconv.FormatInt(unfrozenAmount, 10)),
		))
	}

	if txResCode, err := a.handleProposalVotesOnUnfreeze(ownerAcc, assetID, sender, unfrozenAmount); err != nil {
		return txResCode, err
	}

	return transaction.Transaction_Ok, nil
}

// Handles the unfreeze logic including delegation
func (a *accountsKapp) processUnfreezeLogic(
	ownerAcc state.UserAccountHandler,
	assetID []byte,
	tc *transaction.UnfreezeContract,
	staking *kapps.StakingData,
	userKDA *kapps.UserKDA,
) ([]byte, int64, transaction.Transaction_TXResultCode, error) {
	epoch := a.KAppController.GetCurrentKAppContext().Block().GetEpoch()
	delegationAddress, unfrozenAmount, err := ownerAcc.Unfreeze(
		assetID,
		tc.GetBucketID(),
		epoch,
		staking,
		userKDA,
		a.forkController.FixStakingBuckets(),
	)
	if err != nil {
		return nil, 0, transaction.Transaction_UnfreezeError, err
	}

	if delegationAddress != nil {
		resultCode, err := a.KAppController.GetValidatorsKApp().Undelegate(
			epoch, delegationAddress, ownerAcc.AddressBytes(), &transaction.UndelegateContract{BucketID: tc.GetBucketID()})
		if err != nil {
			return nil, 0, resultCode, err
		}
		if a.forkController.EnableSmartContracts() {
			_, _, err = ownerAcc.Undelegate(tc.GetBucketID(), userKDA)
			if err != nil {
				return nil, 0, transaction.Transaction_UndelegateError, err
			}
		}
	}

	return delegationAddress, unfrozenAmount, transaction.Transaction_Ok, nil
}

func (a *accountsKapp) addClaimReceipts(
	ctx kapp.KappContext,
	ownerAddrBytes, assetID, assetBytes []byte,
	gain int64,
	interestType kapps.StakingData_EnumInterestType,
	kda *kapps.KDAData,
) {
	a.addGainReceipts(ctx, gainReceipt{
		from:      claimAddress(interestType),
		owner:     ownerAddrBytes,
		assetID:   assetID,
		asset:     assetBytes,
		gain:      gain,
		assetType: txProcess.AssetTypeReceipt(a.forkController.ClaimKFI(), assetID, assetBytes, kda),
		claimType: transaction.ClaimContract_StakingClaim,
	})
}

// addStakingGainReceipts records the receipts of every gain of a staking claim on assetID, in gainAssets
// order, and returns how many gains it recorded. With skipEmpty, a gain that is not positive gets none.
func (a *accountsKapp) addStakingGainReceipts(
	ctx kapp.KappContext,
	ownerAddrBytes, assetID []byte,
	gains map[string]int64,
	interestType kapps.StakingData_EnumInterestType,
	kda *kapps.KDAData,
	skipEmpty bool,
) int {
	recorded := 0
	for _, asset := range a.gainAssets(gains) {
		gain := gains[asset]
		if skipEmpty && gain <= 0 {
			continue
		}

		a.addClaimReceipts(ctx, ownerAddrBytes, assetID, []byte(asset), gain, interestType, kda)
		recorded++
	}

	return recorded
}

// gainReceipt is one claimed gain: asset paid to owner from the from address, out of a claim on assetID.
type gainReceipt struct {
	from, owner, assetID, asset []byte
	gain                        int64
	assetType                   []byte
	claimType                   transaction.ClaimContract_EnumClaimType
}

// addGainReceipts records the Transfer and Claim receipts of one claimed gain.
func (a *accountsKapp) addGainReceipts(ctx kapp.KappContext, r gainReceipt) {
	gainAsset := txProcess.AssetGainReceipt(a.forkController.ClaimKFI(), r.assetID, r.asset)
	value := []byte(strconv.FormatInt(r.gain, 10))

	ctx.Receipts().Add(txProcess.NewReceipt(
		txProcess.Transfer,
		ctx.ContractID(),
		r.from,
		r.owner,
		value,
		gainAsset,
		nil,
		r.assetType,
	))

	ctx.Receipts().Add(txProcess.NewReceipt(
		txProcess.Claim,
		ctx.ContractID(),
		value,
		nil,
		nil,
		r.assetID,
		gainAsset,
		[]byte(strconv.FormatInt(int64(r.claimType.Enum().Number()), 10)),
	))
}

// Updates account state with the new KDA and Staking data
func (a *accountsKapp) updateAccountState(
	ownerAcc state.UserAccountHandler,
	assetID []byte,
	userKDA *kapps.UserKDA,
	stakingKapp, kdaKapp state.KAppAccountHandler,
	kda *kapps.KDAData,
	staking *kapps.StakingData,
) (transaction.Transaction_TXResultCode, error) {
	if err := ownerAcc.SetUserKDA(assetID, nil, userKDA); err != nil {
		return transaction.Transaction_AssetError, err
	}

	if err := a.accountsCacher.UpdateUser(ownerAcc); err != nil {
		return transaction.Transaction_SaveAccountError, err
	}

	if err := a.updateFPRTotalStake(a.KAppController.GetCurrentKAppContext().Block(), assetID, staking); err != nil {
		return transaction.Transaction_SetStakingErr, err
	}

	if err := a.KAppController.GetKDAKApp().SetStaking(stakingKapp, assetID, staking); err != nil {
		return transaction.Transaction_SetStakingErr, err
	}

	if err := a.accountsCacher.UpdateKapp(stakingKapp); err != nil {
		return transaction.Transaction_SaveAccountError, err
	}

	if err := a.KAppController.GetKDAKApp().SetKDA(kdaKapp, assetID, kda); err != nil {
		return transaction.Transaction_KAPPError, err
	}

	if err := a.accountsCacher.UpdateKapp(kdaKapp); err != nil {
		return transaction.Transaction_SaveAccountError, err
	}

	return transaction.Transaction_Ok, nil
}

type proposalVoteUpdate struct {
	proposalKapp   state.KAppAccountHandler
	controller     *kapps.ProposalController
	encodedAddr    string
	unfrozenAmount int64
	ownerAcc       state.UserAccountHandler
	userKDA        *kapps.UserKDA
	// activeIDs is every proposal id in any of the controller's buckets, the proposals still
	// active; used to drop index entries for the rest without a read.
	activeIDs map[uint64]struct{}
	// kfiStaked reads the KFI staking total once for this unfreeze, which is the scope that is
	// actually safe: nothing between the first proposal it touches and the last changes the total,
	// but a transaction can carry several unfreeze contracts and each one lowers it, so the memo
	// must not outlive one call. It used to be reloaded and unmarshalled once per proposal.
	kfiStaked func() (int64, error)
}

func (a *accountsKapp) handleProposalVotesOnUnfreeze(
	ownerAcc state.UserAccountHandler,
	assetID, sender []byte,
	unfrozenAmount int64,
) (transaction.Transaction_TXResultCode, error) {
	if !bytes.Equal(assetID, kdautils.KFIIdentifier) {
		return transaction.Transaction_Ok, nil
	}

	proposalKapp, _, controller, err := a.KAppController.GetProposalKApp().GetProposal(0)
	if err != nil {
		return transaction.Transaction_AccountError, err
	}

	userKDA, err := ownerAcc.GetUserKDA(assetID, nil, a.forkController.EnableSmartContracts())
	if err != nil {
		return transaction.Transaction_AccountError, err
	}

	update := proposalVoteUpdate{
		proposalKapp:   proposalKapp,
		controller:     controller,
		encodedAddr:    hex.EncodeToString(sender),
		unfrozenAmount: unfrozenAmount,
		ownerAcc:       ownerAcc,
		userKDA:        userKDA,
		kfiStaked: sync.OnceValues(func() (int64, error) {
			_, stakedKFI, err := a.KAppController.GetKDAKApp().GetStaking(kdautils.KFIIdentifier)
			if err != nil {
				return 0, err
			}

			return stakedKFI.TotalStaked, nil
		}),
	}

	if a.forkController.FixAuditChangesV5() {
		err = a.processIndexedProposalVotes(update)
	} else {
		err = a.scanActiveProposals(update, nil, math.MaxUint64)
	}

	if err != nil {
		return transaction.Transaction_AccountError, err
	}

	if err := a.accountsCacher.UpdateKapp(proposalKapp); err != nil {
		return transaction.Transaction_AccountError, err
	}

	return transaction.Transaction_Ok, nil
}

// processIndexedProposalVotes walks the caller's own vote index instead of every active proposal,
// rebuilds it in the same pass and writes it back only when the rebuilt index differs from the
// stored one. skip holds every id seen, so a duplicate is applied once and the pre-fork scan
// below leaves indexed proposals alone.
func (a *accountsKapp) processIndexedProposalVotes(update proposalVoteUpdate) error {
	proposalKApp := a.KAppController.GetProposalKApp()

	entries, err := proposalKApp.GetAccountProposalVotes(update.proposalKapp, update.encodedAddr)
	if err != nil {
		return err
	}

	// Only the entries below need the set of proposals that are still active, so an empty index
	// does not pay to build it. The scan further down still runs either way: an empty index does
	// not mean the account never voted, because a vote cast before the fork is in no index.
	if len(entries) > 0 {
		update.activeIDs = kdautils.ActiveProposalIDs(update.controller)
	}

	skip := make(map[uint64]struct{}, len(entries))
	kept := make([]kapp.ProposalVoteIndexEntry, 0, len(entries))

	for _, entry := range entries {
		if _, seen := skip[entry.ProposalID]; seen {
			continue
		}
		skip[entry.ProposalID] = struct{}{}

		rebuilt, err := a.rebuildIndexEntry(update, entry)
		if err != nil {
			return err
		}

		if rebuilt != nil {
			kept = append(kept, *rebuilt)
		}
	}

	if !slices.Equal(kept, entries) {
		if err := proposalKApp.SetAccountProposalVotes(update.proposalKapp, update.encodedAddr, kept); err != nil {
			return err
		}
	}

	// Votes cast before the fork are in no index, so the proposals that can still hold one are
	// scanned as well, minus what the index covered. That is every active proposal created
	// before the fork, which is every active id at or below the recorded bound: ids are handed
	// out in order, so one number separates the proposals that predate the fork from the rest.
	// Those ids settle and leave the buckets, so this walk reads less and less, and nothing at
	// all once they are gone. There is deliberately no epoch cut-off: a pre-fork proposal that
	// outlives its EpochEnd unsettled would otherwise stop being scanned while its vote counts.
	idBound, err := proposalKApp.PreForkVoteIDBound(update.proposalKapp, update.controller)
	if err != nil {
		return err
	}

	return a.scanActiveProposals(update, skip, idBound)
}

// rebuildIndexEntry is what one index entry becomes after the unfreeze: nil when its proposal is
// in no active bucket, decided without a read; the entry as it is when the remaining frozen
// balance still covers it, also without a read; otherwise the vote that remains once the proposal
// is read and shrunk, nil if nothing is left of it.
func (a *accountsKapp) rebuildIndexEntry(
	update proposalVoteUpdate,
	entry kapp.ProposalVoteIndexEntry,
) (*kapp.ProposalVoteIndexEntry, error) {
	if _, active := update.activeIDs[entry.ProposalID]; !active {
		return nil, nil
	}

	if entry.Amount <= update.userKDA.FrozenBalance {
		return &entry, nil
	}

	// The entry can outlive the record, so a proposal that is gone drops the entry rather than
	// failing the unfreeze.
	proposal, err := a.KAppController.GetProposalKApp().GetProposalData(update.proposalKapp, entry.ProposalID)
	if err != nil {
		if errors.Is(err, common.ErrProposalNotFound) {
			return nil, nil
		}

		return nil, err
	}

	remaining, err := a.shrinkVoteIfUncovered(update, proposal, entry.ProposalID)
	if err != nil || remaining == nil {
		return nil, err
	}

	return &kapp.ProposalVoteIndexEntry{ProposalID: entry.ProposalID, Amount: remaining.Amount}, nil
}

// scanActiveProposals is the walk over the active proposals, in ascending EpochEnd order so the
// receipts it emits come out the same on every node: the controller's map has no order of its
// own, and while receipts are not committed to state there is no reason to let them differ.
func (a *accountsKapp) scanActiveProposals(update proposalVoteUpdate, skip map[uint64]struct{}, idBound uint64) error {
	return types.NewDeterministicMap(update.controller.GetActiveProposals()).Each(
		func(_ uint32, bucket *kapps.ActiveProposals) error {
			return a.processActiveProposal(update, bucket, skip, idBound)
		},
	)
}

// shrinkVoteIfUncovered applies the unfreeze to the caller's vote on proposal when the remaining
// frozen balance no longer covers it, and returns the vote that remains — the record as it stands
// when nothing had to change, so an index that overstated it is corrected from the proposal — or
// nil when the caller no longer votes on it.
func (a *accountsKapp) shrinkVoteIfUncovered(
	update proposalVoteUpdate,
	proposal *kapps.ProposalData,
	id uint64,
) (*kapps.ProposalData_VoteDetail, error) {
	voter, err := a.KAppController.GetProposalKApp().GetVoter(update.proposalKapp, proposal, id, update.encodedAddr)
	if err != nil {
		return nil, err
	}
	if voter == nil {
		return nil, nil
	}

	if voter.Amount > update.userKDA.FrozenBalance {
		voter, err = a.updateVoterAndProposal(update, voter, proposal, id)
		if err != nil {
			return nil, err
		}

		if err := a.updateProposalTotalStaked(update, proposal); err != nil {
			return nil, err
		}

		// Nothing on the unfreeze path changes the controller, so it is not rewritten: passing
		// it would marshal every bucket and parameter once per proposal touched, for identical
		// bytes.
		if err := a.KAppController.GetProposalKApp().SetProposal(update.proposalKapp, id, proposal, nil); err != nil {
			return nil, err
		}
	}

	return voter, nil
}

// processActiveProposal walks one bucket. An id above idBound was created after the fork, so its
// votes are all indexed and the index pass above has already applied them: skipping it here is
// what keeps a proposal created after the fork from putting the old per-proposal read back on
// every unfreeze for as long as its bucket lives.
func (a *accountsKapp) processActiveProposal(
	update proposalVoteUpdate,
	activeProposals *kapps.ActiveProposals,
	skip map[uint64]struct{},
	idBound uint64,
) error {
	// GetProposalIDs, not the field: the buckets come back from protobuf, which can hold a nil
	// map value, and a nil bucket must not panic the unfreeze. ActiveProposalIDs reads them the
	// same way.
	for _, id := range activeProposals.GetProposalIDs() {
		if _, handled := skip[id]; handled {
			continue
		}

		if id > idBound {
			continue
		}

		// A missing record here fails the unfreeze, as it always has on this path; the index
		// path tolerates it because its entries can outlive the record.
		proposal, err := a.KAppController.GetProposalKApp().GetProposalData(update.proposalKapp, id)
		if err != nil {
			return err
		}

		if _, err := a.shrinkVoteIfUncovered(update, proposal, id); err != nil {
			return err
		}
	}

	return nil
}

func (a *accountsKapp) updateVoterAndProposal(
	update proposalVoteUpdate,
	voter *kapps.ProposalData_VoteDetail,
	proposal *kapps.ProposalData,
	proposalID uint64,
) (*kapps.ProposalData_VoteDetail, error) {
	proposalKApp := a.KAppController.GetProposalKApp()
	votesToRemove := update.unfrozenAmount
	receiptAmount := int64(0)
	var remaining *kapps.ProposalData_VoteDetail

	if votesToRemove >= voter.Amount || a.isBelowMinimumVote(voter.Amount-votesToRemove) {
		votesToRemove = voter.Amount
		if err := proposalKApp.RemoveVoter(update.proposalKapp, proposal, proposalID, update.encodedAddr); err != nil {
			return nil, err
		}
	} else {
		voter.Amount -= votesToRemove
		receiptAmount = voter.Amount
		remaining = voter
		if err := proposalKApp.SetVoter(update.proposalKapp, proposal, proposalID, update.encodedAddr, voter); err != nil {
			return nil, err
		}
	}

	proposal.Votes[int32(voter.Type)] -= votesToRemove

	receipt := txProcess.NewReceipt(
		txProcess.ProposalVote,
		a.KAppController.GetCurrentKAppContext().ContractID(),
		[]byte(strconv.FormatUint(proposalID, 10)),
		update.ownerAcc.AddressBytes(),
		[]byte(strconv.FormatInt(int64(voter.Type), 10)),
		[]byte(strconv.FormatInt(receiptAmount, 10)),
	)
	a.KAppController.GetCurrentKAppContext().Receipts().Add(receipt)

	return remaining, nil
}

// isBelowMinimumVote reports whether an amount is below the minimum. Without it an account could vote the minimum, unfreeze down to dust and keep its voter key.
func (a *accountsKapp) isBelowMinimumVote(amount int64) bool {
	return a.forkController.FixAuditChangesV7() &&
		amount < a.KAppController.GetProposalController().GetParameterInt(kapps.EnumParameter_MinKFIVoteAmount)
}

func (a *accountsKapp) updateProposalTotalStaked(update proposalVoteUpdate, proposal *kapps.ProposalData) error {
	if !a.forkController.EnableSmartContracts() {
		return nil
	}

	total, err := update.kfiStaked()
	if err != nil {
		return err
	}

	proposal.TotalStaked = total

	return nil
}

func (a *accountsKapp) Delegate(sender []byte, tc *transaction.DelegateContract) (transaction.Transaction_TXResultCode, error) {
	if err := a.checkReadOnly(); err != nil {
		return transaction.Transaction_KAPPError, err
	}

	ctx := a.KAppController.GetCurrentKAppContext()

	if len(tc.GetToAddress()) != a.pubkeyConv.Len() {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidToAddress, process.ErrInvalidRcvAddr.Error())
		return transaction.Transaction_AccountError, process.ErrInvalidRcvAddr
	}

	if len(tc.GetBucketID()) == 0 {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidBucketID, process.ErrInvalidArgument.Error())
		return transaction.Transaction_BucketIDInvalid, process.ErrInvalidArgument
	}

	ownerAcc, err := a.GetExistingUserAccount(sender)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldLoadSenderAccount, err.Error())
		return transaction.Transaction_LoadAccountError, err
	}

	stakingKapp, staking, err := a.KAppController.GetKDAKApp().GetStaking(kdautils.KLVIdentifier)
	if err != nil {
		return transaction.Transaction_AssetError, err
	}

	kdaKapp, kda, err := a.KAppController.GetKDAKApp().GetKDA(kdautils.KLVIdentifier)
	if err != nil {
		return transaction.Transaction_KAPPError, err
	}

	userKDA, err := ownerAcc.GetUserKDA(kdautils.KLVIdentifier, nil, a.forkController.EnableSmartContracts())
	if err != nil {
		return transaction.Transaction_AccountError, err
	}

	// claim current staking...
	gains, err := a.ClaimBalance(transaction.ClaimContract_StakingClaim, kdautils.KLVIdentifier, ctx.Block(), ownerAcc, staking, kda, userKDA)
	if err != nil && !errors.Is(err, state.ErrClaimNotAvailable) {
		return transaction.Transaction_ClaimError, err
	}

	var updateValidator [][]byte
	var resultCode transaction.Transaction_TXResultCode
	resultCode, updateValidator, err = a.KAppController.GetValidatorsKApp().Delegate(sender, ctx.Block().GetTimestamp(), ctx.Block().GetEpoch(), tc)
	if err != nil {
		return resultCode, err
	}

	// set new delegation address on account
	amountDelegated, err := ownerAcc.Delegate(tc.BucketID, tc.GetToAddress(), userKDA)
	if err != nil {
		return transaction.Transaction_DeletegateError, err
	}

	err = ownerAcc.SetUserKDA(kdautils.KLVIdentifier, nil, userKDA)
	if err != nil {
		return transaction.Transaction_AssetError, err
	}

	if err := a.accountsCacher.UpdateUser(ownerAcc); err != nil {
		return transaction.Transaction_SaveAccountError, err
	}

	err = a.KAppController.GetKDAKApp().SetStaking(stakingKapp, kdautils.KLVIdentifier, staking)
	if err != nil {
		return transaction.Transaction_SetStakingErr, err
	}

	if err := a.accountsCacher.UpdateKapp(stakingKapp); err != nil {
		return transaction.Transaction_SaveAccountError, err
	}

	err = a.KAppController.GetKDAKApp().SetKDA(kdaKapp, kdautils.KLVIdentifier, kda)
	if err != nil {
		return transaction.Transaction_KAPPError, err
	}

	if err := a.accountsCacher.UpdateKapp(kdaKapp); err != nil {
		return transaction.Transaction_SaveAccountError, err
	}

	// only for KLV (FPR): paid from the staking kapp
	a.addStakingGainReceipts(ctx, sender, kdautils.KLVIdentifier, gains, kapps.StakingData_FPRI, kda, false)

	ctx.Receipts().Add(txProcess.NewReceipt(
		txProcess.Delegate,
		ctx.ContractID(),
		ownerAcc.AddressBytes(),
		tc.GetBucketID(),
		tc.GetToAddress(),
		[]byte(strconv.FormatInt(amountDelegated, 10)),
	))

	for _, validator := range updateValidator {
		ctx.Receipts().Add(txProcess.NewReceipt(
			txProcess.UpdateValidator,
			ctx.ContractID(),
			validator,
		))
	}

	return transaction.Transaction_Ok, nil
}

func (a *accountsKapp) Undelegate(sender []byte, tc *transaction.UndelegateContract) (transaction.Transaction_TXResultCode, error) {
	if err := a.checkReadOnly(); err != nil {
		return transaction.Transaction_KAPPError, err
	}

	ctx := a.KAppController.GetCurrentKAppContext()

	if len(tc.GetBucketID()) == 0 {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidBucketID, process.ErrInvalidArgument.Error())
		return transaction.Transaction_BucketIDInvalid, process.ErrInvalidArgument
	}

	ownerAcc, err := a.GetExistingUserAccount(sender)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldLoadSenderAccount, err.Error())
		return transaction.Transaction_LoadAccountError, err
	}

	stakingKapp, staking, err := a.KAppController.GetKDAKApp().GetStaking(kdautils.KLVIdentifier)
	if err != nil {
		return transaction.Transaction_AssetError, err
	}

	kdaKapp, kda, err := a.KAppController.GetKDAKApp().GetKDA(kdautils.KLVIdentifier)
	if err != nil {
		return transaction.Transaction_KAPPError, err
	}

	userKDA, err := ownerAcc.GetUserKDA(kdautils.KLVIdentifier, nil, a.forkController.EnableSmartContracts())
	if err != nil {
		return transaction.Transaction_AccountError, err
	}

	// claim current rewards
	gains, err := a.ClaimBalance(transaction.ClaimContract_StakingClaim, kdautils.KLVIdentifier, ctx.Block(), ownerAcc, staking, kda, userKDA)
	if err != nil && !errors.Is(err, state.ErrClaimNotAvailable) {
		return transaction.Transaction_ClaimError, err
	}

	delegationAddress, bucketValue, err := ownerAcc.Undelegate(tc.BucketID, userKDA)
	if err != nil {
		return transaction.Transaction_UndelegateError, err
	}

	// Undelegate bucket on validator
	resultCode, err := a.KAppController.GetValidatorsKApp().Undelegate(ctx.Block().GetEpoch(), delegationAddress, sender, tc)
	if err != nil {
		return resultCode, err
	}

	err = ownerAcc.SetUserKDA(kdautils.KLVIdentifier, nil, userKDA)
	if err != nil {
		return transaction.Transaction_AssetError, err
	}

	if err := a.accountsCacher.UpdateUser(ownerAcc); err != nil {
		return transaction.Transaction_SaveAccountError, err
	}

	err = a.KAppController.GetKDAKApp().SetStaking(stakingKapp, kdautils.KLVIdentifier, staking)
	if err != nil {
		return transaction.Transaction_SetStakingErr, err
	}

	if err := a.accountsCacher.UpdateKapp(stakingKapp); err != nil {
		return transaction.Transaction_SaveAccountError, err
	}

	err = a.KAppController.GetKDAKApp().SetKDA(kdaKapp, kdautils.KLVIdentifier, kda)
	if err != nil {
		return transaction.Transaction_KAPPError, err
	}

	if err := a.accountsCacher.UpdateKapp(kdaKapp); err != nil {
		return transaction.Transaction_SaveAccountError, err
	}

	// only for KLV (FPR): paid from the staking kapp
	a.addStakingGainReceipts(ctx, sender, kdautils.KLVIdentifier, gains, kapps.StakingData_FPRI, kda, false)

	ctx.Receipts().Add(txProcess.NewReceipt(
		txProcess.Delegate,
		ctx.ContractID(),
		ownerAcc.AddressBytes(),
		tc.GetBucketID(),
		nil,
		[]byte(strconv.FormatInt(bucketValue, 10)),
	))

	ctx.Receipts().Add(txProcess.NewReceipt(
		txProcess.UpdateValidator,
		ctx.ContractID(),
		delegationAddress,
	))

	return transaction.Transaction_Ok, nil
}

func (a *accountsKapp) Withdraw(sender []byte, tc *transaction.WithdrawContract) (transaction.Transaction_TXResultCode, error) {
	if err := a.checkReadOnly(); err != nil {
		return transaction.Transaction_KAPPError, err
	}

	ctx := a.KAppController.GetCurrentKAppContext()

	assetID := tc.GetAssetID()
	if assetID == nil {
		assetID = kdautils.KLVIdentifier
	}

	ownerAcc, err := a.GetExistingUserAccount(sender)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldLoadSenderAccount, err.Error())
		return transaction.Transaction_LoadAccountError, err
	}

	claimState, resultCode, err := a.loadStakingClaimState(ownerAcc, assetID)
	if err != nil {
		return resultCode, err
	}
	stakingKapp, staking := claimState.stakingKapp, claimState.staking
	kdaKapp, kda, userKDA := claimState.kdaKapp, claimState.kda, claimState.userKDA

	gains, err := a.ClaimBalance(transaction.ClaimContract_StakingClaim, assetID, ctx.Block(), ownerAcc, staking, kda, userKDA)
	if err != nil && !errors.Is(err, state.ErrClaimNotAvailable) {
		return transaction.Transaction_ClaimError, err
	}

	amount, err := ownerAcc.Withdraw(assetID, ctx.Block().GetEpoch(), staking.GetMinEpochsToWithdraw(), userKDA)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldWithdrawNotAvailable, err.Error())
		return transaction.Transaction_WithdrawError, err
	}

	err = ownerAcc.SetUserKDA(assetID, nil, userKDA)
	if err != nil {
		return transaction.Transaction_AssetError, err
	}

	if err := a.accountsCacher.UpdateUser(ownerAcc); err != nil {
		return transaction.Transaction_SaveAccountError, err
	}

	err = a.KAppController.GetKDAKApp().SetStaking(stakingKapp, assetID, staking)
	if err != nil {
		return transaction.Transaction_SetStakingErr, err
	}

	if err := a.accountsCacher.UpdateKapp(stakingKapp); err != nil {
		return transaction.Transaction_SaveAccountError, err
	}

	err = a.KAppController.GetKDAKApp().SetKDA(kdaKapp, assetID, kda)
	if err != nil {
		return transaction.Transaction_KAPPError, err
	}

	if err := a.accountsCacher.UpdateKapp(kdaKapp); err != nil {
		return transaction.Transaction_SaveAccountError, err
	}

	a.addStakingGainReceipts(ctx, sender, assetID, gains, staking.InterestType, kda, false)

	ctx.Receipts().Add(txProcess.NewReceipt(
		txProcess.Withdraw,
		ctx.ContractID(),
		ownerAcc.AddressBytes(),
		assetID,
		[]byte(strconv.FormatInt(amount, 10)),
	))

	return transaction.Transaction_Ok, nil
}

func (a *accountsKapp) ClaimStaking(sender []byte, tc *transaction.ClaimContract) (transaction.Transaction_TXResultCode, error) {
	if err := a.checkReadOnly(); err != nil {
		return transaction.Transaction_KAPPError, err
	}

	ctx := a.KAppController.GetCurrentKAppContext()

	ownerAcc, err := a.GetExistingUserAccount(sender)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldLoadSenderAccount, err.Error())
		return transaction.Transaction_LoadAccountError, err
	}

	assetID := tc.GetID()
	if assetID == nil {
		assetID = kdautils.KLVIdentifier
	}

	claimState, resultCode, err := a.loadStakingClaimState(ownerAcc, assetID)
	if err != nil {
		return resultCode, err
	}
	stakingKapp, staking := claimState.stakingKapp, claimState.staking
	kdaKapp, kda, userKDA := claimState.kdaKapp, claimState.kda, claimState.userKDA

	gains, err := a.claimBalance(transaction.ClaimContract_StakingClaim, assetID, ctx.Block(), ownerAcc, claimState.claimRecords, false)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldClaimNotAvailable, err.Error())
		return claimErrorResultCode(err, transaction.Transaction_ClaimError), err
	}

	validClaims := a.addStakingGainReceipts(ctx, sender, assetID, gains, staking.InterestType, kda, true)

	if validClaims <= 0 {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldNoValidClaims, state.ErrClaimNotAvailable.Error())
		return transaction.Transaction_ClaimError, state.ErrClaimNotAvailable
	}

	err = ownerAcc.SetUserKDA(assetID, nil, userKDA)
	if err != nil {
		return transaction.Transaction_AssetError, err
	}

	if err := a.accountsCacher.UpdateUser(ownerAcc); err != nil {
		return transaction.Transaction_SaveAccountError, err
	}

	err = a.KAppController.GetKDAKApp().SetStaking(stakingKapp, assetID, staking)
	if err != nil {
		return transaction.Transaction_SetStakingErr, err
	}

	if err := a.accountsCacher.UpdateKapp(stakingKapp); err != nil {
		return transaction.Transaction_SaveAccountError, err
	}

	err = a.KAppController.GetKDAKApp().SetKDA(kdaKapp, assetID, kda)
	if err != nil {
		return transaction.Transaction_KAPPError, err
	}

	if err := a.accountsCacher.UpdateKapp(kdaKapp); err != nil {
		return transaction.Transaction_SaveAccountError, err
	}

	return transaction.Transaction_Ok, nil
}

func (a *accountsKapp) transferPendingRewardsToAllowance(sender []byte, ownerAcc state.UserAccountHandler) (transaction.Transaction_TXResultCode, error) {
	if !a.forkController.EpochRewardsV2() {
		return transaction.Transaction_Ok, nil
	}

	pendingRewards, err := a.KAppController.GetValidatorsKApp().ClaimPendingRewards(sender)
	if err != nil {
		return transaction.Transaction_ClaimError, err
	}

	if pendingRewards > 0 {
		if err = ownerAcc.AddToAllowance(pendingRewards); err != nil {
			return transaction.Transaction_ClaimError, err
		}
	}

	return transaction.Transaction_Ok, nil
}

func (a *accountsKapp) ClaimAllowance(sender []byte, tc *transaction.ClaimContract) (transaction.Transaction_TXResultCode, error) {
	if err := a.checkReadOnly(); err != nil {
		return transaction.Transaction_KAPPError, err
	}

	ctx := a.KAppController.GetCurrentKAppContext()

	ownerAcc, err := a.GetExistingUserAccount(sender)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldLoadSenderAccount, err.Error())
		return transaction.Transaction_LoadAccountError, err
	}

	assetID := tc.GetID()
	if assetID == nil {
		assetID = kdautils.KLVIdentifier
	}

	if !bytes.Equal(assetID, kdautils.KLVIdentifier) {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidAssetType, common.ErrAssetIDInvalid.Error())
		return transaction.Transaction_AssetIDInvalid, common.ErrAssetIDInvalid
	}

	userKDA, err := ownerAcc.GetUserKDA(assetID, nil, a.forkController.EnableSmartContracts())
	if err != nil {
		return transaction.Transaction_AccountError, err
	}

	// V2 Epoch Rewards: Transfer pending rewards to allowance before claiming
	if resultCode, err := a.transferPendingRewardsToAllowance(sender, ownerAcc); err != nil {
		return resultCode, err
	}

	gains, err := a.ClaimBalance(transaction.ClaimContract_AllowanceClaim, kdautils.KLVIdentifier, ctx.Block(), ownerAcc, nil, nil, userKDA)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldClaimNotAvailable, err.Error())
		return claimErrorResultCode(err, transaction.Transaction_ClaimError), err
	}

	for _, key := range a.gainAssets(gains) {
		a.addGainReceipts(ctx, gainReceipt{
			from:      kapps.StakingKAppAddress, // Only for KLV (FPR), mint is done during  block processing
			owner:     sender,
			assetID:   assetID,
			asset:     []byte(key),
			gain:      gains[key],
			assetType: []byte{byte(kapps.KDAData_Fungible)}, //only KLV is allowed
			claimType: transaction.ClaimContract_AllowanceClaim,
		})
	}

	err = ownerAcc.SetUserKDA(kdautils.KLVIdentifier, nil, userKDA)
	if err != nil {
		return transaction.Transaction_AssetError, err
	}

	if err := a.accountsCacher.UpdateUser(ownerAcc); err != nil {
		return transaction.Transaction_SaveAccountError, err
	}

	return transaction.Transaction_Ok, nil
}

func (a *accountsKapp) SetAccountName(sender []byte, tc *transaction.SetAccountNameContract) (transaction.Transaction_TXResultCode, error) {
	if err := a.checkReadOnly(); err != nil {
		return transaction.Transaction_KAPPError, err
	}

	ctx := a.KAppController.GetCurrentKAppContext()

	if !utf8.Valid(tc.GetName()) ||
		len(tc.GetName()) > core.MaxNameSize {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidName, common.ErrInvalidValue.Error())
		return transaction.Transaction_ParameterInvalid, common.ErrInvalidValue
	}

	ownerAcc, err := a.LoadUserAccount(sender)
	if err != nil {
		return transaction.Transaction_LoadAccountError, err
	}

	ownerAcc.SetName(tc.Name)

	if err := a.accountsCacher.UpdateUser(ownerAcc); err != nil {
		return transaction.Transaction_SaveAccountError, err
	}

	ctx.Receipts().Add(txProcess.NewReceipt(
		txProcess.SetAccountName,
		ctx.ContractID(),
		tc.Name,
		sender,
	))

	return transaction.Transaction_Ok, nil
}

// Helper functions for UpdatePermission
func (a *accountsKapp) validatePermissionParams(tc *transaction.UpdateAccountPermissionContract) error {
	if len(tc.Permissions) > core.MaxAccountPermission {
		return common.ErrInvalidParameter
	}
	return nil
}

func (a *accountsKapp) validateSigners(pType transaction.AccPermission_AccPermissionType, signers []*transaction.AccKey) (int64, []*state.Key, error) {
	if len(signers) == 0 || len(signers) > core.MaxPermissionSigners {
		return 0, nil, common.ErrInvalidParameter
	}

	// Verify if type is valid
	if _, exist := state.Permission_PermissionType_name[int32(pType)]; !exist {
		return 0, nil, common.ErrInvalidParameter
	}

	stateSigners := make([]*state.Key, 0)
	weightSum := int64(0)
	dupCheck := make(map[string]bool)

	var err error
	for _, signer := range signers {
		if len(signer.Address) != a.pubkeyConv.Len() {
			return 0, nil, common.ErrInvalidParameter
		}
		if a.forkController.FixAuditChangesV3() && signer.Weight <= 0 {
			return 0, nil, transaction.ErrInvalidSignerWeight
		}
		// Check for duplicate signers
		if dupCheck[string(signer.Address)] {
			return 0, nil, common.ErrInvalidParameter
		}
		dupCheck[string(signer.Address)] = true

		weightSum, err = a.accumulateSignerWeight(weightSum, signer.Weight)
		if err != nil {
			return 0, nil, err
		}
		stateSigners = append(stateSigners, a.stateSigner(signer))
	}

	return weightSum, stateSigners, nil
}

// stateSigner is the stored form of a signer. Before PQSignaturesV1 it keeps only address and
// weight, as v1.7 does with fields it doesn't know; from the fork on it keeps the algorithm too.
// The public key never goes in the leaf: it lives in the account's data trie.
func (a *accountsKapp) stateSigner(signer *transaction.AccKey) *state.Key {
	key := &state.Key{
		Address: append([]byte{}, signer.Address...),
		Weight:  signer.Weight,
	}
	if a.forkController.PQSignaturesV1() {
		key.Algorithm = uint32(signerAlgorithm(signer))
	}
	return key
}

func (a *accountsKapp) accumulateSignerWeight(weightSum, weight int64) (int64, error) {
	if a.forkController.FixAuditChangesV3() {
		return tools.SafeAddI64(weightSum, weight)
	}
	return weightSum + weight, nil
}

func (a *accountsKapp) validatePermissionName(name string) (string, error) {
	if !a.forkController.KdaFpr() {
		return "", nil
	}

	if !utf8.ValidString(name) || len(name) > core.MaxNameSize {
		return "", common.ErrInvalidParameter
	}

	return name, nil
}

func (a *accountsKapp) buildPermission(
	p *transaction.AccPermission,
	permissionIndex int,
	weightSum int64,
	stateSigners []*state.Key,
) (*state.Permission, error) {
	// Verify threshold
	if p.Threshold > weightSum {
		return nil, common.ErrInvalidParameter
	}
	if a.forkController.FixAuditChangesV3() && p.Threshold <= 0 {
		return nil, transaction.ErrInvalidPermissionThreshold
	}

	permName, err := a.validatePermissionName(p.PermissionName)
	if err != nil {
		return nil, err
	}

	return &state.Permission{
		ID:             int32(permissionIndex), // #nosec G115 valid permission index
		PermissionName: permName,
		Type:           state.Permission_PermissionType(p.Type),
		Threshold:      p.Threshold,
		Operations:     append([]byte{}, p.Operations...),
		Signers:        stateSigners,
	}, nil
}

func (a *accountsKapp) createDefaultOwnerPermission(ownerAcc state.UserAccountHandler, permissionIndex int) *state.Permission {
	return &state.Permission{
		ID:         int32(permissionIndex), // #nosec G115 valid permission index
		Type:       state.Permission_Owner,
		Threshold:  1,
		Operations: make([]byte, 0),
		Signers: []*state.Key{
			{
				Address: ownerAcc.AddressBytes(),
				Weight:  1,
			},
		},
	}
}

// withOwnerPermission returns the update's permissions with an Owner. One the update doesn't list
// is added at the end as the default, the account's own key, unless checkOwnerListed refuses it.
func (a *accountsKapp) withOwnerPermission(ownerAcc state.UserAccountHandler, permissions []*state.Permission, hasOwner bool) ([]*state.Permission, error) {
	if err := a.checkOwnerListed(ownerAcc.GetPermissions(), hasOwner); err != nil {
		return nil, err
	}
	if !hasOwner {
		permissions = append(permissions, a.createDefaultOwnerPermission(ownerAcc, len(permissions)))
	}
	return permissions, nil
}

// authorizerCanUpdatePermission reports whether authorizer is an ed25519 signer that alone may
// update the permissions. It only runs when authorizer differs from the target account, which is
// a contract calling kleverUpdateAccountPermission. A transaction's own signers are checked with
// its signatures instead, where every enabled algorithm counts. A signer of another algorithm is
// never matched by address here: its address is a key id, not an account (KLC-2928).
func authorizerCanUpdatePermission(permissions []*state.Permission, authorizer []byte) bool {
	for _, permission := range permissions {
		for _, signer := range permission.Signers {
			if keyid.Algorithm(signer.Algorithm) != keyid.Ed25519 || !bytes.Equal(signer.Address, authorizer) {
				continue
			}

			if signer.Weight >= permission.Threshold &&
				permission.CheckPermissionGrantedForContracts(transaction.TXContract_UpdateAccountPermissionContractType) {
				return true
			}
		}
	}

	return false
}

func (a *accountsKapp) UpdatePermission(authorizer []byte, target []byte, tc *transaction.UpdateAccountPermissionContract) (transaction.Transaction_TXResultCode, error) {
	if err := a.checkReadOnly(); err != nil {
		return transaction.Transaction_KAPPError, err
	}

	ctx := a.KAppController.GetCurrentKAppContext()

	if err := a.validatePermissionParams(tc); err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidPermission, err.Error())
		return transaction.Transaction_ParameterInvalid, err
	}

	ownerAcc, err := a.GetExistingUserAccount(target)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldLoadSenderAccount, err.Error())
		return transaction.Transaction_LoadAccountError, err
	}

	if !bytes.Equal(authorizer, target) && !authorizerCanUpdatePermission(ownerAcc.GetPermissions(), authorizer) {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidPermission, common.ErrNoPermission.Error())
		return transaction.Transaction_ParameterInvalid, common.ErrNoPermission
	}

	permissions := make([]*state.Permission, 0)
	hasOwner := false

	// Process provided permissions
	for i, p := range tc.Permissions {
		weightSum, stateSigners, err := a.validateSigners(p.Type, p.Signers)
		if err != nil {
			ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidPermissionSigs, err.Error())
			return transaction.Transaction_ParameterInvalid, err
		}

		permission, err := a.buildPermission(p, i, weightSum, stateSigners)
		if err != nil {
			ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidPermission, err.Error())
			return transaction.Transaction_ParameterInvalid, err
		}

		hasOwner = hasOwner || p.Type == transaction.AccPermission_Owner
		permissions = append(permissions, permission)
	}

	permissions, err = a.withOwnerPermission(ownerAcc, permissions, hasOwner)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidPermission, err.Error())
		return transaction.Transaction_ParameterInvalid, err
	}

	// Check the non-ed25519 keys before anything changes
	keyPlan, err := a.planUpdatePermissionKeys(ownerAcc, tc)
	if err != nil {
		ctx.Receipts().AddError(ctx.ContractID(), common.ErrFieldInvalidPermissionSigs, err.Error())
		return transaction.Transaction_ParameterInvalid, err
	}

	// Update account permissions
	ownerAcc.SetPermissions(permissions)

	if err := keyPlan.apply(ownerAcc); err != nil {
		return transaction.Transaction_SaveAccountError, err
	}

	if err := a.accountsCacher.UpdateUser(ownerAcc); err != nil {
		return transaction.Transaction_SaveAccountError, err
	}

	ctx.Receipts().Add(txProcess.NewReceipt(
		txProcess.UpdateAccountPermission,
		ctx.ContractID(),
		target,
	))

	return transaction.Transaction_Ok, nil
}

func (a *accountsKapp) TokenTypeHasNonce(tokenType kapps.KDAData_EnumAssetType) bool {
	if a.forkController.EnableSmartContracts() {
		return tokenType == kapps.KDAData_NonFungible ||
			tokenType == kapps.KDAData_SemiFungible
	}

	return tokenType == kapps.KDAData_NonFungible
}

func claimAddress(interestType kapps.StakingData_EnumInterestType) []byte {
	// case asset has an APR staking, its a mint process and should use zeroAddress
	if interestType == kapps.StakingData_APRI {
		return core.ZeroAddress
	}
	// return StakingKApp address
	return kapps.StakingKAppAddress
}

// claimErrorResultCode maps a ClaimBalance failure to a transaction result code.
// ErrMaxSupplyExceeded surfaces a dedicated code so it can be distinguished from
// generic claim errors by downstream receipts and clients.
func claimErrorResultCode(err error, defaultCode transaction.Transaction_TXResultCode) transaction.Transaction_TXResultCode {
	if errors.Is(err, common.ErrMaxSupplyExceeded) {
		return transaction.Transaction_MaxSupplyExceeded
	}
	return defaultCode
}
