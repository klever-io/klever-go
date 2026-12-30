package libp2p_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/network/p2p"
	"github.com/klever-io/klever-go/network/p2p/libp2p"
	"github.com/klever-io/klever-go/network/p2p/mock"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
	pubsub_pb "github.com/libp2p/go-libp2p-pubsub/pb"
	"github.com/libp2p/go-libp2p/core/peer"
	mocknet "github.com/libp2p/go-libp2p/p2p/net/mock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const relayTestTopic = "test"
const relayTestTimeout = 10 * time.Second
const relayTestTick = 50 * time.Millisecond

// malformedEnvelope does not unmarshal into a TopicMessage
var malformedEnvelope = []byte{0xff, 0xff, 0xff}

// denialRecorder is a peer denial evaluator that records the bans and denies nobody
type denialRecorder struct {
	mut  sync.Mutex
	bans map[core.PeerID]time.Duration
}

func recordBans(t *testing.T, mes p2p.Messenger) *denialRecorder {
	dr := &denialRecorder{bans: make(map[core.PeerID]time.Duration)}
	require.NoError(t, mes.SetPeerDenialEvaluator(&mock.PeerDenialEvaluatorStub{
		UpsertPeerIDCalled: func(pid core.PeerID, duration time.Duration) error {
			dr.mut.Lock()
			defer dr.mut.Unlock()
			dr.bans[pid] = duration
			return nil
		},
		IsDeniedCalled: func(core.PeerID) bool { return false },
	}))

	return dr
}

func (dr *denialRecorder) isBanned(pid core.PeerID) bool {
	dr.mut.Lock()
	defer dr.mut.Unlock()
	_, found := dr.bans[pid]

	return found
}

func newRelayTestMessenger(t *testing.T, netw mocknet.Mocknet) p2p.Messenger {
	mes, err := libp2p.NewMockMessenger(createMockNetworkArgs(), netw)
	require.NoError(t, err)
	t.Cleanup(func() { _ = mes.Close() })

	return mes
}

// newRawPeer joins the topic with a bare pubsub instance: it publishes any bytes, and forwards any
// bytes, because it has no validator. A klever-go messenger can do neither.
func newRawPeer(t *testing.T, netw mocknet.Mocknet) (core.PeerID, *pubsub.Topic) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h, err := netw.GenPeer()
	require.NoError(t, err)
	ps, err := pubsub.NewGossipSub(ctx, h, pubsub.WithMessageSignaturePolicy(0))
	require.NoError(t, err)
	topic, err := ps.Join(relayTestTopic)
	require.NoError(t, err)
	sub, err := topic.Subscribe()
	require.NoError(t, err)
	go func() {
		for {
			if _, errNext := sub.Next(ctx); errNext != nil {
				return
			}
		}
	}()

	return core.PeerID(h.ID()), topic
}

func linkPeers(t *testing.T, netw mocknet.Mocknet, a core.PeerID, b core.PeerID) {
	_, err := netw.LinkPeers(peer.ID(a), peer.ID(b))
	require.NoError(t, err)
	_, err = netw.ConnectPeers(peer.ID(a), peer.ID(b))
	require.NoError(t, err)
}

func TestNetworkMessenger_MalformedGossipShouldNotBlacklistAValidatorlessRelay(t *testing.T) {
	t.Parallel()

	netw := mocknet.New()
	attackerID, attackerTopic := newRawPeer(t, netw)
	relayID, relayTopic := newRawPeer(t, netw)
	victim := newRelayTestMessenger(t, netw)
	bans := recordBans(t, victim)
	require.NoError(t, victim.CreateTopic(relayTestTopic, false))
	require.NoError(t, victim.RegisterMessageProcessor(relayTestTopic, &mock.MessageProcessorStub{}))
	linkPeers(t, netw, attackerID, relayID)
	linkPeers(t, netw, relayID, victim.ID())

	// wait for the subscriptions, so the one message below travels the whole path
	require.Eventually(t, func() bool {
		return len(attackerTopic.ListPeers()) == 1 && len(relayTopic.ListPeers()) == 2
	}, relayTestTimeout, relayTestTick)

	published := 0
	require.Eventually(t, func() bool {
		// fewer than the escalation limit: the mesh may still be forming for the first ones
		if published < libp2p.MaxInvalidDeliveries-1 {
			published++
			assert.NoError(t, attackerTopic.Publish(context.Background(), malformedEnvelope))
		}
		return bans.isBanned(attackerID)
	}, relayTestTimeout, 500*time.Millisecond)
	assert.False(t, bans.isBanned(relayID), "a relay is not the author of what it forwards")
}

