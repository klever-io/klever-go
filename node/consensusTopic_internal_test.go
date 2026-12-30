package node

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klever-io/klever-go/common"
	commonMock "github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/network/p2p"
	"github.com/klever-io/klever-go/network/p2p/libp2p"
	p2pMock "github.com/klever-io/klever-go/network/p2p/mock"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/peer"
	mocknet "github.com/libp2p/go-libp2p/p2p/net/mock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// topicCreatedMessenger runs a hook between the creation of a topic and the registration that follows
type topicCreatedMessenger struct {
	p2p.Messenger
	onCreated func()
}

func (m *topicCreatedMessenger) CreateTopic(name string, createChannelForTopic bool) error {
	err := m.Messenger.CreateTopic(name, createChannelForTopic)
	if err == nil {
		m.onCreated()
	}

	return err
}

// joinConsensusTopic joins with a bare pubsub instance, which publishes and accepts any bytes
func joinConsensusTopic(t *testing.T, netw mocknet.Mocknet, onMessage func(from peer.ID)) (peer.ID, *pubsub.Topic) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h, err := netw.GenPeer()
	require.NoError(t, err)
	ps, err := pubsub.NewGossipSub(ctx, h, pubsub.WithMessageSignaturePolicy(0))
	require.NoError(t, err)
	topic, err := ps.Join(common.ConsensusTopic)
	require.NoError(t, err)
	sub, err := topic.Subscribe()
	require.NoError(t, err)
	go func() {
		for {
			msg, errNext := sub.Next(ctx)
			if errNext != nil {
				return
			}
			onMessage(msg.GetFrom())
		}
	}()

	return h.ID(), topic
}

// KLC-2967: on node start the consensus topic is subscribed before its processor is registered. In
// between, the node must not forward what it cannot validate.
func TestNode_CreateConsensusTopicShouldNotForwardBeforeTheProcessorIsRegistered(t *testing.T) {
	t.Parallel()

	const timeout = 10 * time.Second
	const tick = 50 * time.Millisecond
	malformed := []byte{0xff, 0xff, 0xff}

	netw := mocknet.New()
	mes, err := libp2p.NewMockMessenger(libp2p.ArgsNetworkMessenger{
		Marshalizer:   &commonMock.ProtoMarshalizerMock{},
		ListenAddress: libp2p.ListenLocalhostAddrWithIp4AndTcp,
		P2pConfig: config.P2PConfig{
			Node:     config.NodeConfig{Port: "0"},
			Sharding: config.ShardingConfig{Type: p2p.NilListSharder},
		},
		SyncTimer: &libp2p.LocalSyncTimer{},
	}, netw)
	require.NoError(t, err)
	t.Cleanup(func() { _ = mes.Close() })

	var senderBanned atomic.Bool
	var fromNode, fromSender atomic.Int32
	senderID, senderTopic := joinConsensusTopic(t, netw, func(peer.ID) {})
	receiverID, _ := joinConsensusTopic(t, netw, func(from peer.ID) {
		switch from {
		case peer.ID(mes.ID()):
			fromNode.Add(1)
		case senderID:
			fromSender.Add(1)
		}
	})
	require.NoError(t, mes.SetPeerDenialEvaluator(&p2pMock.PeerDenialEvaluatorStub{
		UpsertPeerIDCalled: func(pid core.PeerID, _ time.Duration) error {
			if peer.ID(pid) == senderID {
				senderBanned.Store(true)
			}
			return nil
		},
		IsDeniedCalled: func(core.PeerID) bool { return false },
	}))
	// sender and receiver only reach each other through the node
	for _, pid := range []peer.ID{senderID, receiverID} {
		_, err = netw.LinkPeers(pid, peer.ID(mes.ID()))
		require.NoError(t, err)
		_, err = netw.ConnectPeers(pid, peer.ID(mes.ID()))
		require.NoError(t, err)
	}

	created := false
	n := &Node{messenger: &topicCreatedMessenger{Messenger: mes, onCreated: func() {
		created = true
		require.Eventually(t, func() bool {
			mes.Broadcast(common.ConsensusTopic, []byte("own"))
			return fromNode.Load() > 0 && len(senderTopic.ListPeers()) > 0
		}, timeout, tick, "the node is not connected on the topic")

		for i := 0; i < 5; i++ {
			require.NoError(t, senderTopic.Publish(context.Background(), malformed))
			time.Sleep(tick)
		}
		assert.Zero(t, fromSender.Load(), "the node forwarded an unvalidated message")
		assert.False(t, senderBanned.Load())
	}}}
	require.NoError(t, n.createConsensusTopic(&p2pMock.MessageProcessorStub{}))
	require.True(t, created)
	require.True(t, mes.HasTopicValidator(common.ConsensusTopic))

	// the ban proves that the sender was reaching the node
	require.Eventually(t, func() bool {
		assert.NoError(t, senderTopic.Publish(context.Background(), malformed))
		return senderBanned.Load()
	}, timeout, tick)
	assert.Zero(t, fromSender.Load())
}
