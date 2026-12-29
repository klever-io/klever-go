package slot

import (
	"bytes"
	"fmt"
	"sync"

	logger "github.com/klever-io/klever-go-logger"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/consensus"
	"github.com/klever-io/klever-go/crypto"
	"github.com/klever-io/klever-go/network/p2p"
	"github.com/klever-io/klever-go/tools"
	bitmaputil "github.com/klever-io/klever-go/tools/bitmap"
)

type consensusMessageValidator struct {
	consensusState       *ConsensusState
	consensusService     ConsensusService
	peerSignatureHandler crypto.PeerSignatureHandler

	signatureSize       int
	publicKeySize       int
	publicKeyBitmapSize int
	hasherSize          int
	chainID             []byte

	mutPkConsensusMessages sync.RWMutex
	mapPkConsensusMessages map[string]map[consensus.MessageType]uint32
}

// ArgsConsensusMessageValidator holds the consensus message validator arguments
type ArgsConsensusMessageValidator struct {
	ConsensusState       *ConsensusState
	ConsensusService     ConsensusService
	PeerSignatureHandler crypto.PeerSignatureHandler
	SignatureSize        int
	PublicKeySize        int
	HasherSize           int
	ChainID              []byte
}

// NewConsensusMessageValidator creates a new consensusMessageValidator object
func NewConsensusMessageValidator(args *ArgsConsensusMessageValidator) (*consensusMessageValidator, error) {
	cmv := &consensusMessageValidator{
		consensusState:       args.ConsensusState,
		consensusService:     args.ConsensusService,
		peerSignatureHandler: args.PeerSignatureHandler,
		signatureSize:        args.SignatureSize,
		publicKeySize:        args.PublicKeySize,
		chainID:              args.ChainID,
		hasherSize:           args.HasherSize,
	}

	cmv.publicKeyBitmapSize = cmv.getPublicKeyBitmapSize()
	cmv.mapPkConsensusMessages = make(map[string]map[consensus.MessageType]uint32)

	return cmv, nil
}

func (cmv *consensusMessageValidator) getPublicKeyBitmapSize() int {
	sizeConsensus := cmv.consensusState.consensusGroupSize
	bitmapSize := sizeConsensus / 8
	if sizeConsensus%8 != 0 {
		bitmapSize++
	}

	return bitmapSize
}

