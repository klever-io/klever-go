package mock

import (
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/core/process/txsimulator"
	"github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/kapps"
)

// FeeHandlerStub -
type FeeHandlerStub struct {
	MaxGasLimitPerBlockValue      uint64
	MaxGasLimitPerTxValue         uint64
	CheckValidityTxValuesCalled   func(tx process.TransactionWithFeeHandler) (*transaction.CostResponse, error)
	ComputeTransactionCostCalled  func(tx process.TransactionWithFeeHandler) (*transaction.CostResponse, error)
	ComputeGasCalled              func(tx *transaction.Transaction, computedCost *transaction.CostResponse) (uint64, uint64, error)
	EpochConfirmedCalled          func(epoch uint32)
	SetProposalControllerCalled   func(controller kapps.ActiveProposalController) error
	MaxSignatureFeeCalled         func() (int64, error)
	ComputeSignatureFeeCalled     func(permission *state.Permission) (int64, error)
	IsProposalControllerSetCalled func() bool
}

func (fhs *FeeHandlerStub) ComputeGas(tx *transaction.Transaction, computedCost *transaction.CostResponse) (uint64, uint64, error) {
	if fhs.ComputeGasCalled != nil {
		return fhs.ComputeGasCalled(tx, computedCost)
	}
	return 0, 0, nil
}

// ComputeTransactionCost
func (fhs *FeeHandlerStub) ComputeTransactionCost(tx process.TransactionWithFeeHandler, _ bool) (*transaction.CostResponse, error) {
	if fhs.ComputeTransactionCostCalled != nil {
		return fhs.ComputeTransactionCostCalled(tx)
	}
	return &transaction.CostResponse{}, nil
}

func (fhs *FeeHandlerStub) SetProposalController(controller kapps.ActiveProposalController) error {
	if fhs.SetProposalControllerCalled != nil {
		return fhs.SetProposalControllerCalled(controller)
	}
	return nil
}

func (fhs *FeeHandlerStub) SetTXSimulatorProcessor(txSimulatorProcessor txsimulator.TransactionSimulatorProcessor) error {
	return nil
}

// CheckValidityTxValues -
func (fhs *FeeHandlerStub) CheckValidityTxValues(tx process.TransactionWithFeeHandler) (*transaction.CostResponse, error) {
	if fhs.CheckValidityTxValuesCalled != nil {
		return fhs.CheckValidityTxValuesCalled(tx)
	}
	return &transaction.CostResponse{}, nil
}

// EpochConfirmed -
func (fhs *FeeHandlerStub) EpochConfirmed(epoch uint32) {
	if fhs.EpochConfirmedCalled != nil {
		fhs.EpochConfirmedCalled(epoch)
	}
}

func (fhs *FeeHandlerStub) ComputeGasLimit(tx data.TransactionHandler) uint64 {
	return 0
}

// LeaderPercentage returns the leader percentage
func (fhs *FeeHandlerStub) LeaderPercentage() float64 {
	return 0
}

func (fhs *FeeHandlerStub) MaxGasLimitPerBlock() uint64 {
	return fhs.MaxGasLimitPerBlockValue
}

func (fhs *FeeHandlerStub) MaxGasLimitPerTX() uint64 {
	return fhs.MaxGasLimitPerTxValue
}

// IsProposalControllerSet - wired unless the hook says otherwise
func (fhs *FeeHandlerStub) IsProposalControllerSet() bool {
	if fhs.IsProposalControllerSetCalled != nil {
		return fhs.IsProposalControllerSetCalled()
	}

	return true
}

// IsInterfaceNil returns true if there is no value under the interface
func (fhs *FeeHandlerStub) IsInterfaceNil() bool {
	return fhs == nil
}

// ComputeSignatureFee -
func (fhs *FeeHandlerStub) ComputeSignatureFee(permission *state.Permission) (int64, error) {
	if fhs.ComputeSignatureFeeCalled != nil {
		return fhs.ComputeSignatureFeeCalled(permission)
	}
	return 0, nil
}

// MaxSignatureFee -
func (fhs *FeeHandlerStub) MaxSignatureFee() (int64, error) {
	if fhs.MaxSignatureFeeCalled != nil {
		return fhs.MaxSignatureFeeCalled()
	}
	return 0, nil
}
