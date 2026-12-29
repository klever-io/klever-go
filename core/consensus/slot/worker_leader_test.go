package slot_test

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	cMock "github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/consensus"
	"github.com/klever-io/klever-go/core/consensus/mock"
	"github.com/klever-io/klever-go/core/consensus/slot"
	"github.com/klever-io/klever-go/core/consensus/slot/bls"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/crypto"
	"github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/sharding"
	"github.com/klever-io/klever-go/tools"
)

type leaderTestCounters struct {
	blacklisted atomic.Int32
	addHeader   atomic.Int32
	txRequests  atomic.Int32
	honesty     atomic.Int32
}

// createLeaderTestArgs returns worker args whose side effects are counted; decoded headers carry one missing tx
func createLeaderTestArgs() (*slot.WorkerArgs, *leaderTestCounters) {
	counters := &leaderTestCounters{}
	args := createDefaultWorkerArgs()

	antiflood := createMockP2PAntifloodHandler()
	antiflood.BlacklistPeerCalled = func(core.PeerID, string, time.Duration) { counters.blacklisted.Add(1) }
	args.AntifloodHandler = antiflood
	args.ForkDetector = &cMock.ForkDetectorMock{
		AddHeaderCalled: func(data.HeaderHandler, []byte, process.BlockHeaderState, []data.HeaderHandler, [][]byte) error {
			counters.addHeader.Add(1)
			return nil
		},
	}
	args.OnRequestTransactionTo = func([][]byte, core.PeerID) { counters.txRequests.Add(1) }
	args.PeerHonestyHandler = &cMock.PeerHonestyHandlerStub{
		ChangeScoreCalled: func(_ string, _ string, units int) { counters.honesty.Add(int32(units)) },
	}
	args.BlockProcessor = &mock.BlockProcessorMock{
		DecodeBlockHeaderCalled: func(buff []byte) data.HeaderHandler {
			header := &block.BlockHeader{}
			if err := args.Marshalizer.Unmarshal(header, buff); err != nil {
				return nil
			}
			return &block.Block{Header: header, TxHashes: [][]byte{[]byte("missing tx")}}
		},
	}

	return args, counters
}

func leaderTestHeaderMessage(t *testing.T, pubKey string, headerSlot uint64, msgSlot int64) *consensus.Message {
	header := &block.BlockHeader{ChainID: chainID, Slot: headerSlot}
	buff, err := mock.MarshalizerMock{}.Marshal(header)
	require.NoError(t, err)
	hash, err := tools.CalculateHash(mock.MarshalizerMock{}, &cMock.HasherMock{}, header)
	require.NoError(t, err)

	return consensus.NewConsensusMessage(hash, nil, buff, []byte(pubKey), signature, int(bls.MtBlockHeader),
		msgSlot, 0, chainID, nil, nil, nil, currentPid)
}

func leaderTestFinalInfoMessage(pubKey string) *consensus.Message {
	return consensus.NewConsensusMessage(blockHeaderHash, nil, nil, []byte(pubKey), signature,
		int(bls.MtBlockHeaderFinalInfo), 0, 0, chainID, []byte{0x01, 0x01}, signature, signature, currentPid)
}

func processLeaderTestMessage(t *testing.T, wrk *slot.Worker, cnsMsg *consensus.Message) error {
	buff, err := wrk.Marshalizer().Marshal(cnsMsg)
	require.NoError(t, err)

	return wrk.ProcessReceivedMessage(&cMock.P2PMessageMock{DataField: buff, PeerField: currentPid}, fromConnectedPeerId)
}