func (cmv *consensusMessageValidator) checkConsensusMessageValidity(cnsMsg *consensus.Message, originator core.PeerID) error {
	if !bytes.Equal(cnsMsg.ChainID, cmv.chainID) {
		return fmt.Errorf("%w : received chain ID from consensus topic is invalid: %s",
			ErrInvalidChainID,
			logger.DisplayByteSlice(cnsMsg.ChainID))
	}

	err := cmv.checkConsensusMessageValidityForMessageType(cnsMsg)
	if err != nil {
		return err
	}

	if !cmv.isBlockHeaderHashSizeValid(cnsMsg) {
		return fmt.Errorf("%w : received header hash from consensus topic has an invalid size: %d",
			ErrInvalidHeaderHashSize,
			len(cnsMsg.BlockHeaderHash))
	}

	if len(cnsMsg.PubKey) != cmv.publicKeySize {
		return fmt.Errorf("%w : received public key from consensus topic has an invalid size: %d",
			ErrInvalidPublicKeySize,
			len(cnsMsg.PubKey))
	}

	if len(cnsMsg.Signature) != cmv.signatureSize {
		return fmt.Errorf("%w : received signature from consensus topic has an invalid size: %d",
			ErrInvalidSignatureSize,
			len(cnsMsg.Signature))
	}

	isNodeInConsensusGroup := cmv.consensusState.IsNodeInConsensusGroup(string(cnsMsg.PubKey))
	if !isNodeInConsensusGroup {
		return fmt.Errorf("%w : received message from consensus topic has an invalid public key: %s",
			ErrNodeIsNotInConsensusGroup,
			logger.DisplayByteSlice(cnsMsg.PubKey))
	}

	msgType := consensus.MessageType(cnsMsg.MsgType)

	cmv.consensusState.RLockSlotState()
	currentSlotIndex := cmv.consensusState.SlotIndex
	cmv.consensusState.RUnlockSlotState()

	if currentSlotIndex+1 < cnsMsg.SlotIndex {
		log.Trace("received message from consensus topic has a future slot",
			"msg type", cmv.consensusService.GetStringValue(msgType),
			"from", cnsMsg.PubKey,
			"header hash", cnsMsg.BlockHeaderHash,
			"msg slot", cnsMsg.SlotIndex,
			"slot", currentSlotIndex,
		)

		return fmt.Errorf("%w : received message from consensus topic has a future slot: %d",
			ErrMessageForFutureSlot,
			cnsMsg.SlotIndex)
	}

	if currentSlotIndex > cnsMsg.SlotIndex {
		log.Trace("received message from consensus topic has a past slot",
			"msg type", cmv.consensusService.GetStringValue(msgType),
			"from", cnsMsg.PubKey,
			"header hash", cnsMsg.BlockHeaderHash,
			"msg slot", cnsMsg.SlotIndex,
			"slot", currentSlotIndex,
		)

		return fmt.Errorf("%w : received message from consensus topic has a past slot: %d",
			ErrMessageForPastSlot,
			cnsMsg.SlotIndex)
	}

	if cmv.isMessageTypeLimitReached(cnsMsg.PubKey, cnsMsg.SlotIndex, msgType) {
		log.Trace("received message type from consensus topic reached the limit",
			"msg type", cmv.consensusService.GetStringValue(msgType),
			"public key", cnsMsg.PubKey,
		)

		return fmt.Errorf("%w : received message type %s from consensus topic reached the limit for public key: %s",
			ErrMessageTypeLimitReached,
			cmv.consensusService.GetStringValue(msgType),
			logger.DisplayByteSlice(cnsMsg.PubKey))
	}

	err = cmv.peerSignatureHandler.VerifyPeerSignature(cnsMsg.PubKey, core.PeerID(cnsMsg.OriginatorPid), cnsMsg.Signature)
	if err != nil {
		return fmt.Errorf("%w : verify signature for received message from consensus topic failed: %s",
			crypto.ErrInvalidSignature,
			err.Error())
	}

	cnsMsgOriginator := core.PeerID(cnsMsg.OriginatorPid)
	if cnsMsgOriginator != originator {
		return fmt.Errorf("%w : pubsub originator pid: %s, cnsMsg.OriginatorPid: %s",
			ErrOriginatorMismatch, p2p.PeerIDToShortString(originator), p2p.PeerIDToShortString(cnsMsgOriginator))
	}

	// counted before the leader check, so that a non-leader's repeats also reach the limit
	cmv.addMessageTypeToPublicKey(cnsMsg.PubKey, cnsMsg.SlotIndex, msgType)

	return cmv.checkSenderIsLeader(cnsMsg)
}

// checkSenderIsLeader rejects header and final-info messages not sent by the slot's leader. While the group of
// the message's slot is not installed yet the leader is unknown, so the check is left to the subslot handlers.
// A node whose current block is stale may compute another leader; it then rejects, and does not relay, the real one.
func (cmv *consensusMessageValidator) checkSenderIsLeader(cnsMsg *consensus.Message) error {
	msgType := consensus.MessageType(cnsMsg.MsgType)
	isLeaderOnlyMessage := cmv.consensusService.IsMessageWithBlockHeader(msgType) ||
		cmv.consensusService.IsMessageWithFinalInfo(msgType)
	if !isLeaderOnlyMessage {
		return nil
	}

	leader, isKnown := cmv.consensusState.leaderForSlot(cnsMsg.SlotIndex)
	if !isKnown || leader == string(cnsMsg.PubKey) {
		return nil
	}

	return fmt.Errorf("%w : received message type %s from consensus topic has the public key: %s",
		ErrNodeIsNotLeader,
		cmv.consensusService.GetStringValue(msgType),
		logger.DisplayByteSlice(cnsMsg.PubKey))
}

