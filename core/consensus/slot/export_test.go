package slot

import (
	"fmt"
	"sync/atomic"

	cMock "github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/consensus"
	"github.com/klever-io/klever-go/core/consensus/mock"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/tools/marshal"
)

type SlotConsensus struct {
	*slotConsensus
}

func NewSlotConsensusWrapper(rcns *slotConsensus) *SlotConsensus {
	return &SlotConsensus{
		slotConsensus: rcns,
	}
}

// worker

func (wrk *Worker) BlockProcessor() process.BlockProcessor {
	return wrk.blockProcessor
}

func (wrk *Worker) SetBlockProcessor(blockProcessor process.BlockProcessor) {
	wrk.blockProcessor = blockProcessor
}

func (wrk *Worker) NewBlockProcessor(obj interface{}) {
	wrk.blockProcessor = &mock.BlockProcessorMock{
		DecodeBlockHeaderCalled: func(dta []byte) data.HeaderHandler {
			return &cMock.HeaderHandlerStub{
				GetBlockHeaderCalled: func() interface{} {
					return obj
				},
				GetSlotCalled: func() uint64 {
					if header, ok := obj.(interface{ GetSlot() uint64 }); ok {
						return header.GetSlot()
					}
					return 0
				},
			}
		},
	}
}

func (wrk *Worker) Bootstrapper() process.Bootstrapper {
	return wrk.bootstrapper
}

func (wrk *Worker) SetBootstrapper(bootstrapper process.Bootstrapper) {
	wrk.bootstrapper = bootstrapper
}

func (wrk *Worker) BroadcastMessenger() consensus.BroadcastMessenger {
	return wrk.broadcastMessenger
}

func (wrk *Worker) SetBroadcastMessenger(broadcastMessenger consensus.BroadcastMessenger) {
	wrk.broadcastMessenger = broadcastMessenger
}

func (wrk *Worker) ConsensusState() *ConsensusState {
	return wrk.consensusState
}

func (wrk *Worker) SetConsensusState(consensusState *ConsensusState) {
	wrk.consensusState = consensusState
}

func (wrk *Worker) ForkDetector() process.ForkDetector {
	return wrk.forkDetector
}

func (wrk *Worker) SetForkDetector(forkDetector process.ForkDetector) {
	wrk.forkDetector = forkDetector
}

func (wrk *Worker) Marshalizer() marshal.Marshalizer {
	return wrk.marshalizer
}

func (wrk *Worker) SetMarshalizer(marshalizer marshal.Marshalizer) {
	wrk.marshalizer = marshalizer
}

func (wrk *Worker) SlotManager() consensus.SlotManager {
	return wrk.slotManager
}

func (wrk *Worker) SetNodeRedundancyHandler(nodeRedundancyHandler consensus.NodeRedundancyHandler) {
	wrk.nodeRedundancyHandler = nodeRedundancyHandler
}

func (wrk *Worker) SetSlotManager(slotManager consensus.SlotManager) {
	wrk.slotManager = slotManager
}

func (wrk *Worker) CheckSignature(cnsData *consensus.Message) error {
	return wrk.peerSignatureHandler.VerifyPeerSignature(cnsData.PubKey, core.PeerID(cnsData.OriginatorPid), cnsData.Signature)
}

func (wrk *Worker) ExecuteMessage(cnsDtaList []*consensus.Message) {
	wrk.executeMessage(cnsDtaList)
}

func (wrk *Worker) InitReceivedMessages() {
	wrk.initReceivedMessages()
}

func (wrk *Worker) ReceivedSyncState(isNodeSynchronized bool) {
	wrk.receivedSyncState(isNodeSynchronized)
}

func (wrk *Worker) ReceivedMessages() map[consensus.MessageType][]*consensus.Message {
	wrk.mutReceivedMessages.RLock()
	defer wrk.mutReceivedMessages.RUnlock()

	return wrk.receivedMessages
}

// NumReceivedMessages counts under the lock, so it is safe while the worker is running
func (wrk *Worker) NumReceivedMessages(messageType consensus.MessageType) int {
	wrk.mutReceivedMessages.RLock()
	defer wrk.mutReceivedMessages.RUnlock()

	return len(wrk.receivedMessages[messageType])
}

func (wrk *Worker) SetReceivedMessages(messageType consensus.MessageType, cnsDta []*consensus.Message) {
	wrk.mutReceivedMessages.Lock()
	wrk.receivedMessages[messageType] = cnsDta
	wrk.mutReceivedMessages.Unlock()
}

