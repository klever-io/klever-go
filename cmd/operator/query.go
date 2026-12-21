package main

import (
	"encoding/hex"
	"fmt"
	"math"
	"math/big"
	"os"
	"strings"

	"github.com/klever-io/klever-go/cmd/operator/utils"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/process/kda/kdautils"
	"github.com/klever-io/klever-go/data/api"
	"github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/indexer"
	"github.com/klever-io/klever-go/indexer/data"
	"github.com/klever-io/klever-go/kapps"
	json "github.com/nwidger/jsoncolor"
)

func accountBalance(addr string) error {
	result := struct {
		Data struct {
			Account struct {
				Address []byte `json:"address"`
				Balance int64  `json:"balance"`
			} `json:"account"`
		} `json:"data"`
		Error string `json:"error"`
		Code  string `json:"code"`
	}{}

	log.Info("checking balance", "address", addr)

	err := utils.GetURL(fmt.Sprintf("%s/address/%s", nodeAPI, addr), &result)
	if err != nil {
		return err
	}

	log.Info(addr, "balance", fmt.Sprintf("%f", float64(result.Data.Account.Balance)/math.Pow10(6)))

	return nil
}

func getAccountData(addr string) (*state.UserAccountData, error) {
	result := struct {
		Data struct {
			Account state.UserAccountData `json:"account"`
		} `json:"data"`
		Error string `json:"error"`
		Code  string `json:"code"`
	}{}

	err := utils.GetURL(fmt.Sprintf("%s/address/%s", nodeAPI, addr), &result)
	if err != nil {
		return nil, err
	}

	return &result.Data.Account, nil
}

type AccountNonce struct {
	Nonce             uint64 `json:"nonce"`
	FirstPendingNonce uint64 `json:"firstPendingNonce"`
	TxPending         uint64 `json:"txPending"`
}

func getAccountNonce(addr string) (uint64, error) {
	result := struct {
		Data  AccountNonce `json:"data"`
		Error string       `json:"error"`
		Code  string       `json:"code"`
	}{}

	err := utils.GetURL(fmt.Sprintf("%s/address/%s/nonce", nodeAPI, addr), &result)
	if err != nil {
		return 0, err
	}

	// compute nonce with check type
	var nonce uint64
	switch nonceCheck {
	case NONCE_CHECK_CURRENT:
		nonce = result.Data.Nonce
	case NONCE_CHECK_FIRST_PENDING:
		nonce = result.Data.FirstPendingNonce
	case NONCE_CHECK_PENDING:
		nonce = result.Data.Nonce + result.Data.TxPending
	default:
		return 0, fmt.Errorf("invalid nonce check option")
	}

	return nonce, nil
}

func getAccount(addr string) error {
	data, err := getAccountData(addr)
	if err != nil {
		return err
	}

	allowance, stakingRewards, err := getAllowanceData(addr, string(kdautils.KLVIdentifier))
	if err != nil {
		return err
	}

	rootHash := hex.EncodeToString(data.RootHash)

	bbn := new(big.Float).Quo(new(big.Float).SetInt64(data.Balance), big.NewFloat(math.Pow10(6)))

	result := map[string]interface{}{
		"Address":        addr,
		"RootHash":       rootHash,
		"Name":           data.Name,
		"Nonce":          data.Nonce,
		"Balance":        bbn.String(),
		"Allowance":      fmt.Sprintf("%d", allowance),
		"StakingRewards": fmt.Sprintf("%d", stakingRewards),
	}

	// Make a custom formatter with indent set
	// create custom formatter
	f := json.NewFormatter()
	f.Indent = "    "

	// marshal v with custom formatter,
	// dst contains colorized output
	dst, err := json.MarshalIndentWithFormatter(result, "", "    ", f)
	if err != nil {
		return err
	}

	// print colorized output to stdout
	fmt.Println(string(dst))

	return nil
}

