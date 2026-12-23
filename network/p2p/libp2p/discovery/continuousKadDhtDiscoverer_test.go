package discovery_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klever-io/klever-go/network/p2p"
	"github.com/klever-io/klever-go/network/p2p/libp2p/discovery"
	"github.com/klever-io/klever-go/network/p2p/mock"
	"github.com/klever-io/klever-go/tools/check"
	"github.com/libp2p/go-libp2p/core/event"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/peerstore"
	"github.com/libp2p/go-libp2p/p2p/host/peerstore/pstoremem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var timeoutWaitResponses = 2 * time.Second

func createTestArgument() discovery.ArgKadDht {
	return discovery.ArgKadDht{
		Context:              context.Background(),
		Host:                 &mock.ConnectableHostStub{},
		KddSharder:           &mock.SharderStub{},
		PeersRefreshInterval: time.Second,
		ProtocolID:           "/klv/test/0.0.0",
		InitialPeersList:     []string{"peer1", "peer2"},
		BucketSize:           100,
		RoutingTableRefresh:  5 * time.Second,
	}
}

//------- NewContinuousKadDhtDiscoverer

func TestNewContinuousKadDhtDiscoverer_NilContextShouldErr(t *testing.T) {
	t.Parallel()

	arg := createTestArgument()
	arg.Context = nil

	kdd, err := discovery.NewContinuousKadDhtDiscoverer(arg)

	assert.True(t, check.IfNil(kdd))
	assert.True(t, errors.Is(err, p2p.ErrNilContext))
}

func TestNewContinuousKadDhtDiscoverer_NilHostShouldErr(t *testing.T) {
	t.Parallel()

	arg := createTestArgument()
	arg.Host = nil

	kdd, err := discovery.NewContinuousKadDhtDiscoverer(arg)

	assert.True(t, check.IfNil(kdd))
	assert.True(t, errors.Is(err, p2p.ErrNilHost))
}

func TestNewContinuousKadDhtDiscoverer_NilSharderShouldErr(t *testing.T) {
	t.Parallel()

	arg := createTestArgument()
	arg.KddSharder = nil

	kdd, err := discovery.NewContinuousKadDhtDiscoverer(arg)

	assert.True(t, check.IfNil(kdd))
	assert.True(t, errors.Is(err, p2p.ErrNilSharder))
}

func TestNewContinuousKadDhtDiscoverer_WrongSharderShouldErr(t *testing.T) {
	t.Parallel()

	arg := createTestArgument()
	arg.KddSharder = &mock.CommonSharder{}

	kdd, err := discovery.NewContinuousKadDhtDiscoverer(arg)

	assert.True(t, check.IfNil(kdd))
	assert.True(t, errors.Is(err, p2p.ErrWrongTypeAssertion))
}

func TestNewContinuousKadDhtDiscoverer_InvalidPeersRefreshIntervalShouldErr(t *testing.T) {
	t.Parallel()

	arg := createTestArgument()
	arg.PeersRefreshInterval = time.Second - time.Microsecond

	kdd, err := discovery.NewContinuousKadDhtDiscoverer(arg)

	assert.Nil(t, kdd)
	assert.True(t, errors.Is(err, p2p.ErrInvalidValue))
}

func TestNewContinuousKadDhtDiscoverer_InvalidRoutingTableRefreshIntervalShouldErr(t *testing.T) {
	t.Parallel()

	arg := createTestArgument()
	arg.RoutingTableRefresh = time.Second - time.Microsecond

	kdd, err := discovery.NewContinuousKadDhtDiscoverer(arg)

	assert.Nil(t, kdd)
	assert.True(t, errors.Is(err, p2p.ErrInvalidValue))
}

func TestNewContinuousKadDhtDiscoverer_ShouldWork(t *testing.T) {
	t.Parallel()

	arg := createTestArgument()

	kdd, err := discovery.NewContinuousKadDhtDiscoverer(arg)

	assert.False(t, check.IfNil(kdd))
	assert.Nil(t, err)
}

