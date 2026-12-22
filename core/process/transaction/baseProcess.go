package transaction

import (
	"bytes"
	"errors"
	"fmt"
	"math"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/kapp"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/core/process/kda/kdautils"
	"github.com/klever-io/klever-go/crypto"
	"github.com/klever-io/klever-go/crypto/hashing"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/kapps"
	"github.com/klever-io/klever-go/tools"
	"github.com/klever-io/klever-go/tools/marshal"
)

type baseTxProcessor struct {
	cfg config.Config

	kApps          kapp.KAppController
	pubkeyConv     core.PubkeyConverter
	keyGen         crypto.KeyGenerator
	singleSigner   crypto.SingleSigner
	economicsFee   process.EconomicsDataHandler
	hasher         hashing.Hasher
	marshalizer    marshal.Marshalizer
	accountsCacher state.AccountsCacher
	forkController core.ForkController
	scProcessor    process.SmartContractProcessor
}

func (txProc *baseTxProcessor) GetAccounts(
	adrSrc, adrDst []byte,
) (state.UserAccountHandler, state.UserAccountHandler, error) {
	if len(adrSrc) == 0 || len(adrDst) == 0 {
		return nil, nil, process.ErrNilAddressContainer
	}

	if bytes.Equal(adrSrc, adrDst) {
		account, err := txProc.accountsCacher.LoadUser(adrSrc)
		if err != nil {
			return nil, nil, err
		}

		return account, account, nil
	}

	acntSrc, err := txProc.accountsCacher.LoadUser(adrSrc)
	if err != nil {
		return nil, nil, err
	}

	acntDst, err := txProc.accountsCacher.LoadUser(adrDst)
	if err != nil {
		return nil, nil, err
	}

	return acntSrc, acntDst, nil
}

func (txProc *baseTxProcessor) validateNonce(acnt state.UserAccountHandler, tx *transaction.Transaction) error {
	if acnt.GetNonce() < tx.GetNonce() {
		return process.ErrHigherNonceInTransaction
	}
	if acnt.GetNonce() > tx.GetNonce() {
		return process.ErrLowerNonceInTransaction
	}

	return nil
}

// validatePermission runs the checks shared with transaction admission, adding the context
// block processing has always reported
func (txProc *baseTxProcessor) validatePermission(
	tx *transaction.Transaction,
	sender state.UserAccountHandler,
	permission *state.Permission,
	txHash []byte,
) ([][]byte, error) {
	err := process.CheckPermissionOperation(tx, permission)
	if err != nil {
		return nil, err
	}

	signedBy, signWeight, err := txProc.verifySignatures(tx, sender, permission, txHash)
	if err != nil {
		return nil, err
	}

	err = process.CheckPermissionThreshold(permission, signWeight)
	if err != nil {
		return nil, err
	}

	return signedBy, nil
}

// errSignatureVerificationFailedFormat wraps a signature error; the legacy message is unchanged
const errSignatureVerificationFailedFormat = "signature verification failed: %w"

// verifySignatures verifies the legacy signatures or the field-9 envelope, whichever the
// transaction carries. The legacy path and its errors are unchanged.
func (txProc *baseTxProcessor) verifySignatures(
	tx *transaction.Transaction,
	sender state.UserAccountHandler,
	permission *state.Permission,
	txHash []byte,
) ([][]byte, int64, error) {
	err := process.CheckSignatureFields(tx.Signature, tx.Signatures, txProc.forkController.PQSignaturesV1())
	if err != nil {
		return nil, 0, fmt.Errorf(errSignatureVerificationFailedFormat, err)
	}

	if len(tx.Signatures) > 0 {
		signedBy, signWeight, err := process.VerifyPermissionEnvelope(txProc.keyGen, txProc.singleSigner, sender, permission, tx.Signatures, txHash, txProc.forkController)
		if err != nil {
			return nil, 0, fmt.Errorf(errSignatureVerificationFailedFormat, err)
		}
		return signedBy, signWeight, nil
	}

	signerKeys, err := process.LoadPermissionSignerKeys(txProc.keyGen, permission.Signers)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to load signer public keys: %w", fmt.Errorf("invalid signer address: %w", err))
	}

	signedBy, signWeight, err := process.VerifyPermissionSignatures(txProc.singleSigner, permission, signerKeys, tx.Signature, txHash)
	if err != nil {
		return nil, 0, fmt.Errorf(errSignatureVerificationFailedFormat, err)
	}

	return signedBy, signWeight, nil
}

