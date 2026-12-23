package mock

import (
	"context"

	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/data/endProcess"
)

// BootstrapperMock mocks the implementation for a Bootstrapper
type BootstrapperMock struct {
	CreateAndCommitEmptyBlockCalled func() (data.HeaderHandler, error)
	AddSyncStateListenerCalled      func(func(bool))
	GetNodeStateCalled              func() core.NodeState
	StartSyncingBlocksCalled        func()
	SetStatusHandlerCalled          func(handler core.AppStatusHandler) error
	ReachedSyncUntilCalled          func(header data.HeaderHandler) bool
}

// CreateAndCommitEmptyBlock -
func (boot *BootstrapperMock) CreateAndCommitEmptyBlock() (data.HeaderHandler, error) {
	if boot.CreateAndCommitEmptyBlockCalled != nil {
		return boot.CreateAndCommitEmptyBlockCalled()
	}

	return &block.Block{}, nil
}

func (boot *BootstrapperMock) LoadStorage() error {
	return nil
}

func (boot *BootstrapperMock) LoadSyncUntil(syncUntil uint32) {

}

// ReachedSyncUntil -
func (boot *BootstrapperMock) ReachedSyncUntil(header data.HeaderHandler) bool {
	if boot.ReachedSyncUntilCalled != nil {
		return boot.ReachedSyncUntilCalled(header)
	}

	return false
}

func (boot *BootstrapperMock) LoadStopNodeChannel(chanStopNodeProcess chan endProcess.ArgEndProcess) {

}

// StopSyncing -
func (boot *BootstrapperMock) StopSyncing(_ context.Context) error {
	return nil
}

// AddSyncStateListener -
func (boot *BootstrapperMock) AddSyncStateListener(syncStateNotifier func(isSyncing bool)) {
	if boot.AddSyncStateListenerCalled != nil {
		boot.AddSyncStateListenerCalled(syncStateNotifier)
	}
}

// GetNodeState -
func (boot *BootstrapperMock) GetNodeState() core.NodeState {
	if boot.GetNodeStateCalled != nil {
		return boot.GetNodeStateCalled()
	}

	return core.NsSynchronized
}

// StartSyncingBlocks -
func (boot *BootstrapperMock) StartSyncingBlocks() {
	boot.StartSyncingBlocksCalled()
}

// SetStatusHandler -
func (boot *BootstrapperMock) SetStatusHandler(handler core.AppStatusHandler) error {
	return boot.SetStatusHandlerCalled(handler)
}

// Close -
func (boot *BootstrapperMock) Close() error {
	return nil
}

// IsInterfaceNil returns true if there is no value under the interface
func (boot *BootstrapperMock) IsInterfaceNil() bool {
	return boot == nil
}