func TestNetworkMessenger_RelayWithProcessorShouldRejectMalformedGossip(t *testing.T) {
	t.Parallel()

	netw := mocknet.New()
	attackerID, attackerTopic := newRawPeer(t, netw)
	relay := newRelayTestMessenger(t, netw)
	victim := newRelayTestMessenger(t, netw)
	relayBans := recordBans(t, relay)
	victimBans := recordBans(t, victim)
	var delivered atomic.Int32
	for _, mes := range []p2p.Messenger{relay, victim} {
		require.NoError(t, mes.CreateTopic(relayTestTopic, false))
	}
	require.NoError(t, relay.RegisterMessageProcessor(relayTestTopic, &mock.MessageProcessorStub{}))
	require.NoError(t, victim.RegisterMessageProcessor(relayTestTopic, &mock.MessageProcessorStub{
		ProcessMessageCalled: func(p2p.MessageP2P, core.PeerID) error {
			delivered.Add(1)
			return nil
		},
	}))
	linkPeers(t, netw, attackerID, relay.ID())
	linkPeers(t, netw, relay.ID(), victim.ID())

	require.Eventually(t, func() bool {
		assert.NoError(t, attackerTopic.Publish(context.Background(), malformedEnvelope))
		return relayBans.isBanned(attackerID)
	}, relayTestTimeout, relayTestTick)
	// a valid message published afterwards proves the relay to victim path was open
	require.Eventually(t, func() bool {
		relay.Broadcast(relayTestTopic, []byte("valid"))
		return delivered.Load() > 0
	}, relayTestTimeout, relayTestTick)

	assert.False(t, victimBans.isBanned(relay.ID()))
	assert.False(t, victimBans.isBanned(attackerID), "the malformed message must stop at the relay")
}

// A topic stays guarded whatever happens to its processor: before the first registration, after an
// unregistration and after a rejoin nothing is forwarded and nobody is blamed.
func TestNetworkMessenger_TopicWithoutProcessorShouldNotForward(t *testing.T) {
	t.Parallel()

	noProcessor := map[string]func(t *testing.T, mes p2p.Messenger){
		"never registered": func(t *testing.T, mes p2p.Messenger) {
			require.NoError(t, mes.CreateTopic(relayTestTopic, false))
		},
		"unregistered": func(t *testing.T, mes p2p.Messenger) {
			require.NoError(t, mes.CreateTopic(relayTestTopic, false))
			require.NoError(t, mes.RegisterMessageProcessor(relayTestTopic, &mock.MessageProcessorStub{}))
			require.NoError(t, mes.UnregisterMessageProcessor(relayTestTopic))
		},
		"all unregistered": func(t *testing.T, mes p2p.Messenger) {
			require.NoError(t, mes.CreateTopic(relayTestTopic, false))
			require.NoError(t, mes.RegisterMessageProcessor(relayTestTopic, &mock.MessageProcessorStub{}))
			require.NoError(t, mes.UnregisterAllMessageProcessors())
		},
		"all unregistered and rejoined": func(t *testing.T, mes p2p.Messenger) {
			require.NoError(t, mes.CreateTopic(relayTestTopic, false))
			require.NoError(t, mes.RegisterMessageProcessor(relayTestTopic, &mock.MessageProcessorStub{}))
			require.NoError(t, mes.UnregisterAllMessageProcessors())
			require.NoError(t, mes.UnjoinAllTopics())
			require.NoError(t, mes.CreateTopic(relayTestTopic, false))
		},
	}

	for name, prepare := range noProcessor {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			netw := mocknet.New()
			senderID, senderTopic := newRawPeer(t, netw)
			relay := newRelayTestMessenger(t, netw)
			receiver := newRelayTestMessenger(t, netw)
			relayBans := recordBans(t, relay)
			receiverBans := recordBans(t, receiver)
			prepare(t, relay)
			require.False(t, relay.HasTopicValidator(relayTestTopic))

			var fromRelay atomic.Int32
			require.NoError(t, receiver.CreateTopic(relayTestTopic, false))
			require.NoError(t, receiver.RegisterMessageProcessor(relayTestTopic, &mock.MessageProcessorStub{
				ProcessMessageCalled: func(message p2p.MessageP2P, _ core.PeerID) error {
					if message.Peer() == relay.ID() {
						fromRelay.Add(1)
					}
					return nil
				},
			}))
			linkPeers(t, netw, senderID, relay.ID())
			linkPeers(t, netw, relay.ID(), receiver.ID())

			// the relay's own messages go out without a processor, and prove that path is open
			require.Eventually(t, func() bool {
				relay.Broadcast(relayTestTopic, []byte("own"))
				return fromRelay.Load() > 0
			}, relayTestTimeout, relayTestTick)

			for i := 0; i < 5; i++ {
				require.NoError(t, senderTopic.Publish(context.Background(), malformedEnvelope))
				time.Sleep(relayTestTick)
			}
			assert.False(t, relayBans.isBanned(senderID))
			assert.False(t, receiverBans.isBanned(senderID), "the relay forwarded an unvalidated message")

			// registering takes effect at once and proves the sender was reaching the relay
			require.NoError(t, relay.RegisterMessageProcessor(relayTestTopic, &mock.MessageProcessorStub{}))
			require.Eventually(t, func() bool {
				assert.NoError(t, senderTopic.Publish(context.Background(), malformedEnvelope))
				return relayBans.isBanned(senderID)
			}, relayTestTimeout, relayTestTick)
			assert.False(t, receiverBans.isBanned(senderID))
		})
	}
}