func (txProc *baseTxProcessor) checkTxValues(tx *transaction.Transaction, acntSnd state.UserAccountHandler, txHash []byte) error {
	if err := txProc.validateNonce(acntSnd, tx); err != nil {
		return err
	}

	permission, _, err := acntSnd.GetPermission(tx.RawData.PermissionID)
	if err != nil {
		return err
	}

	// the fees first: they read only RawData and the permission, so a tx that underpays is
	// refused before its signatures cost a verification, here and for requested txs too, which
	// skip the pool's fee check. Either failure leaves the tx out of the block.
	computedCost, err := txProc.economicsFee.CheckValidityTxValues(tx)
	if err != nil {
		return err
	}

	if err := txProc.checkSignatureFee(tx, permission, computedCost); err != nil {
		return err
	}

	signedBy, err := txProc.validatePermission(tx, acntSnd, permission, txHash)
	if err != nil {
		return err
	}

	// clear receipts and add the receipt signed by
	tx.Receipts = []*transaction.Transaction_Receipt{
		NewReceipt(
			SignedBy,
			defaultTXContractID,
			signedBy...,
		),
	}

	// reset transaction result and result code prior to execution
	tx.Result = transaction.Transaction_SUCCESS
	tx.ResultCode = transaction.Transaction_Ok

	// check if the account has enough balance to pay the fees
	if err := txProc.CheckPaymentFeeBalance(tx, acntSnd); err != nil {
		return err
	}

	return txProc.UpdateTXGas(tx, computedCost)
}

// checkSignatureFee adds the fee for the post-quantum signatures the permission can need to the
// computed bandwidth fee, and refuses a tx that declares less. The fee is part of the computed
// cost from here on, so ComputeGas doesn't turn it into gas for a contract call. Paying more is
// fine, as for any fee: the rest becomes gas, as today.
func (txProc *baseTxProcessor) checkSignatureFee(tx *transaction.Transaction, permission *state.Permission, computedCost *transaction.CostResponse) error {
	signatureFee, err := txProc.economicsFee.ComputeSignatureFee(permission)
	if err != nil {
		return err
	}
	if signatureFee == 0 {
		return nil
	}

	bandwidthFee, err := tools.SafeAddI64(computedCost.BandwidthFee, signatureFee)
	if err != nil {
		return err
	}
	if tx.GetBandwidthFee() < bandwidthFee {
		return fmt.Errorf("%w: bandwidth fee %d is below %d, of which %d pays for post-quantum signatures",
			process.ErrInvalidTransactionFees, tx.GetBandwidthFee(), bandwidthFee, signatureFee)
	}
	computedCost.BandwidthFee = bandwidthFee

	return nil
}

func (txProc *baseTxProcessor) CheckPaymentFeeBalance(tx *transaction.Transaction, acntSnd state.UserAccountHandler) error {
	// check balance and fee with overflow protection
	bandwidthFee := tx.GetBandwidthFee()
	kappFee := tx.GetKAppFee()
	if bandwidthFee > 0 && kappFee > math.MaxInt64-bandwidthFee {
		return fmt.Errorf("%w: fee calculation overflow", process.ErrOverflow)
	}
	totalFees := bandwidthFee + kappFee

	assetID, kdaFees, err := txProc.computeKDAFees(tx, totalFees)
	if err != nil {
		return err
	}

	// check if account has balance (KLV or KDA)
	accountAssetBalance := acntSnd.GetBalance(assetID, txProc.forkController.EnableSmartContracts())
	if accountAssetBalance < kdaFees {
		return fmt.Errorf("%w, has: %d, wanted: %d",
			process.ErrInsufficientFee,
			accountAssetBalance,
			kdaFees,
		)
	}

	return nil
}