func fetchTX(hash string) (*api.Transaction, error) {
	result := struct {
		Data struct {
			TX      *api.Transaction `json:"transaction"`
			Receipt [][]string       `json:"receipt"`
		} `json:"data"`
		Error string `json:"error"`
		Code  string `json:"code"`
	}{}

	log.Info("getting transaction", "hash", hash)

	err := utils.GetURL(fmt.Sprintf("%s/transaction/%s?withResults=true", nodeAPI, hash), &result)
	if err != nil {
		return nil, err
	}

	if result.Data.TX == nil {
		return nil, fmt.Errorf("invalid TX, if the transaction hash is correct, please try with a archive node")
	}

	hasSmartContract := false
	// check if any contract is a SmartContract
	for _, contract := range result.Data.TX.RawData.Contract {
		if contract.Type == transaction.TXContract_SmartContractType {
			hasSmartContract = true
			break
		}
	}
	// check if SmartContract transaction with status ok
	// fail if no logs are found
	if hasSmartContract &&
		result.Data.TX.Result == transaction.Transaction_SUCCESS &&
		result.Data.TX.ResultCode == transaction.Transaction_Ok &&
		result.Data.TX.Logs == nil {
		return nil, fmt.Errorf("invalid TX logs, if the transaction hash is correct, please try with a archive node")
	}

	return result.Data.TX, nil
}

func getTXByID(hash string) error {
	tx, err := fetchTX(hash)
	if err != nil {
		return err
	}

	// respond with error if await is set and tx still pending
	if await && tx.Status == api.TRANSACTION_STATUS_PENDING {
		return fmt.Errorf("transaction is still pending")
	}

	blockResult, err := fetchBlockByNonce(tx.Block)
	if err != nil {
		return err
	}

	// a pending transaction is not in a block yet: it is processed under the fork as it is now
	var epoch *uint32
	if tx.Status != api.TRANSACTION_STATUS_PENDING {
		blockEpoch := blockResult.GetEpoch()
		epoch = &blockEpoch
	}

	return formatAndDumpTX(tx, hash, blockResult, epoch)
}

func fetchBlockByNonce(nonce uint64) (*api.Block, error) {
	result := struct {
		Data struct {
			Block *api.Block `json:"block"`
		} `json:"data"`
		Error string `json:"error"`
		Code  string `json:"code"`
	}{}

	err := utils.GetURL(fmt.Sprintf("%s/block/by-nonce/%d", nodeAPI, nonce), &result)
	if err != nil {
		return nil, err
	}

	if result.Data.Block == nil {
		return nil, fmt.Errorf("invalid block, if the block nonce is correct, please try with a archive node")
	}

	return result.Data.Block, nil
}

func formatAndDumpRawTX(tx *transaction.Transaction) error {
	// Compute the hash from the unsigned RawData so reviewers can see the
	// final tx hash before authorizing the signature. The hash is fully
	// determined by RawData and does not depend on the signature, so it is
	// safe (and stable) to display at this point.
	var hashHex string
	if tx != nil && tx.RawData != nil {
		hash, err := computeTxHash(tx)
		if err != nil {
			return fmt.Errorf("failed to compute tx hash from raw data: %w", err)
		}
		hashHex = hex.EncodeToString(hash)
	}

	return formatAndDumpTX(&api.Transaction{
		Transaction: tx,
	}, hashHex, &api.Block{
		Block:        &block.Block{},
		Hash:         "",
		Status:       "",
		Transactions: nil,
	}, nil)
}

// pqSignersAt asks the node whether PQSignaturesV1 applies at an epoch; a nil epoch is the epoch
// the node is at now, for a transaction that is not in a block yet. Before the fork the chain
// stores every permission signer as ed25519, and the transaction is shown that way (KLC-3131).
// A node that doesn't schedule the fork, such as one built before it, or that can't answer, is
// taken as before it: every live chain is, until the fork is scheduled.
func pqSignersAt(epoch *uint32) bool {
	enableEpochs := struct {
		Data struct {
			Config struct {
				EnableEpochs struct {
					// a pointer, so a node that doesn't know the fork is told apart from activation at 0
					PQSignaturesV1 *uint32
				}
			} `json:"config"`
		} `json:"data"`
	}{}
	if err := utils.GetURL(fmt.Sprintf("%s/node/enable-epochs", nodeAPI), &enableEpochs); err != nil {
		fmt.Fprintf(os.Stderr, "%s: could not read the node's enable epochs: %v\n", beforeTheFork, err)
		return false
	}
	activation := enableEpochs.Data.Config.EnableEpochs.PQSignaturesV1
	if activation == nil {
		fmt.Fprintf(os.Stderr, "%s: the node doesn't schedule PQSignaturesV1\n", beforeTheFork)
		return false
	}

	if epoch == nil {
		current, ok := currentEpoch()
		if !ok {
			return false
		}
		epoch = &current
	}

	return *epoch >= *activation
}