func TestNewContinuousKadDhtDiscoverer_EmptyInitialPeersShouldWork(t *testing.T) {
	t.Parallel()

	arg := createTestArgument()
	arg.InitialPeersList = nil

	kdd, err := discovery.NewContinuousKadDhtDiscoverer(arg)

	assert.False(t, check.IfNil(kdd))
	assert.Nil(t, err)
}

//------- Bootstrap

func TestContinuousKadDhtDiscoverer_BootstrapCalledOnceShouldWork(t *testing.T) {
	t.Parallel()

	arg := createTestArgument()
	ckdd, _ := discovery.NewContinuousKadDhtDiscoverer(arg)

	err := ckdd.Bootstrap()

	assert.Nil(t, err)
	time.Sleep(arg.PeersRefreshInterval * 2)
}

func TestContinuousKadDhtDiscoverer_BootstrapCalledTwiceShouldErr(t *testing.T) {
	t.Parallel()

	arg := createTestArgument()
	ckdd, _ := discovery.NewContinuousKadDhtDiscoverer(arg)

	_ = ckdd.Bootstrap()
	err := ckdd.Bootstrap()

	assert.Equal(t, p2p.ErrPeerDiscoveryProcessAlreadyStarted, err)
}

//------- redial seeders while there are no peers

type recordedDial struct {
	address          string
	timeout          time.Duration // 0 = the dial has no deadline
	skipsDialBackoff bool
}

// bootstrapAndRecordDials bootstraps a discoverer on a host with the given connected peers. The first
// dial succeeds, so the bootstrapping loop starts; the following ones, made by the loop, return redialErr.
func bootstrapAndRecordDials(
	t *testing.T,
	connectedPeers []peer.ID,
	initialPeersList []string,
	redialErr error,
) <-chan recordedDial {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	peerStore, err := pstoremem.NewPeerstore()
	require.NoError(t, err)
	t.Cleanup(func() { _ = peerStore.Close() })

	dials := make(chan recordedDial, 100)
	numDials := int32(0)
	arg := createTestArgument()
	arg.Context = ctx
	arg.InitialPeersList = initialPeersList
	arg.Host = &mock.ConnectableHostStub{
		ConnectToPeerCalled: func(ctx context.Context, address string) error {
			dial := recordedDial{address: address}
			if deadline, ok := ctx.Deadline(); ok {
				dial.timeout = time.Until(deadline)
			}
			dial.skipsDialBackoff, _ = network.GetForceDirectDial(ctx)
			dials <- dial
			if atomic.AddInt32(&numDials, 1) == 1 {
				return nil
			}
			return redialErr
		},
		NetworkCalled: func() network.Network {
			return &mock.NetworkStub{
				PeersCall: func() []peer.ID { return connectedPeers },
			}
		},
		// the DHT looks the connected peers up here
		PeerstoreCalled: func() peerstore.Peerstore { return peerStore },
		EventBusCalled: func() event.Bus {
			return &mock.EventBusStub{
				SubscribeCalled: func(_ interface{}, _ ...event.SubscriptionOpt) (event.Subscription, error) {
					return &mock.EventSubscriptionStub{}, nil
				},
			}
		},
	}
	ckdd, err := discovery.NewContinuousKadDhtDiscoverer(arg)
	require.NoError(t, err)
	require.NoError(t, ckdd.Bootstrap())

	return dials
}