func TestWorker_ProcessReceivedMessageLeaderOnlyMessages(t *testing.T) {
	t.Parallel()

	const nonLeaderIndex = 2
	header := func(t *testing.T, pubKey string) *consensus.Message { return leaderTestHeaderMessage(t, pubKey, 0, 0) }
	finalInfo := func(_ *testing.T, pubKey string) *consensus.Message { return leaderTestFinalInfoMessage(pubKey) }

	noSetup := func(*slot.ConsensusState) {}
	cancelSlot := func(cns *slot.ConsensusState) { cns.SetSlotCanceled(true) }
	senderIsSelf := func(cns *slot.ConsensusState) { cns.SetSelfPubKey(cns.ConsensusGroup()[nonLeaderIndex]) }
	// a standby backup installs the group but never finishes the start slot
	standby := func(cns *slot.ConsensusState) { cns.ResetSlotStatus() }
	signatureUnfinished := func(cns *slot.ConsensusState) { cns.SetStatus(bls.SrSignature, slot.SsNotFinished) }

	tests := []struct {
		name            string
		message         func(*testing.T, string) *consensus.Message
		proposalSet     bool
		setup           func(*slot.ConsensusState)
		expectedHonesty int32
	}{
		{"header before the proposal", header, false, noSetup, slot.LeaderPeerHonestyDecreaseFactor},
		{"header after the proposal", header, true, noSetup, 0},
		{"header in a canceled slot", header, false, cancelSlot, 0},
		{"header with the node's own key", header, false, senderIsSelf, 0},
		{"header on a standby backup", header, false, standby, 0},
		{"final info before the proposal", finalInfo, false, noSetup, 0},
		{"final info after the proposal", finalInfo, true, noSetup, slot.LeaderPeerHonestyDecreaseFactor},
		{"final info before the signatures", finalInfo, true, signatureUnfinished, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			args, counters := createLeaderTestArgs()
			if !tt.proposalSet {
				args.ConsensusState.Data = nil
			}
			args.ConsensusState.SetStatus(bls.SrStartSlot, slot.SsFinished)
			args.ConsensusState.SetStatus(bls.SrSignature, slot.SsFinished)
			tt.setup(args.ConsensusState)
			wrk, err := slot.NewWorker(args)
			require.NoError(t, err)
			wrk.StartWorking()
			defer func() { _ = wrk.Close() }()
			group := args.ConsensusState.ConsensusGroup()

			// the rejected message still consumes the quota, so a repeat is cut off and penalized only once
			for _, expectedErr := range []error{slot.ErrNodeIsNotLeader, slot.ErrMessageTypeLimitReached} {
				err = processLeaderTestMessage(t, wrk, tt.message(t, group[nonLeaderIndex]))
				require.ErrorIs(t, err, expectedErr)
				assert.Equal(t, tt.expectedHonesty, counters.honesty.Load())
			}
			assert.Zero(t, counters.blacklisted.Load())
			assert.Zero(t, counters.addHeader.Load())
			assert.Never(t, func() bool { return counters.txRequests.Load() > 0 }, 50*time.Millisecond, 5*time.Millisecond)

			require.NoError(t, processLeaderTestMessage(t, wrk, tt.message(t, group[0])))
			assert.Equal(t, tt.expectedHonesty, counters.honesty.Load())
		})
	}
}

func TestWorker_ProcessReceivedMessageLeaderHeaderShouldReachForkDetectorAndRequestTxs(t *testing.T) {
	t.Parallel()

	args, counters := createLeaderTestArgs()
	wrk, err := slot.NewWorker(args)
	require.NoError(t, err)

	leader := args.ConsensusState.ConsensusGroup()[0]
	require.NoError(t, processLeaderTestMessage(t, wrk, leaderTestHeaderMessage(t, leader, 0, 0)))

	assert.Equal(t, int32(1), counters.addHeader.Load())
	assert.Eventually(t, func() bool { return counters.txRequests.Load() == 1 }, time.Second, time.Millisecond)
}

func TestWorker_ProcessReceivedMessageNonLeaderSignatureShouldWork(t *testing.T) {
	t.Parallel()

	args, _ := createLeaderTestArgs()
	wrk, err := slot.NewWorker(args)
	require.NoError(t, err)

	cnsMsg := consensus.NewConsensusMessage(blockHeaderHash, signature, nil, []byte(args.ConsensusState.ConsensusGroup()[2]),
		signature, int(bls.MtSignature), 0, 0, chainID, nil, nil, nil, currentPid)
	require.NoError(t, processLeaderTestMessage(t, wrk, cnsMsg))
}

func TestWorker_ProcessReceivedMessageUnauthenticatedNonLeaderShouldNotLoseHonesty(t *testing.T) {
	t.Parallel()

	args, counters := createLeaderTestArgs()
	args.ConsensusState.Data = nil
	args.ConsensusState.SetStatus(bls.SrStartSlot, slot.SsFinished)
	args.PeerSignatureHandler = &cMock.PeerSignatureHandler{Signer: &cMock.SingleSignerMock{
		VerifyStub: func(crypto.PublicKey, []byte, []byte) error { return crypto.ErrInvalidSignature },
	}}
	wrk, err := slot.NewWorker(args)
	require.NoError(t, err)

	err = processLeaderTestMessage(t, wrk, leaderTestHeaderMessage(t, args.ConsensusState.ConsensusGroup()[2], 0, 0))
	require.ErrorIs(t, err, crypto.ErrInvalidSignature)
	assert.Zero(t, counters.honesty.Load())
}