func (wrk *Worker) NilReceivedMessages() {
	wrk.mutReceivedMessages.Lock()
	wrk.receivedMessages = nil
	wrk.mutReceivedMessages.Unlock()
}

func (wrk *Worker) ReceivedMessagesCalls() map[consensus.MessageType]func(*consensus.Message) bool {
	wrk.mutReceivedMessagesCalls.RLock()
	defer wrk.mutReceivedMessagesCalls.RUnlock()

	return wrk.receivedMessagesCalls
}

func (wrk *Worker) SetReceivedMessagesCalls(messageType consensus.MessageType, f func(*consensus.Message) bool) {
	wrk.mutReceivedMessagesCalls.Lock()
	wrk.receivedMessagesCalls[messageType] = f
	wrk.mutReceivedMessagesCalls.Unlock()
}

func (wrk *Worker) ExecuteMessageChannel() chan *consensus.Message {
	return wrk.executeMessageChannel
}

func (wrk *Worker) ConsensusStateChangedChannel() chan bool {
	return wrk.consensusStateChangedChannel
}

func (wrk *Worker) SetConsensusStateChangedChannel(consensusStateChangedChannel chan bool) {
	wrk.consensusStateChangedChannel = consensusStateChangedChannel
}

func (wrk *Worker) CheckSelfState(cnsDta *consensus.Message) error {
	return wrk.checkSelfState(cnsDta)
}

func (wrk *Worker) AppStatusHandler() core.AppStatusHandler {
	return wrk.appStatusHandler
}

func (wrk *Worker) ReportNetworkDegraded(leader string, consensusMessages []*consensus.Message) {
	wrk.reportNetworkDegraded(leader, consensusMessages)
}

func (wrk *Worker) LastNetworkDegradedAlertSlot() int64 {
	return atomic.LoadInt64(&wrk.lastNetworkDegradedAlertSlot)
}

func (wrk *Worker) ValidateMessageWithHeader(cnsMsg *consensus.Message) (data.HeaderHandler, error) {
	return wrk.validateMessageWithHeader(cnsMsg)
}

// consensusMessageValidator

func (cmv *consensusMessageValidator) CheckConsensusMessageValidity(cnsMsg *consensus.Message, originator core.PeerID) error {
	return cmv.checkConsensusMessageValidity(cnsMsg, originator)
}

func (cmv *consensusMessageValidator) CheckRedundancyResetAuthenticity(cnsMsg *consensus.Message, originator core.PeerID) error {
	return cmv.checkRedundancyResetAuthenticity(cnsMsg, originator)
}

func (cmv *consensusMessageValidator) CheckMessageWithFinalInfoValidity(cnsMsg *consensus.Message) error {
	return cmv.checkMessageWithFinalInfoValidity(cnsMsg)
}

func (cmv *consensusMessageValidator) CheckMessageWithSignatureValidity(cnsMsg *consensus.Message) error {
	return cmv.checkMessageWithSignatureValidity(cnsMsg)
}

func (cmv *consensusMessageValidator) CheckMessageWithBlockHeaderValidity(cnsMsg *consensus.Message) error {
	return cmv.checkMessageWithBlockHeaderValidity(cnsMsg)
}

func (cmv *consensusMessageValidator) CheckConsensusMessageValidityForMessageType(cnsMsg *consensus.Message) error {
	return cmv.checkConsensusMessageValidityForMessageType(cnsMsg)
}

func (cmv *consensusMessageValidator) IsBlockHeaderHashSizeValid(cnsMsg *consensus.Message) bool {
	return cmv.isBlockHeaderHashSizeValid(cnsMsg)
}

func (cmv *consensusMessageValidator) AddMessageTypeToPublicKey(pk []byte, slot int64, msgType consensus.MessageType) {
	cmv.addMessageTypeToPublicKey(pk, slot, msgType)
}

func (cmv *consensusMessageValidator) IsMessageTypeLimitReached(pk []byte, slot int64, msgType consensus.MessageType) bool {
	return cmv.isMessageTypeLimitReached(pk, slot, msgType)
}

func (cmv *consensusMessageValidator) GetNumOfMessageTypeForPublicKey(pk []byte, slot int64, msgType consensus.MessageType) uint32 {
	cmv.mutPkConsensusMessages.RLock()
	defer cmv.mutPkConsensusMessages.RUnlock()

	key := fmt.Sprintf("%s_%d", string(pk), slot)

	mapMsgType, ok := cmv.mapPkConsensusMessages[key]
	if !ok {
		return uint32(0)
	}

	return mapMsgType[msgType]
}

func (cmv *consensusMessageValidator) ResetConsensusMessages() {
	cmv.resetConsensusMessages()
}