func TestContinuousKadDhtDiscoverer_NoPeersShouldRedialSeedersInTurn(t *testing.T) {
	t.Parallel()

	dials := bootstrapAndRecordDials(t, nil, []string{"peer1", "peer2"}, errors.New("did not connect"))

	// the first dial is the initial connection
	for i, expected := range []string{"peer1", "peer1", "peer2", "peer1"} {
		select {
		case dial := <-dials:
			assert.Equal(t, expected, dial.address)
			if i == 0 {
				continue
			}
			assert.True(t, dial.skipsDialBackoff, "a redial should skip libp2p's dial backoff")
			assert.Positive(t, dial.timeout, "a redial should have a deadline")
			assert.LessOrEqual(t, dial.timeout, time.Second, "a redial should end within PeersRefreshInterval")
		case <-time.After(timeoutWaitResponses):
			require.Fail(t, "timeout")
		}
	}
}

func TestContinuousKadDhtDiscoverer_NoPeersAfterSuccessfulRedialShouldTryNextSeeder(t *testing.T) {
	t.Parallel()

	// every dial succeeds, but the node still has no peers: the seeder dropped the connection
	dials := bootstrapAndRecordDials(t, nil, []string{"peer1", "peer2"}, nil)

	// the first dial is the initial connection
	for _, expected := range []string{"peer1", "peer1", "peer2", "peer1"} {
		select {
		case dial := <-dials:
			assert.Equal(t, expected, dial.address)
		case <-time.After(timeoutWaitResponses):
			require.Fail(t, "timeout")
		}
	}
}

func TestContinuousKadDhtDiscoverer_WithPeersShouldNotRedialSeeders(t *testing.T) {
	t.Parallel()

	dials := bootstrapAndRecordDials(t, []peer.ID{"connected"}, []string{"peer1", "peer2"}, nil)

	time.Sleep(2500 * time.Millisecond)
	assert.Len(t, dials, 1, "only the initial connection should have been dialed")
}

func TestContinuousKadDhtDiscoverer_NoPeersAndNoSeedersShouldNotDial(t *testing.T) {
	t.Parallel()

	dials := bootstrapAndRecordDials(t, nil, nil, nil)

	time.Sleep(2500 * time.Millisecond)
	assert.Empty(t, dials)
}

//------- connectToOnePeerFromInitialPeersList

func TestContinuousKadDhtDiscoverer_ConnectToOnePeerFromInitialPeersListNilListShouldRetWithChanFull(t *testing.T) {
	t.Parallel()

	arg := createTestArgument()
	ckdd, _ := discovery.NewContinuousKadDhtDiscoverer(arg)

	chanDone := ckdd.ConnectToOnePeerFromInitialPeersList(time.Second, nil)

	assert.Equal(t, 1, len(chanDone))
}

func TestContinuousKadDhtDiscoverer_ConnectToOnePeerFromInitialPeersListEmptyListShouldRetWithChanFull(t *testing.T) {
	t.Parallel()

	arg := createTestArgument()
	ckdd, _ := discovery.NewContinuousKadDhtDiscoverer(arg)

	chanDone := ckdd.ConnectToOnePeerFromInitialPeersList(time.Second, make([]string, 0))

	assert.Equal(t, 1, len(chanDone))
}

func TestContinuousKadDhtDiscoverer_ConnectToOnePeerFromInitialPeersOnePeerShouldTryToConnect(t *testing.T) {
	t.Parallel()

	arg := createTestArgument()
	peerID := "peer"
	wasConnectCalled := int32(0)

	arg.Host = &mock.ConnectableHostStub{
		ConnectToPeerCalled: func(ctx context.Context, address string) error {
			if peerID == address {
				atomic.AddInt32(&wasConnectCalled, 1)
			}

			return nil
		},
		EventBusCalled: func() event.Bus {
			return &mock.EventBusStub{
				SubscribeCalled: func(eventType interface{}, opts ...event.SubscriptionOpt) (event.Subscription, error) {
					return &mock.EventSubscriptionStub{}, nil
				},
			}
		},
	}
	ckdd, _ := discovery.NewContinuousKadDhtDiscoverer(arg)
	chanDone := ckdd.ConnectToOnePeerFromInitialPeersList(time.Second, []string{peerID})

	select {
	case <-chanDone:
		assert.Equal(t, int32(1), atomic.LoadInt32(&wasConnectCalled))
	case <-time.After(timeoutWaitResponses):
		assert.Fail(t, "timeout")
	}
}