// checkRedundancyResetAuthenticity checks that a message was really sent by its key's owner, without the
// per-slot type limit: an active backup fills that limit for the shared key before the main's copy arrives.
func (cmv *consensusMessageValidator) checkRedundancyResetAuthenticity(cnsMsg *consensus.Message, originator core.PeerID) error {
	if !bytes.Equal(cnsMsg.ChainID, cmv.chainID) {
		return ErrInvalidChainID
	}
	if len(cnsMsg.Signature) != cmv.signatureSize {
		return ErrInvalidSignatureSize
	}

	cmv.consensusState.RLockSlotState()
	currentSlotIndex := cmv.consensusState.SlotIndex
	cmv.consensusState.RUnlockSlotState()

	// one slot of tolerance either way for clock drift between main and backup
	if cnsMsg.SlotIndex > currentSlotIndex+1 {
		return ErrMessageForFutureSlot
	}
	if cnsMsg.SlotIndex < currentSlotIndex-1 {
		return ErrMessageForPastSlot
	}

	if core.PeerID(cnsMsg.OriginatorPid) != originator {
		return ErrOriginatorMismatch
	}

	return cmv.peerSignatureHandler.VerifyPeerSignature(cnsMsg.PubKey, originator, cnsMsg.Signature)
}

func (cmv *consensusMessageValidator) isBlockHeaderHashSizeValid(cnsMsg *consensus.Message) bool {
	return len(cnsMsg.BlockHeaderHash) == cmv.hasherSize
}

func (cmv *consensusMessageValidator) checkConsensusMessageValidityForMessageType(cnsMsg *consensus.Message) error {
	msgType := consensus.MessageType(cnsMsg.MsgType)

	if cmv.consensusService.IsMessageWithBlockHeader(msgType) {
		return cmv.checkMessageWithBlockHeaderValidity(cnsMsg)
	}

	if cmv.consensusService.IsMessageWithSignature(msgType) {
		return cmv.checkMessageWithSignatureValidity(cnsMsg)
	}

	if cmv.consensusService.IsMessageWithFinalInfo(msgType) {
		return cmv.checkMessageWithFinalInfoValidity(cnsMsg)
	}

	return fmt.Errorf("%w : received message type from consensus topic is invalid: %d",
		ErrInvalidMessageType,
		msgType)
}

func (cmv *consensusMessageValidator) checkMessageWithBlockHeaderValidity(cnsMsg *consensus.Message) error {
	isMessageInvalid := cnsMsg.SignatureShare != nil ||
		cnsMsg.PubKeysBitmap != nil ||
		cnsMsg.AggregateSignature != nil ||
		cnsMsg.LeaderSignature != nil

	if isMessageInvalid {
		log.Trace("received message from consensus topic is invalid",
			"body len", len(cnsMsg.Header),
			"SignatureShare", cnsMsg.SignatureShare,
			"PubKeysBitmap", cnsMsg.PubKeysBitmap,
			"AggregateSignature", cnsMsg.AggregateSignature,
			"LeaderSignature", cnsMsg.LeaderSignature)

		return fmt.Errorf("%w : received message from public key: %s from consensus topic is invalid",
			ErrInvalidMessage,
			logger.DisplayByteSlice(cnsMsg.PubKey))
	}

	headerLen := len(cnsMsg.Header)
	if headerLen == 0 || headerLen > tools.MegabyteSize {
		return fmt.Errorf("%w : received header from consensus topic has an invalid size: %d",
			ErrInvalidHeaderSize,
			len(cnsMsg.Header))
	}

	return nil
}

func (cmv *consensusMessageValidator) checkMessageWithSignatureValidity(cnsMsg *consensus.Message) error {
	isMessageInvalid := cnsMsg.Header != nil ||
		cnsMsg.PubKeysBitmap != nil ||
		cnsMsg.AggregateSignature != nil ||
		cnsMsg.LeaderSignature != nil

	if isMessageInvalid {
		log.Trace("received message from consensus topic is invalid",
			"header len", len(cnsMsg.Header),
			"PubKeysBitmap", cnsMsg.PubKeysBitmap,
			"AggregateSignature", cnsMsg.AggregateSignature,
			"LeaderSignature", cnsMsg.LeaderSignature)

		return fmt.Errorf("%w : received message from public key: %s from consensus topic is invalid",
			ErrInvalidMessage,
			logger.DisplayByteSlice(cnsMsg.PubKey))
	}

	if len(cnsMsg.SignatureShare) != cmv.signatureSize {
		return fmt.Errorf("%w : received signature share from consensus topic has an invalid size: %d",
			ErrInvalidSignatureSize,
			len(cnsMsg.SignatureShare))
	}

	return nil
}

