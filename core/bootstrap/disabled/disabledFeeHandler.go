package disabled

import (
	"math"

	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/core/process/txsimulator"
	"github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/kapps"
)

// FeeHandler represents a disabled fee handler implementation
type FeeHandler struct {
}

func (fh *FeeHandler) SetProposalController(controller kapps.ActiveProposalController) error {
	return nil
}

// SetTXSimulatorProcessor will load the tx simulator processor into ed instance
func (fh *FeeHandler) SetTXSimulatorProcessor(txSimulatorProcessor txsimulator.TransactionSimulatorProcessor) error {
	return nil
}

// CheckValidityTxValues returns nil
func (fh *FeeHandler) CheckValidityTxValues(tx process.TransactionWithFeeHandler) (*transaction.CostResponse, error) {
	return &transaction.CostResponse{}, nil
}

// IsInterfaceNil returns true if there is no value under the interface
func (fh *FeeHandler) IsInterfaceNil() bool {
	return fh == nil
}

func (fh *FeeHandler) ComputeGasLimit(tx data.TransactionHandler) uint64 {
	return 0
}

// LeaderPercentage returns the leader percentage
func (fh *FeeHandler) LeaderPercentage() float64 {
	return 0
}

func (fh *FeeHandler) MaxGasLimitPerBlock() uint64 {
	return math.MaxUint64
}

func (fh *FeeHandler) MaxGasLimitPerTX() uint64 {
	return math.MaxUint64
}

// IsProposalControllerSet returns true: the disabled handler serves fixed
// limits, it never reads the proposal controller
func (fh *FeeHandler) IsProposalControllerSet() bool {
	return true
}

func (ed *FeeHandler) ComputeGas(tx *transaction.Transaction, computedCost *transaction.CostResponse) (uint64, uint64, error) {
	return 0, 0, nil
}

// ComputeTransactionCost will calculate how many gas units a transaction will consume
func (ed *FeeHandler) ComputeTransactionCost(_ process.TransactionWithFeeHandler, _ bool) (*transaction.CostResponse, error) {
	return &transaction.CostResponse{}, nil
}

// MaxSignatureFee returns 0
func (fh *FeeHandler) MaxSignatureFee() (int64, error) {
	return 0, nil
}

// ComputeSignatureFee returns 0
func (fh *FeeHandler) ComputeSignatureFee(_ *state.Permission) (int64, error) {
	return 0, nil
}