func TestContinuousKadDhtDiscoverer_ConnectToOnePeerFromInitialPeersOnePeerShouldTryToConnectContinously(t *testing.T) {
	t.Parallel()

	arg := createTestArgument()
	peerID := "peer"
	wasConnectCalled := int32(0)

	errDidNotConnect := errors.New("did not connect")
	noOfTimesToRefuseConnection := 5
	arg.Host = &mock.ConnectableHostStub{
		ConnectToPeerCalled: func(ctx context.Context, address string) error {
			if peerID != address {
				assert.Fail(t, "should have tried to connect to the same ID")
			}

			atomic.AddInt32(&wasConnectCalled, 1)

			if atomic.LoadInt32(&wasConnectCalled) < int32(noOfTimesToRefuseConnection) {
				return errDidNotConnect
			}

			return nil
		},
		EventBusCalled: func() event.Bus {
			return &mock.EventBusStub{
				SubscribeCalled: func(eventType interface{}, opts ...event.SubscriptionOpt) (event.Subscription, error) {
					return &mock.EventSubscriptionStub{}, nil
				},
			}
		},
	}
	ckdd, _ := discovery.NewContinuousKadDhtDiscoverer(arg)

	chanDone := ckdd.ConnectToOnePeerFromInitialPeersList(time.Millisecond*10, []string{peerID})

	select {
	case <-chanDone:
		assert.Equal(t, int32(noOfTimesToRefuseConnection), atomic.LoadInt32(&wasConnectCalled))
	case <-time.After(timeoutWaitResponses):
		assert.Fail(t, "timeout")
	}
}

func TestContinuousKadDhtDiscoverer_ConnectToOnePeerFromInitialPeersTwoPeersShouldAlternate(t *testing.T) {
	t.Parallel()

	arg := createTestArgument()
	peerID1 := "peer1"
	peerID2 := "peer2"
	wasConnectCalled := int32(0)
	errDidNotConnect := errors.New("did not connect")
	noOfTimesToRefuseConnection := 5
	arg.Host = &mock.ConnectableHostStub{
		ConnectToPeerCalled: func(ctx context.Context, address string) error {
			connCalled := atomic.LoadInt32(&wasConnectCalled)

			atomic.AddInt32(&wasConnectCalled, 1)

			if connCalled >= int32(noOfTimesToRefuseConnection) {
				return nil
			}

			connCalled = connCalled % 2
			if connCalled == 0 {
				if peerID1 != address {
					assert.Fail(t, "should have tried to connect to "+peerID1)
				}
			}

			if connCalled == 1 {
				if peerID2 != address {
					assert.Fail(t, "should have tried to connect to "+peerID2)
				}
			}

			return errDidNotConnect
		},
		EventBusCalled: func() event.Bus {
			return &mock.EventBusStub{
				SubscribeCalled: func(eventType interface{}, opts ...event.SubscriptionOpt) (event.Subscription, error) {
					return &mock.EventSubscriptionStub{}, nil
				},
			}
		},
	}
	ckdd, _ := discovery.NewContinuousKadDhtDiscoverer(arg)

	chanDone := ckdd.ConnectToOnePeerFromInitialPeersList(time.Millisecond*10, []string{peerID1, peerID2})

	select {
	case <-chanDone:
	case <-time.After(timeoutWaitResponses):
		assert.Fail(t, "timeout")
	}
}

func TestContinuousKadDhtDiscoverer_Name(t *testing.T) {
	t.Parallel()

	arg := createTestArgument()
	kdd, _ := discovery.NewContinuousKadDhtDiscoverer(arg)

	assert.Equal(t, discovery.KadDhtName, kdd.Name())
}