// beforeTheFork starts the warning printed when the operator can't tell the fork state
const beforeTheFork = "signers are shown as before PQSignaturesV1"

// currentEpoch is the epoch the node reports it is at
func currentEpoch() (uint32, bool) {
	status := struct {
		Data struct {
			Metrics map[string]any `json:"metrics"`
		} `json:"data"`
	}{}
	if err := utils.GetURL(fmt.Sprintf("%s/node/status", nodeAPI), &status); err != nil {
		fmt.Fprintf(os.Stderr, "%s: could not read the node's epoch: %v\n", beforeTheFork, err)
		return 0, false
	}
	current, ok := status.Data.Metrics[core.MetricEpochNumber].(float64)
	if !ok {
		fmt.Fprintf(os.Stderr, "%s: the node reports no epoch\n", beforeTheFork)
		return 0, false
	}
	return uint32(current), true // #nosec G115 -- an epoch number
}

func formatAndDumpTX(tx *api.Transaction, hash string, block *api.Block, epoch *uint32) error {
	cp, err := indexer.NewCommonProcessor(walletPubKeyConverter, validatorPubKeyConverter, pqSignersAt(epoch))
	if err != nil {
		return err
	}
	txDecoded := cp.BuildTransaction(tx.Transaction, hash, block)
	if err != nil {
		return err
	}

	if txDecoded.BlockNum <= 0 {
		txDecoded.Status = api.TRANSACTION_STATUS_PENDING
		txDecoded.ResultCode = ""
	}

	// indexer does not index or populate logs, we have to manually populate for the operator
	if txDecoded.Logs == nil && tx.Logs != nil {
		events := make([]*data.Event, 0)
		if tx.Logs.Events != nil {
			for _, event := range tx.Logs.Events {
				events = append(events, &data.Event{
					Address:    event.Address,
					Identifier: event.Identifier,
					Topics:     event.Topics,
					Data:       event.Data,
				})
			}
		}
		txDecoded.Logs = &data.Logs{
			Address:    tx.Logs.Address,
			ContractID: tx.Logs.ContractID,
			Events:     events,
		}
	}

	err = cp.DecodeContract(txDecoded, tx.Transaction, nil, nil, nil, block.GetTimestamp())
	if err != nil {
		return err
	}

	return DumpAsJson(txDecoded)
}

func getAssetData(assetID string) (*kapps.KDAData, error) {
	kdaNonNonce := strings.Split(assetID, "/")[0]

	result := struct {
		Data struct {
			Asset kapps.KDAData `json:"asset"`
		} `json:"data"`
		Error string `json:"error"`
		Code  string `json:"code"`
	}{}

	err := utils.GetURL(fmt.Sprintf("%s/asset/%s", nodeAPI, kdaNonNonce), &result)
	if err != nil {
		return nil, err
	}

	return &result.Data.Asset, nil
}

func getAllowanceData(addr, kdaID string) (int64, int64, error) {
	result := struct {
		Data struct {
			Allowance      int64 `json:"allowance"`
			StakingRewards int64 `json:"stakingRewards"`
		} `json:"data"`
		Error string `json:"error"`
		Code  string `json:"code"`
	}{}

	err := utils.GetURL(fmt.Sprintf("%s/address/%s/allowance?asset=%s", nodeAPI, addr, kdaID), &result)
	if err != nil {
		return 0, 0, err
	}

	precision := uint32(6)
	if len(kdaID) > 0 && kdaID != string(kdautils.KLVIdentifier) && kdaID != string(kdautils.KFIIdentifier) {
		kda, err := getAssetData(kdaID)
		if err != nil {
			return 0, 0, err
		}

		precision = kda.Precision
	}

	allowance := float64(result.Data.Allowance) / math.Pow10(int(precision))
	stakingRewards := float64(result.Data.StakingRewards) / math.Pow10(int(precision))

	return int64(allowance), int64(stakingRewards), nil
}