func TestNetworkMessenger_RepeatedMalformedDeliveriesShouldBlacklistTheDeliverer(t *testing.T) {
	t.Parallel()

	mes, err := libp2p.NewMockMessenger(createMockNetworkArgs(), mocknet.New())
	require.NoError(t, err)
	defer func() { _ = mes.Close() }()
	bans := recordBans(t, mes)
	callback := mes.PubsubCallback(&mock.MessageProcessorStub{}, relayTestTopic)
	topic := relayTestTopic
	deliver := func(originator string, deliverer string) {
		assert.False(t, callback(context.Background(), peer.ID(deliverer), &pubsub.Message{
			Message: &pubsub_pb.Message{From: []byte(originator), Data: malformedEnvelope, Topic: &topic},
		}))
	}

	for i := 1; i < libp2p.MaxInvalidDeliveries; i++ {
		deliver("originator", "relay")
	}
	assert.True(t, bans.isBanned("originator"))
	assert.False(t, bans.isBanned("relay"))
	deliver("originator", "relay")
	assert.True(t, bans.isBanned("relay"))
	assert.Equal(t, core.WrongP2PMessageBlacklistDuration, bans.bans["relay"])

	// a peer that delivers its own malformed message gets no allowance
	deliver("author", "author")
	assert.True(t, bans.isBanned("author"))
}

// Publishing runs the topic validator while pubsub holds the topic's lock, and closing the topic waits
// for that lock, so the validator must not need a lock that UnjoinAllTopics holds.
func TestNetworkMessenger_UnjoinAllTopicsWhilePublishingShouldNotDeadlock(t *testing.T) {
	t.Parallel()

	mes := newRelayTestMessenger(t, mocknet.New())
	stop := make(chan struct{})
	var publishers sync.WaitGroup
	for i := 0; i < 4; i++ {
		publishers.Add(1)
		go func() {
			defer publishers.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_ = mes.BroadcastOnChannelBlocking(relayTestTopic, relayTestTopic, []byte("data"))
				}
			}
		}()
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 2000; i++ {
			_ = mes.CreateTopic(relayTestTopic, false)
			_ = mes.RegisterMessageProcessor(relayTestTopic, &mock.MessageProcessorStub{})
			time.Sleep(100 * time.Microsecond)
			_ = mes.UnregisterAllMessageProcessors()
			_ = mes.UnjoinAllTopics()
		}
	}()

	select {
	case <-done:
	case <-time.After(30 * time.Second):
		// the cleanup would block on the same locks
		panic("deadlock between publishing and unjoining the topics")
	}
	close(stop)
	publishers.Wait()
}