func (txProc *baseTxProcessor) computeKDAFees(tx *transaction.Transaction, totalFees int64) ([]byte, int64, error) {
	if !txProc.forkController.FPRComputeAndKdaFeeFlow() {
		return nil, totalFees, nil
	}

	// check if user is paying with kdaFee and if the pool have enough balance to pay the fees
	kdaFee := tx.GetRawData().GetKDAFee().GetKDA()
	if len(kdaFee) > 0 && string(kdaFee) != string(kdautils.KLVIdentifier) {
		totalFeesKDA, err := txProc.kApps.GetKDAFeesPoolKApp().Compute(totalFees, tx.GetRawData().GetKDAFee())
		if err != nil {
			return nil, totalFees, process.ErrComputeKDAFeeError
		}

		return kdaFee, totalFeesKDA, nil
	}

	return nil, totalFees, nil
}

func (txProc *baseTxProcessor) UpdateTXGas(tx *transaction.Transaction, computedCost *transaction.CostResponse) error {
	gasLimit, gasMultiplier, err := txProc.economicsFee.ComputeGas(tx, computedCost)
	if err != nil {
		return err
	}

	tx.GasLimit = gasLimit
	tx.GasMultiplier = gasMultiplier

	return nil
}

func (txProc *baseTxProcessor) getKApp(address []byte) (state.KAppAccountHandler, error) {
	kapp, err := txProc.accountsCacher.LoadKApp(address)
	if err != nil {
		return nil, err
	}

	return kapp, nil
}

func (txProc *baseTxProcessor) GetStakingKApp(assetID []byte) (state.KAppAccountHandler, *kapps.StakingData, error) {
	stakingKapp, err := txProc.getKApp(kapps.StakingKAppAddress)
	if err != nil {
		return nil, nil, err
	}

	if assetID == nil {
		return stakingKapp, nil, nil
	}

	key := kdautils.ToKDAKey(assetID, nil)

	stakedBytes, err := stakingKapp.DataTrieTracker().RetrieveValue(key)
	if err != nil {
		return nil, nil, err
	}
	if len(stakedBytes) == 0 {
		return nil, nil, common.ErrStakingNotFound
	}

	kdaStaking := &kapps.StakingData{}
	err = txProc.marshalizer.Unmarshal(kdaStaking, stakedBytes)
	if err != nil {
		return nil, nil, err
	}

	return stakingKapp, kdaStaking, nil
}

func (txProc *baseTxProcessor) SetStakingKApp(stakingKapp state.KAppAccountHandler, assetID []byte, staking *kapps.StakingData) error {
	data, err := txProc.marshalizer.Marshal(staking)
	if err != nil {
		return err
	}

	key := kdautils.ToKDAKey(assetID, nil)

	err = stakingKapp.DataTrieTracker().SaveKeyValue(key, data)
	if err != nil {
		return err
	}

	return nil
}

func (txProc *baseTxProcessor) GetKDAKApp(assetID []byte) (state.KAppAccountHandler, *kapps.KDAData, error) {
	kdaKapp, err := txProc.getKApp(kapps.KDAKAppAddress)
	if err != nil {
		return nil, nil, err
	}

	if assetID == nil {
		return kdaKapp, nil, nil
	}

	key := kdautils.ToKDAKey(assetID, nil)

	kdaBytes, err := kdaKapp.DataTrieTracker().RetrieveValue(key)
	if err != nil {
		return nil, nil, err
	}
	if len(kdaBytes) == 0 {
		return nil, nil, common.ErrAssetNotFound
	}

	kda := &kapps.KDAData{}
	err = txProc.marshalizer.Unmarshal(kda, kdaBytes)
	if err != nil {
		return nil, nil, err
	}

	return kdaKapp, kda, nil
}

func (txProc *baseTxProcessor) SetKDAKApp(kdaKapp state.KAppAccountHandler, assetID []byte, kda *kapps.KDAData) error {
	data, err := txProc.marshalizer.Marshal(kda)
	if err != nil {
		return err
	}

	key := kdautils.ToKDAKey(assetID, nil)

	err = kdaKapp.DataTrieTracker().SaveKeyValue(key, data)
	if err != nil {
		return err
	}

	return nil
}