func TestWorker_ProcessReceivedMessageHeaderSlotMismatchShouldErrWithoutBlacklist(t *testing.T) {
	t.Parallel()

	for name, msgSlot := range map[string]int64{"current slot": 0, "next slot": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			args, counters := createLeaderTestArgs()
			wrk, err := slot.NewWorker(args)
			require.NoError(t, err)

			leader := args.ConsensusState.ConsensusGroup()[0]
			err = processLeaderTestMessage(t, wrk, leaderTestHeaderMessage(t, leader, 7, msgSlot))

			require.ErrorIs(t, err, slot.ErrHeaderSlotMismatch)
			assert.Zero(t, counters.blacklisted.Load())
			assert.Zero(t, counters.addHeader.Load())
			assert.Zero(t, wrk.NumReceivedMessages(bls.MtBlockHeader))
		})
	}
}

// The next slot's leader is unknown, so its header is cached even when it is not the current leader.
func TestWorker_ProcessReceivedMessageNextSlotHeaderFromNonLeaderShouldCache(t *testing.T) {
	t.Parallel()

	args, counters := createLeaderTestArgs()
	wrk, err := slot.NewWorker(args)
	require.NoError(t, err)

	nextLeader := args.ConsensusState.ConsensusGroup()[2]
	require.NoError(t, processLeaderTestMessage(t, wrk, leaderTestHeaderMessage(t, nextLeader, 1, 1)))

	assert.Equal(t, 1, wrk.NumReceivedMessages(bls.MtBlockHeader))
	assert.Zero(t, counters.honesty.Load())
}

// Drives the real start-slot subslot: its job advances the slot before its check installs the new group.
func TestWorker_HeaderReceivedBeforeTheNewGroupIsInstalledShouldBeProcessedAfterIt(t *testing.T) {
	t.Parallel()

	args, counters := createLeaderTestArgs()
	args.SlotManager = &mock.SlotManagerMock{SlotIndex: 1}
	wrk, err := slot.NewWorker(args)
	require.NoError(t, err)
	received := make(chan *consensus.Message, 1)
	wrk.AddReceivedMessageCall(bls.MtBlockHeader, func(cnsMsg *consensus.Message) bool {
		received <- cnsMsg
		return true
	})
	wrk.StartWorking()
	defer func() { _ = wrk.Close() }()

	oldGroup := args.ConsensusState.ConsensusGroup()
	oldLeader, newLeader := oldGroup[0], oldGroup[2]
	container := mock.InitConsensusCore()
	container.SetSlotManager(args.SlotManager)
	container.SetValidatorGroupSelector(&cMock.NodesCoordinatorMock{
		ComputeValidatorsGroupCalled: func(_ []byte, slotIndex uint64, _ uint32) ([]sharding.Validator, error) {
			assert.Equal(t, uint64(1), slotIndex)
			leader, _ := sharding.NewValidator([]byte("owner"), []byte(newLeader), 1, 0)
			member, _ := sharding.NewValidator([]byte("owner"), []byte(oldLeader), 1, 1)
			return []sharding.Validator{leader, member}, nil
		},
	})
	startSlot, err := slot.NewSubslot(-1, bls.SrStartSlot, bls.SrBlock, 0, int64(slotTimeDuration), "(START_SLOT)",
		args.ConsensusState, make(chan bool, 1), wrk.ExecuteStoredMessages, container, chainID, currentPid)
	require.NoError(t, err)
	_, err = bls.NewSubslotStartSlot(startSlot, func(int) {}, slot.MaxThresholdPercent,
		wrk.ExecuteStoredMessages, wrk.ResetConsensusMessages)
	require.NoError(t, err)

	require.True(t, startSlot.Job())
	require.NoError(t, processLeaderTestMessage(t, wrk, leaderTestHeaderMessage(t, newLeader, 1, 1)))
	require.Eventually(t, func() bool { return wrk.NumReceivedMessages(bls.MtBlockHeader) == 1 }, time.Second, time.Millisecond)
	assert.Empty(t, received)

	require.True(t, startSlot.Check())
	select {
	case cnsMsg := <-received:
		assert.Equal(t, newLeader, string(cnsMsg.PubKey))
	case <-time.After(5 * time.Second):
		t.Fatal("the header kept before the group change was not processed")
	}
	assert.Zero(t, counters.honesty.Load())

	err = processLeaderTestMessage(t, wrk, leaderTestHeaderMessage(t, oldLeader, 1, 1))
	require.ErrorIs(t, err, slot.ErrNodeIsNotLeader)
}