func (cmv *consensusMessageValidator) checkMessageWithFinalInfoValidity(cnsMsg *consensus.Message) error {
	isMessageInvalid := cnsMsg.Header != nil ||
		cnsMsg.SignatureShare != nil

	if isMessageInvalid {
		log.Trace("received message from consensus topic is invalid",
			"header len", len(cnsMsg.Header),
			"SignatureShare", cnsMsg.SignatureShare)

		return fmt.Errorf("%w : received message from public key: %s from consensus topic is invalid",
			ErrInvalidMessage,
			logger.DisplayByteSlice(cnsMsg.PubKey))
	}

	if len(cnsMsg.PubKeysBitmap) != cmv.publicKeyBitmapSize {
		return fmt.Errorf("%w : received public key bitmap from consensus topic has an invalid size: %d",
			ErrInvalidPublicKeyBitmapSize,
			len(cnsMsg.PubKeysBitmap))
	}

	// Reject bitmaps whose padding bits (positions >= consensusGroupSize) are set before the bitmap
	// is copied into a header and passed to VerifySignature. Those positions map to no real validator,
	// so a malicious leader could otherwise inflate the apparent signer set (KLR-04).
	if bitmaputil.HasPaddingBitsSet(cnsMsg.PubKeysBitmap, cmv.consensusState.consensusGroupSize) {
		return fmt.Errorf("%w : received public key bitmap from consensus topic has non-zero padding bits",
			ErrInvalidPublicKeyBitmapSize)
	}

	if len(cnsMsg.AggregateSignature) != cmv.signatureSize {
		return fmt.Errorf("%w : received aggregate signature from consensus topic has an invalid size: %d",
			ErrInvalidSignatureSize,
			len(cnsMsg.AggregateSignature))
	}

	if len(cnsMsg.LeaderSignature) != cmv.signatureSize {
		return fmt.Errorf("%w : received leader signature from consensus topic has an invalid size: %d",
			ErrInvalidSignatureSize,
			len(cnsMsg.LeaderSignature))
	}

	return nil
}

func (cmv *consensusMessageValidator) isMessageTypeLimitReached(pk []byte, slot int64, msgType consensus.MessageType) bool {
	cmv.mutPkConsensusMessages.RLock()
	defer cmv.mutPkConsensusMessages.RUnlock()

	key := fmt.Sprintf("%s_%d", string(pk), slot)

	mapMsgType, ok := cmv.mapPkConsensusMessages[key]
	if !ok {
		return false
	}

	numMsgType, ok := mapMsgType[msgType]
	if !ok {
		return false
	}

	return numMsgType >= MaxNumOfMessageTypeAccepted
}

func (cmv *consensusMessageValidator) addMessageTypeToPublicKey(pk []byte, slot int64, msgType consensus.MessageType) {
	cmv.mutPkConsensusMessages.Lock()
	defer cmv.mutPkConsensusMessages.Unlock()

	key := fmt.Sprintf("%s_%d", string(pk), slot)

	mapMsgType, ok := cmv.mapPkConsensusMessages[key]
	if !ok {
		mapMsgType = make(map[consensus.MessageType]uint32)
		cmv.mapPkConsensusMessages[key] = mapMsgType
	}

	mapMsgType[msgType]++
}

func (cmv *consensusMessageValidator) resetConsensusMessages() {
	cmv.mutPkConsensusMessages.Lock()
	cmv.mapPkConsensusMessages = make(map[string]map[consensus.MessageType]uint32)
	cmv.mutPkConsensusMessages.Unlock()
}