func (txProc *baseTxProcessor) GetProposalKApp(proposalID uint64) (state.KAppAccountHandler, *kapps.ProposalData, *kapps.ProposalController, error) {
	proposalKApp, err := txProc.getKApp(kapps.ProposalKAppAddress)
	if err != nil {
		return nil, nil, nil, err
	}

	controllerBytes, err := proposalKApp.DataTrieTracker().RetrieveValue(kdautils.ProposalControllerKey)
	if err != nil {
		return nil, nil, nil, err
	}

	proposalController := &kapps.ProposalController{}
	err = txProc.marshalizer.Unmarshal(proposalController, controllerBytes)
	if err != nil {
		return nil, nil, nil, err
	}

	proposal := &kapps.ProposalData{}
	if proposalID != 0 {
		key := kdautils.ToProposalKey(proposalID)

		proposalBytes, err := proposalKApp.DataTrieTracker().RetrieveValue(key)
		if err != nil {
			return nil, nil, nil, err
		}
		if len(proposalBytes) == 0 {
			return nil, nil, nil, common.ErrProposalNotFound
		}
		err = txProc.marshalizer.Unmarshal(proposal, proposalBytes)
		if err != nil {
			return nil, nil, nil, err
		}
	}

	return proposalKApp, proposal, proposalController, nil
}

func (txProc *baseTxProcessor) SetProposalKApp(proposalKapp state.KAppAccountHandler, proposalID uint64, proposal *kapps.ProposalData, controller *kapps.ProposalController) error {
	if controller != nil {
		data, err := txProc.marshalizer.Marshal(controller)
		if err != nil {
			return err
		}

		err = proposalKapp.DataTrieTracker().SaveKeyValue(kdautils.ProposalControllerKey, data)
		if err != nil {
			return err
		}
	}

	data, err := txProc.marshalizer.Marshal(proposal)
	if err != nil {
		return err
	}

	key := kdautils.ToProposalKey(proposalID)
	err = proposalKapp.DataTrieTracker().SaveKeyValue(key, data)
	if err != nil {
		return err
	}

	return nil
}

func (txProc *baseTxProcessor) GetITOKApp(assetID []byte) (state.KAppAccountHandler, *kapps.ITOData, error) {
	itoKApp, err := txProc.getKApp(kapps.ITOKAppAddress)
	if err != nil {
		return nil, nil, err
	}

	if assetID == nil {
		return itoKApp, nil, nil
	}

	key := kdautils.ToITOKey(assetID)

	itoBytes, err := itoKApp.DataTrieTracker().RetrieveValue(key)
	if err != nil && !errors.Is(err, common.ErrNilTrie) {
		return nil, nil, err
	}
	if len(itoBytes) == 0 {
		newITO := &kapps.ITOData{
			PackData: make(map[string]*kapps.PackData),
		}
		return itoKApp, newITO, common.ErrNotFoundInKApp
	}

	ito := &kapps.ITOData{}
	err = txProc.marshalizer.Unmarshal(ito, itoBytes)
	if err != nil {
		return nil, nil, err
	}

	return itoKApp, ito, nil
}

func (txProc *baseTxProcessor) SetITOKApp(itoKApp state.KAppAccountHandler, assetID []byte, ito *kapps.ITOData) error {
	data, err := txProc.marshalizer.Marshal(ito)
	if err != nil {
		return err
	}

	key := kdautils.ToITOKey(assetID)

	err = itoKApp.DataTrieTracker().SaveKeyValue(key, data)
	if err != nil {
		return err
	}

	return nil
}

func (txProc *baseTxProcessor) GetITOWhitelistByAddress(assetID []byte, hexAddress string) (state.KAppAccountHandler, *kapps.WhitelistData, error) {
	itoKApp, err := txProc.getKApp(kapps.ITOKAppAddress)
	if err != nil {
		return nil, nil, err
	}

	key := kdautils.ToITOWhitelistKey(assetID, hexAddress)

	itoWhitelistBytes, err := itoKApp.DataTrieTracker().RetrieveValue(key)
	if err != nil && !errors.Is(err, common.ErrNilTrie) {
		return nil, nil, err
	}
	if len(itoWhitelistBytes) == 0 {
		newWhitelist := &kapps.WhitelistData{
			Limit: 0,
		}
		return itoKApp, newWhitelist, common.ErrNotFoundInKApp
	}

	itoWhitelist := &kapps.WhitelistData{}
	err = txProc.marshalizer.Unmarshal(itoWhitelist, itoWhitelistBytes)
	if err != nil {
		return nil, nil, err
	}

	return itoKApp, itoWhitelist, nil
}

func (txProc *baseTxProcessor) SetITOWhitelists(itoKApp state.KAppAccountHandler, assetID []byte, whitelist map[string]*kapps.WhitelistData) error {
	for key, value := range whitelist {
		data, err := txProc.marshalizer.Marshal(value)
		if err != nil {
			return err
		}

		whitelistKey := kdautils.ToITOWhitelistKey(assetID, key)

		err = itoKApp.DataTrieTracker().SaveKeyValue(whitelistKey, data)
		if err != nil {
			return err
		}
	}

	return nil
}

func (txProc *baseTxProcessor) GetMarketOrderKApp(orderID []byte) (state.KAppAccountHandler, *kapps.MarketOrderData, error) {
	marketKapp, err := txProc.getKApp(kapps.MarketKAppAddress)
	if err != nil {
		return nil, nil, err
	}

	if orderID == nil {
		return marketKapp, &kapps.MarketOrderData{}, nil
	}

	key := kdautils.ToMarketOrderKey(orderID)

	marketBytes, err := marketKapp.DataTrieTracker().RetrieveValue(key)
	if err != nil && !errors.Is(err, common.ErrNilTrie) {
		return nil, nil, err
	}
	if len(marketBytes) == 0 {
		return marketKapp, &kapps.MarketOrderData{}, common.ErrNotFoundInKApp
	}

	market := &kapps.MarketOrderData{}
	err = txProc.marshalizer.Unmarshal(market, marketBytes)
	if err != nil {
		return nil, nil, err
	}

	return marketKapp, market, nil
}

func (txProc *baseTxProcessor) SetMarketOrderKApp(marketKapp state.KAppAccountHandler, order *kapps.MarketOrderData) error {
	data, err := txProc.marshalizer.Marshal(order)
	if err != nil {
		return err
	}

	key := kdautils.ToMarketOrderKey(order.ID)

	err = marketKapp.DataTrieTracker().SaveKeyValue(key, data)
	if err != nil {
		return err
	}

	return nil
}

func (txProc *baseTxProcessor) GetMarketplaceKApp(marketplaceID []byte) (state.KAppAccountHandler, *kapps.Marketplace, error) {
	marketKapp, err := txProc.getKApp(kapps.MarketKAppAddress)
	if err != nil {
		return nil, nil, err
	}

	if marketplaceID == nil {
		return marketKapp, &kapps.Marketplace{}, nil
	}

	key := kdautils.ToMarketplaceKey(marketplaceID)

	marketBytes, err := marketKapp.DataTrieTracker().RetrieveValue(key)
	if err != nil && !errors.Is(err, common.ErrNilTrie) {
		return nil, nil, err
	}
	if len(marketBytes) == 0 {
		return marketKapp, &kapps.Marketplace{}, common.ErrNotFoundInKApp
	}

	marketplace := &kapps.Marketplace{}
	err = txProc.marshalizer.Unmarshal(marketplace, marketBytes)
	if err != nil {
		return nil, nil, err
	}

	return marketKapp, marketplace, nil
}

func (txProc *baseTxProcessor) SetMarketplaceKApp(marketplaceKapp state.KAppAccountHandler, marketplace *kapps.Marketplace) error {
	data, err := txProc.marshalizer.Marshal(marketplace)
	if err != nil {
		return err
	}

	key := kdautils.ToMarketplaceKey(marketplace.ID)

	err = marketplaceKapp.DataTrieTracker().SaveKeyValue(key, data)
	if err != nil {
		return err
	}

	return nil
}
