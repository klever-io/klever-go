package libp2p_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	commonMock "github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/network/p2p"
	"github.com/klever-io/klever-go/network/p2p/data"
	"github.com/klever-io/klever-go/network/p2p/libp2p"
	"github.com/klever-io/klever-go/network/p2p/libp2p/p2pkey"
	"github.com/klever-io/klever-go/network/p2p/message"
	"github.com/klever-io/klever-go/network/p2p/mock"
	"github.com/klever-io/klever-go/tools/check"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
	pubsub_pb "github.com/libp2p/go-libp2p-pubsub/pb"
	"github.com/libp2p/go-libp2p/core/connmgr"
	libp2pCrypto "github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/peerstore"
	p2pConnMgr "github.com/libp2p/go-libp2p/p2p/net/connmgr"
	mocknet "github.com/libp2p/go-libp2p/p2p/net/mock"
	rate "github.com/libp2p/go-libp2p/x/rate"
	"github.com/multiformats/go-multiaddr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var timeoutWaitResponses = time.Second * 2

func waitDoneWithTimeout(t *testing.T, chanDone chan bool, timeout time.Duration) {
	select {
	case <-chanDone:
		return
	case <-time.After(timeout):
		assert.Fail(t, "timeout reached")
	}
}

func prepareMessengerForMatchDataReceive(mes p2p.Messenger, matchData []byte, wg *sync.WaitGroup) {
	_ = mes.CreateTopic("test", false)

	_ = mes.RegisterMessageProcessor("test",
		&mock.MessageProcessorStub{
			ProcessMessageCalled: func(message p2p.MessageP2P, _ core.PeerID) error {
				if bytes.Equal(matchData, message.Data()) {
					fmt.Printf("%s got the message\n", mes.ID().Pretty())
					wg.Done()
				}

				return nil
			},
		})
}

func getConnectableAddress(mes p2p.Messenger) string {
	for _, addr := range mes.Addresses() {
		if strings.Contains(addr, "circuit") || strings.Contains(addr, "169.254") {
			continue
		}

		return addr
	}

	return ""
}

func createMockNetworkArgs() libp2p.ArgsNetworkMessenger {
	return libp2p.ArgsNetworkMessenger{
		Marshalizer:   &commonMock.ProtoMarshalizerMock{},
		ListenAddress: libp2p.ListenLocalhostAddrWithIp4AndTcp,
		P2pConfig: config.P2PConfig{
			Node: config.NodeConfig{
				Port: "0",
			},
			KadDhtPeerDiscovery: config.KadDhtPeerDiscoveryConfig{
				Enabled: false,
			},
			Sharding: config.ShardingConfig{
				Type: p2p.NilListSharder,
			},
		},
		SyncTimer:     &libp2p.LocalSyncTimer{},
		P2pPrivateKey: createP2pPrivateKey(),
	}
}

func createP2pPrivateKey() libp2pCrypto.PrivKey {
	sk, err := p2pkey.Generate()
	if err != nil {
		panic(err)
	}

	return sk
}

func createMockNetworkOf2() (mocknet.Mocknet, p2p.Messenger, p2p.Messenger) {
	netw := mocknet.New()

	mes1, _ := libp2p.NewMockMessenger(createMockNetworkArgs(), netw)
	mes2, _ := libp2p.NewMockMessenger(createMockNetworkArgs(), netw)

	_ = netw.LinkAll()

	return netw, mes1, mes2
}

func createMockMessenger() p2p.Messenger {
	netw := mocknet.New()

	mes, _ := libp2p.NewMockMessenger(createMockNetworkArgs(), netw)

	return mes
}

func containsPeerID(list []core.PeerID, searchFor core.PeerID) bool {
	for _, pid := range list {
		if bytes.Equal(pid.Bytes(), searchFor.Bytes()) {
			return true
		}
	}
	return false
}

//------- NewMemoryLibp2pMessenger

func TestNewMemoryLibp2pMessenger_NilMockNetShouldErr(t *testing.T) {
	args := createMockNetworkArgs()
	mes, err := libp2p.NewMockMessenger(args, nil)

	assert.Nil(t, mes)
	assert.Equal(t, p2p.ErrNilMockNet, err)
}

func TestNewMemoryLibp2pMessenger_OkValsWithoutDiscoveryShouldWork(t *testing.T) {
	netw := mocknet.New()

	mes, err := libp2p.NewMockMessenger(createMockNetworkArgs(), netw)

	assert.Nil(t, err)
	assert.False(t, check.IfNil(mes))

	_ = mes.Close()
}

//------- NewNetworkMessenger

func TestNewNetworkMessenger_NilMessengerShouldErr(t *testing.T) {
	arg := createMockNetworkArgs()
	arg.Marshalizer = nil
	mes, err := libp2p.NewNetworkMessenger(arg)

	assert.True(t, check.IfNil(mes))
	assert.True(t, errors.Is(err, p2p.ErrNilMarshalizer))
}

func TestNewNetworkMessenger_NilSyncTimerShouldErr(t *testing.T) {
	arg := createMockNetworkArgs()
	arg.SyncTimer = nil
	mes, err := libp2p.NewNetworkMessenger(arg)

	assert.True(t, check.IfNil(mes))
	assert.True(t, errors.Is(err, p2p.ErrNilSyncTimer))
}

func TestNewNetworkMessenger_NilP2pPrivateKeyShouldErr(t *testing.T) {
	arg := createMockNetworkArgs()
	arg.P2pPrivateKey = nil
	mes, err := libp2p.NewNetworkMessenger(arg)

	assert.True(t, check.IfNil(mes))
	assert.True(t, errors.Is(err, p2p.ErrNilP2pPrivateKey))
}

func TestNewNetworkMessenger_TypedNilP2pPrivateKeyShouldErr(t *testing.T) {
	arg := createMockNetworkArgs()
	var typedNil *libp2pCrypto.Secp256k1PrivateKey
	arg.P2pPrivateKey = typedNil
	mes, err := libp2p.NewNetworkMessenger(arg)

	assert.True(t, check.IfNil(mes))
	assert.True(t, errors.Is(err, p2p.ErrNilP2pPrivateKey))
}

func TestNewNetworkMessenger_UsesProvidedP2pPrivateKey(t *testing.T) {
	arg := createMockNetworkArgs()
	mes, err := libp2p.NewNetworkMessenger(arg)
	require.Nil(t, err)
	defer func() {
		_ = mes.Close()
	}()

	expectedID, err := peer.IDFromPrivateKey(arg.P2pPrivateKey)
	require.Nil(t, err)
	assert.Equal(t, core.PeerID(expectedID), mes.ID())
}

func TestNewNetworkMessenger_WithDeactivatedKadDiscovererShouldWork(t *testing.T) {
	arg := createMockNetworkArgs()
	mes, err := libp2p.NewNetworkMessenger(arg)

	assert.NotNil(t, mes)
	assert.Nil(t, err)

	_ = mes.Close()
}

func TestNewNetworkMessenger_WithKadDiscovererListsSharderInvalidTargetConnShouldErr(t *testing.T) {
	arg := createMockNetworkArgs()
	arg.P2pConfig.KadDhtPeerDiscovery = config.KadDhtPeerDiscoveryConfig{
		Enabled:                          true,
		RefreshIntervalInSec:             10,
		ProtocolID:                       "/klv/kad/1.0.0",
		InitialPeerList:                  nil,
		BucketSize:                       100,
		RoutingTableRefreshIntervalInSec: 10,
	}
	arg.P2pConfig.Sharding.Type = p2p.ListsSharder
	mes, err := libp2p.NewNetworkMessenger(arg)

	assert.True(t, check.IfNil(mes))
	assert.True(t, errors.Is(err, p2p.ErrInvalidValue))
}

func TestNewNetworkMessenger_WithKadDiscovererListSharderShouldWork(t *testing.T) {
	arg := createMockNetworkArgs()
	arg.P2pConfig.KadDhtPeerDiscovery = config.KadDhtPeerDiscoveryConfig{
		Enabled:                          true,
		RefreshIntervalInSec:             10,
		ProtocolID:                       "/klv/kad/1.0.0",
		InitialPeerList:                  nil,
		BucketSize:                       100,
		RoutingTableRefreshIntervalInSec: 10,
	}
	arg.P2pConfig.Sharding = config.ShardingConfig{
		Type:            p2p.NilListSharder,
		TargetPeerCount: 10,
	}
	mes, err := libp2p.NewNetworkMessenger(arg)

	assert.False(t, check.IfNil(mes))
	assert.Nil(t, err)

	_ = mes.Close()
}

// shardingConfig returns a valid sharding section for the given sharder type, small enough for
// tests that only care about which connection manager the messenger picks.
func shardingConfig(sharderType string) config.ShardingConfig {
	return config.ShardingConfig{
		Type:                    sharderType,
		TargetPeerCount:         10,
		MaxIntraShardValidators: 2,
		MaxCrossShardValidators: 2,
		MaxIntraShardObservers:  2,
		MaxCrossShardObservers:  2,
	}
}

var allSharderTypes = []string{p2p.NilListSharder, p2p.ListsSharder, p2p.OneListSharder}

func TestNewNetworkMessenger_SeedNodeUsesNullConnMgr(t *testing.T) {
	// Seeds run the no-op connection manager whatever sharder they are configured with.
	for _, sharderType := range allSharderTypes {
		t.Run(sharderType, func(t *testing.T) {
			arg := createMockNetworkArgs()
			arg.IsSeedNode = true
			arg.P2pConfig.Sharding = shardingConfig(sharderType)

			mes, err := libp2p.NewNetworkMessenger(arg)
			require.NoError(t, err)
			require.False(t, check.IfNil(mes))
			defer func() { _ = mes.Close() }()

			_, isNull := mes.Host().ConnManager().(connmgr.NullConnMgr)
			assert.True(t, isNull, "seed node should use NullConnMgr to avoid trimming the peers it serves")
		})
	}
}

func TestNewNetworkMessenger_ConnectionManagerValidationSkippedForSeeds(t *testing.T) {
	invalid := config.ConnectionManagerConfig{LowWater: 300, HighWater: 300}

	t.Run("seed ignores p2p.connectionManager", func(t *testing.T) {
		arg := createMockNetworkArgs()
		arg.IsSeedNode = true
		arg.P2pConfig.ConnectionManager = invalid

		mes, err := libp2p.NewNetworkMessenger(arg)
		require.NoError(t, err)
		defer func() { _ = mes.Close() }()
	})
	t.Run("regular node still rejects it", func(t *testing.T) {
		arg := createMockNetworkArgs()
		arg.P2pConfig.ConnectionManager = invalid

		mes, err := libp2p.NewNetworkMessenger(arg)
		require.Error(t, err)
		require.True(t, check.IfNil(mes))
	})
}

func TestNewNetworkMessenger_RegularNodeUsesBasicConnMgrWithDefaults(t *testing.T) {
	// Every regular node, NilListSharder included, runs a BasicConnMgr with klever-go's watermarks
	// (not libp2p's 160/192), so idle unknown peers cannot hold the inbound ResourceManager slots.
	for _, sharderType := range allSharderTypes {
		t.Run(sharderType, func(t *testing.T) {
			arg := createMockNetworkArgs() // IsSeedNode defaults to false
			arg.P2pConfig.Sharding = shardingConfig(sharderType)

			mes, err := libp2p.NewNetworkMessenger(arg)
			require.NoError(t, err)
			require.False(t, check.IfNil(mes))
			defer func() { _ = mes.Close() }()

			cm, isBasic := mes.Host().ConnManager().(*p2pConnMgr.BasicConnMgr)
			require.True(t, isBasic, "regular nodes must run a trimming BasicConnMgr, got %T", mes.Host().ConnManager())
			info := cm.GetInfo()
			assert.Equal(t, 100, info.LowWater)
			assert.Equal(t, 300, info.HighWater)
			assert.Equal(t, time.Minute, info.GracePeriod)
		})
	}
}

func TestNewNetworkMessenger_RegularNodeConnMgrUsesConfiguredWatermarks(t *testing.T) {
	arg := createMockNetworkArgs()
	arg.P2pConfig.ConnectionManager = config.ConnectionManagerConfig{
		LowWater:         40,
		HighWater:        50,
		GracePeriodInSec: 30,
	}

	mes, err := libp2p.NewNetworkMessenger(arg)
	require.NoError(t, err)
	defer func() { _ = mes.Close() }()

	cm, isBasic := mes.Host().ConnManager().(*p2pConnMgr.BasicConnMgr)
	require.True(t, isBasic)
	info := cm.GetInfo()
	assert.Equal(t, 40, info.LowWater)
	assert.Equal(t, 50, info.HighWater)
	assert.Equal(t, 30*time.Second, info.GracePeriod)
}

func TestNetworkMessenger_SetPeerShardResolverConcurrentWithReadsIsRaceFree(t *testing.T) {
	// SetPeerShardResolver is called once the node's components are up, while the peer protector
	// loop and GetConnectedPeersInfo read the resolver from other goroutines. This test only
	// catches a regression when run with -race; without it, the unsynchronized access passes.
	_, mes1, mes2 := createMockNetworkOf2()
	defer func() {
		_ = mes1.Close()
		_ = mes2.Close()
	}()

	resolver := &mock.PeerShardResolverStub{
		GetPeerInfoCalled: func(_ core.PeerID) core.P2PPeerInfo {
			return core.P2PPeerInfo{PeerType: core.ValidatorPeer}
		},
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			assert.NoError(t, mes1.SetPeerShardResolver(resolver))
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			_ = mes1.GetConnectedPeersInfo()
		}
	}()
	wg.Wait()
}

func TestNewNetworkMessenger_EmptyStrategyNeverProducesNullRM(t *testing.T) {
	// Empty Strategy → "scaled" 4096 MiB on regular nodes (in-code default, see
	// TestBuildResourceManager_InCodeDefault) and libp2p's auto-scaled default on seeds; never Null.
	// (The seed-binary policy of using "null" lives in config/seednode/config.yaml.)
	for _, isSeed := range []bool{false, true} {
		isSeed := isSeed
		t.Run(fmt.Sprintf("isSeedNode=%v", isSeed), func(t *testing.T) {
			arg := createMockNetworkArgs()
			arg.IsSeedNode = isSeed

			mes, err := libp2p.NewNetworkMessenger(arg)
			require.NoError(t, err)
			require.False(t, check.IfNil(mes))
			defer func() { _ = mes.Close() }()

			_, isNull := mes.Host().Network().ResourceManager().(*network.NullResourceManager)
			assert.False(t, isNull, "empty strategy must produce a bounded ResourceManager (not Null) regardless of IsSeedNode")
		})
	}
}

func TestNewNetworkMessenger_ResourceManagerStrategyNullProducesNullRM(t *testing.T) {
	arg := createMockNetworkArgs()
	arg.P2pConfig.ResourceManager.Strategy = config.ResourceManagerStrategyNull

	mes, err := libp2p.NewNetworkMessenger(arg)
	require.NoError(t, err)
	require.False(t, check.IfNil(mes))
	defer func() { _ = mes.Close() }()

	_, isNull := mes.Host().Network().ResourceManager().(*network.NullResourceManager)
	assert.True(t, isNull, "strategy=null should force NullResourceManager")
}

func TestNewNetworkMessenger_ResourceManagerStrategyLibp2pDefaultIsNotNull(t *testing.T) {
	arg := createMockNetworkArgs()
	arg.P2pConfig.ResourceManager.Strategy = config.ResourceManagerStrategyLibp2pDefault

	mes, err := libp2p.NewNetworkMessenger(arg)
	require.NoError(t, err)
	require.False(t, check.IfNil(mes))
	defer func() { _ = mes.Close() }()

	_, isNull := mes.Host().Network().ResourceManager().(*network.NullResourceManager)
	assert.False(t, isNull, "strategy=default should NOT use NullResourceManager")
}

func TestNewNetworkMessenger_ResourceManagerStrategyScaledBuildsCustomLimiter(t *testing.T) {
	arg := createMockNetworkArgs()
	arg.P2pConfig.ResourceManager.Strategy = config.ResourceManagerStrategyScaled
	arg.P2pConfig.ResourceManager.ScaledMemoryMiB = 16384

	mes, err := libp2p.NewNetworkMessenger(arg)
	require.NoError(t, err)
	require.False(t, check.IfNil(mes))
	defer func() { _ = mes.Close() }()

	rm := mes.Host().Network().ResourceManager()
	require.NotNil(t, rm)
	_, isNull := rm.(*network.NullResourceManager)
	assert.False(t, isNull, "strategy=scaled should produce a bounded ResourceManager, not the null one")
}

func TestNewNetworkMessenger_ResourceManagerStrategyScaledRejectsZeroMemory(t *testing.T) {
	arg := createMockNetworkArgs()
	arg.P2pConfig.ResourceManager.Strategy = config.ResourceManagerStrategyScaled
	arg.P2pConfig.ResourceManager.ScaledMemoryMiB = 0

	mes, err := libp2p.NewNetworkMessenger(arg)
	require.Error(t, err)
	require.True(t, check.IfNil(mes))
	assert.Contains(t, err.Error(), "scaledMemoryMiB")
}

func TestNewNetworkMessenger_ResourceManagerStrategyInvalidReturnsError(t *testing.T) {
	arg := createMockNetworkArgs()
	arg.P2pConfig.ResourceManager.Strategy = "garbage"

	mes, err := libp2p.NewNetworkMessenger(arg)
	require.Error(t, err)
	require.True(t, check.IfNil(mes))
	assert.Contains(t, err.Error(), "invalid p2p.resourceManager.strategy")
}

func TestNewNetworkMessenger_SubnetLimitsRequireScaledStrategy(t *testing.T) {
	arg := createMockNetworkArgs()
	arg.P2pConfig.ResourceManager.Strategy = config.ResourceManagerStrategyNull
	arg.P2pConfig.ResourceManager.MaxConnsPerIPv4 = 256

	mes, err := libp2p.NewNetworkMessenger(arg)
	require.Error(t, err)
	require.True(t, check.IfNil(mes))
	assert.Contains(t, err.Error(), "scaled")
}

func TestNewNetworkMessenger_ConnRateRequiresBothFields(t *testing.T) {
	arg := createMockNetworkArgs()
	arg.P2pConfig.ResourceManager.Strategy = config.ResourceManagerStrategyScaled
	arg.P2pConfig.ResourceManager.ScaledMemoryMiB = 16384
	arg.P2pConfig.ResourceManager.ConnRatePerSec = 4 // burst left at 0

	mes, err := libp2p.NewNetworkMessenger(arg)
	require.Error(t, err)
	require.True(t, check.IfNil(mes))
	assert.Contains(t, err.Error(), "together")
}

func TestNewNetworkMessenger_SubnetLimitsRejectNegative(t *testing.T) {
	arg := createMockNetworkArgs()
	arg.P2pConfig.ResourceManager.Strategy = config.ResourceManagerStrategyScaled
	arg.P2pConfig.ResourceManager.ScaledMemoryMiB = 16384
	arg.P2pConfig.ResourceManager.MaxConnsPerIPv4 = -1

	mes, err := libp2p.NewNetworkMessenger(arg)
	require.Error(t, err)
	require.True(t, check.IfNil(mes))
	assert.Contains(t, err.Error(), "non-negative")
}

func TestNewNetworkMessenger_DirectSendStreamCapsRejectNegative(t *testing.T) {
	arg := createMockNetworkArgs()
	arg.P2pConfig.DirectSend.MaxInboundStreamsTotal = -1

	mes, err := libp2p.NewNetworkMessenger(arg)
	require.Error(t, err)
	require.True(t, check.IfNil(mes))
	assert.Contains(t, err.Error(), "non-negative")
}

func TestBuildAddressFactory_EmptyBroadcastIPReturnsIdentity(t *testing.T) {
	factory, err := libp2p.BuildAddressFactory("", 1234)
	require.NoError(t, err)
	require.NotNil(t, factory)

	listen, _ := multiaddr.NewMultiaddr("/ip4/127.0.0.1/tcp/1234")
	got := factory([]multiaddr.Multiaddr{listen})
	require.Equal(t, []multiaddr.Multiaddr{listen}, got)
}

func TestBuildAddressFactory_ValidBroadcastIPAppendsExternalAddr(t *testing.T) {
	factory, err := libp2p.BuildAddressFactory("203.0.113.5", 4242)
	require.NoError(t, err)
	require.NotNil(t, factory)

	listen, _ := multiaddr.NewMultiaddr("/ip4/0.0.0.0/tcp/4242")
	got := factory([]multiaddr.Multiaddr{listen})
	require.Len(t, got, 2)
	assert.Equal(t, listen, got[0])
	assert.Equal(t, "/ip4/203.0.113.5/tcp/4242", got[1].String())
}

func TestBuildAddressFactory_InvalidBroadcastIPReturnsError(t *testing.T) {
	factory, err := libp2p.BuildAddressFactory("not-an-ip", 1234)
	require.Error(t, err)
	require.Nil(t, factory)
}

//------- Messenger functionality

func TestLibp2pMessenger_ConnectToPeerShouldCallUpgradedHost(t *testing.T) {
	netw := mocknet.New()

	mes, _ := libp2p.NewMockMessenger(createMockNetworkArgs(), netw)
	_ = mes.Close()

	wasCalled := false

	p := "peer"

	uhs := &mock.ConnectableHostStub{
		ConnectToPeerCalled: func(ctx context.Context, address string) error {
			if p == address {
				wasCalled = true
			}
			return nil
		},
	}

	mes.SetHost(uhs)
	_ = mes.ConnectToPeer(p)
	assert.True(t, wasCalled)
}

func TestLibp2pMessenger_IsConnectedShouldWork(t *testing.T) {
	_, mes1, mes2 := createMockNetworkOf2()

	adr2 := mes2.Addresses()[0]

	fmt.Printf("Connecting to %s...\n", adr2)

	_ = mes1.ConnectToPeer(adr2)

	assert.True(t, mes1.IsConnected(mes2.ID()))
	assert.True(t, mes2.IsConnected(mes1.ID()))

	_ = mes1.Close()
	_ = mes2.Close()
}

func TestLibp2pMessenger_CreateTopicOkValsShouldWork(t *testing.T) {
	mes := createMockMessenger()

	err := mes.CreateTopic("test", true)
	assert.Nil(t, err)

	_ = mes.Close()
}

func TestLibp2pMessenger_CreateTopicTwiceShouldNotErr(t *testing.T) {
	mes := createMockMessenger()

	_ = mes.CreateTopic("test", false)
	err := mes.CreateTopic("test", false)
	assert.Nil(t, err)

	_ = mes.Close()
}

func TestLibp2pMessenger_HasTopicIfHaveTopicShouldReturnTrue(t *testing.T) {
	mes := createMockMessenger()

	_ = mes.CreateTopic("test", false)

	assert.True(t, mes.HasTopic("test"))

	_ = mes.Close()
}

func TestLibp2pMessenger_HasTopicIfDoNotHaveTopicShouldReturnFalse(t *testing.T) {
	mes := createMockMessenger()

	_ = mes.CreateTopic("test", false)

	assert.False(t, mes.HasTopic("one topic"))

	_ = mes.Close()
}

func TestLibp2pMessenger_HasTopicValidatorDoNotHaveTopicShouldReturnFalse(t *testing.T) {
	mes := createMockMessenger()

	_ = mes.CreateTopic("test", false)

	assert.False(t, mes.HasTopicValidator("one topic"))

	_ = mes.Close()
}

func TestLibp2pMessenger_HasTopicValidatorHaveTopicDoNotHaveValidatorShouldReturnFalse(t *testing.T) {
	mes := createMockMessenger()

	_ = mes.CreateTopic("test", false)

	assert.False(t, mes.HasTopicValidator("test"))

	_ = mes.Close()
}

func TestLibp2pMessenger_HasTopicValidatorHaveTopicHaveValidatorShouldReturnTrue(t *testing.T) {
	mes := createMockMessenger()

	_ = mes.CreateTopic("test", false)
	_ = mes.RegisterMessageProcessor("test", &mock.MessageProcessorStub{})

	assert.True(t, mes.HasTopicValidator("test"))

	_ = mes.Close()
}

func TestLibp2pMessenger_RegisterTopicValidatorOnInexistentTopicShouldWork(t *testing.T) {
	mes := createMockMessenger()

	err := mes.RegisterMessageProcessor("test", &mock.MessageProcessorStub{})

	assert.Nil(t, err)

	_ = mes.Close()
}

func TestLibp2pMessenger_RegisterTopicValidatorWithNilHandlerShouldErr(t *testing.T) {
	mes := createMockMessenger()

	_ = mes.CreateTopic("test", false)

	err := mes.RegisterMessageProcessor("test", nil)

	assert.True(t, errors.Is(err, p2p.ErrNilValidator))

	_ = mes.Close()
}

func TestLibp2pMessenger_RegisterTopicValidatorOkValsShouldWork(t *testing.T) {
	mes := createMockMessenger()

	_ = mes.CreateTopic("test", false)

	err := mes.RegisterMessageProcessor("test", &mock.MessageProcessorStub{})

	assert.Nil(t, err)

	_ = mes.Close()
}

func TestLibp2pMessenger_RegisterTopicValidatorReregistrationShouldErr(t *testing.T) {
	mes := createMockMessenger()
	_ = mes.CreateTopic("test", false)
	//registration
	_ = mes.RegisterMessageProcessor("test", &mock.MessageProcessorStub{})
	//re-registration
	err := mes.RegisterMessageProcessor("test", &mock.MessageProcessorStub{})

	assert.True(t, errors.Is(err, p2p.ErrTopicValidatorOperationNotSupported))

	_ = mes.Close()
}

func TestLibp2pMessenger_UnegisterTopicValidatorOnANotRegisteredTopicShouldNotErr(t *testing.T) {
	mes := createMockMessenger()

	_ = mes.CreateTopic("test", false)
	err := mes.UnregisterMessageProcessor("test")

	assert.Nil(t, err)

	_ = mes.Close()
}

func TestLibp2pMessenger_UnregisterTopicValidatorShouldWork(t *testing.T) {
	mes := createMockMessenger()

	_ = mes.CreateTopic("test", false)

	//registration
	_ = mes.RegisterMessageProcessor("test", &mock.MessageProcessorStub{})

	//unregistration
	err := mes.UnregisterMessageProcessor("test")

	assert.Nil(t, err)

	_ = mes.Close()
}

func TestLibp2pMessenger_UnregisterAllTopicValidatorShouldWork(t *testing.T) {
	mes := createMockMessenger()
	_ = mes.CreateTopic("test", false)
	//registration
	_ = mes.CreateTopic("test1", false)
	_ = mes.RegisterMessageProcessor("test1", &mock.MessageProcessorStub{})
	_ = mes.CreateTopic("test2", false)
	_ = mes.RegisterMessageProcessor("test2", &mock.MessageProcessorStub{})
	//unregistration
	err := mes.UnregisterAllMessageProcessors()
	assert.Nil(t, err)
	err = mes.RegisterMessageProcessor("test1", &mock.MessageProcessorStub{})
	assert.Nil(t, err)
	err = mes.RegisterMessageProcessor("test2", &mock.MessageProcessorStub{})
	assert.Nil(t, err)
	_ = mes.Close()
}

func TestLibp2pMessenger_BroadcastDataLargeMessageShouldNotCallSend(t *testing.T) {
	msg := make([]byte, p2p.MaxSendBuffSize+1)
	mes, _ := libp2p.NewNetworkMessenger(createMockNetworkArgs())
	mes.SetLoadBalancer(&mock.ChannelLoadBalancerStub{
		GetChannelOrDefaultCalled: func(pipe string) chan *p2p.SendableData {
			assert.Fail(t, "should have not got to this line")

			return make(chan *p2p.SendableData, 1)
		},
		CollectOneElementFromChannelsCalled: func() *p2p.SendableData {
			return nil
		},
	})

	mes.Broadcast("topic", msg)

	_ = mes.Close()
}

func TestLibp2pMessenger_BroadcastDataBetween2PeersShouldWork(t *testing.T) {
	msg := []byte("test message")

	_, mes1, mes2 := createMockNetworkOf2()

	adr2 := mes2.Addresses()[0]

	fmt.Printf("Connecting to %s...\n", adr2)

	_ = mes1.ConnectToPeer(adr2)

	wg := &sync.WaitGroup{}
	chanDone := make(chan bool)
	wg.Add(2)

	go func() {
		wg.Wait()
		chanDone <- true
	}()

	prepareMessengerForMatchDataReceive(mes1, msg, wg)
	prepareMessengerForMatchDataReceive(mes2, msg, wg)

	fmt.Println("Delaying as to allow peers to announce themselves on the opened topic...")
	time.Sleep(time.Second)

	fmt.Printf("sending message from %s...\n", mes1.ID().Pretty())

	mes1.Broadcast("test", msg)

	waitDoneWithTimeout(t, chanDone, timeoutWaitResponses)

	_ = mes1.Close()
	_ = mes2.Close()
}

// The fast bootstrap quorum counts one vote per gossip author, so a production messenger must
// only deliver gossip signed by the key of the peer it names as its author.
func TestNetworkMessenger_GossipShouldBeSignedByItsAuthor(t *testing.T) {
	sender, err := libp2p.NewNetworkMessenger(createMockNetworkArgs())
	require.NoError(t, err)
	receiver, err := libp2p.NewNetworkMessenger(createMockNetworkArgs())
	require.NoError(t, err)
	defer func() {
		_ = sender.Close()
		_ = receiver.Close()
	}()

	require.NoError(t, sender.ConnectToPeer(getConnectableAddress(receiver)))
	require.NoError(t, sender.CreateTopic("test", false))
	require.NoError(t, receiver.CreateTopic("test", false))

	type delivery struct {
		message           p2p.MessageP2P
		fromConnectedPeer core.PeerID
	}
	chanDelivered := make(chan delivery, 1)
	err = receiver.RegisterMessageProcessor("test", &mock.MessageProcessorStub{
		ProcessMessageCalled: func(message p2p.MessageP2P, fromConnectedPeer core.PeerID) error {
			select {
			case chanDelivered <- delivery{message: message, fromConnectedPeer: fromConnectedPeer}:
			default:
			}
			return nil
		},
	})
	require.NoError(t, err)

	// resend until the topic subscriptions have propagated, instead of sleeping a fixed time
	timeout := time.After(timeoutWaitResponses)
	for {
		sender.Broadcast("test", []byte("signed gossip"))
		select {
		case delivered := <-chanDelivered:
			assert.NotEmpty(t, delivered.message.Signature(), "production gossip must be signed")
			assert.Equal(t, sender.ID(), delivered.message.Peer())
			assert.Equal(t, sender.ID(), delivered.fromConnectedPeer)
			return
		case <-timeout:
			require.Fail(t, "the gossip never reached the receiver")
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func TestLibp2pMessenger_BroadcastOnChannelBlockingShouldLimitNumberOfGoRoutines(t *testing.T) {
	if testing.Short() {
		t.Skip("this test does not perform well in TC with race detector on")
	}

	msg := []byte("test message")
	numBroadcasts := libp2p.BroadcastGoRoutines + 1

	ch := make(chan *p2p.SendableData)

	mes, _ := libp2p.NewNetworkMessenger(createMockNetworkArgs())
	mes.SetLoadBalancer(&mock.ChannelLoadBalancerStub{
		CollectOneElementFromChannelsCalled: func() *p2p.SendableData {
			return nil
		},
		GetChannelOrDefaultCalled: func(pipe string) chan *p2p.SendableData {
			return ch
		},
	})

	numErrors := uint32(0)

	wg := sync.WaitGroup{}
	wg.Add(numBroadcasts - libp2p.BroadcastGoRoutines)
	for i := 0; i < numBroadcasts; i++ {
		go func() {
			err := mes.BroadcastOnChannelBlocking("test", "test", msg)
			if err == p2p.ErrTooManyGoroutines {
				atomic.AddUint32(&numErrors, 1)
				wg.Done()
			}
		}()
	}

	wg.Wait()

	// cleanup stuck go routines that are trying to write on the ch channel
	for i := 0; i < libp2p.BroadcastGoRoutines; i++ {
		<-ch
	}

	assert.Equal(t, atomic.LoadUint32(&numErrors), uint32(numBroadcasts-libp2p.BroadcastGoRoutines))

	_ = mes.Close()
}

func TestLibp2pMessenger_BroadcastOnChannelBlockingReleasesSlotOnPanic(t *testing.T) {
	closed := make(chan *p2p.SendableData)
	close(closed)

	mes, _ := libp2p.NewNetworkMessenger(createMockNetworkArgs())
	mes.SetLoadBalancer(&mock.ChannelLoadBalancerStub{
		CollectOneElementFromChannelsCalled: func() *p2p.SendableData {
			return nil
		},
		GetChannelOrDefaultCalled: func(pipe string) chan *p2p.SendableData {
			return closed
		},
	})

	// Each send panics on the closed channel. A caller that recovers must not have spent a
	// throttler slot, or after BroadcastGoRoutines panics every broadcast is refused.
	for i := 0; i < libp2p.BroadcastGoRoutines+1; i++ {
		assert.Panics(t, func() {
			_ = mes.BroadcastOnChannelBlocking("test", "test", []byte("test message"))
		})
	}

	_ = mes.Close()
}

func TestLibp2pMessenger_BroadcastDataBetween2PeersWithLargeMsgShouldWork(t *testing.T) {
	msg := make([]byte, p2p.MaxSendBuffSize)

	_, mes1, mes2 := createMockNetworkOf2()

	adr2 := mes2.Addresses()[0]

	fmt.Printf("Connecting to %s...\n", adr2)

	_ = mes1.ConnectToPeer(adr2)

	wg := &sync.WaitGroup{}
	chanDone := make(chan bool)
	wg.Add(2)

	go func() {
		wg.Wait()
		chanDone <- true
	}()

	prepareMessengerForMatchDataReceive(mes1, msg, wg)
	prepareMessengerForMatchDataReceive(mes2, msg, wg)

	fmt.Println("Delaying as to allow peers to announce themselves on the opened topic...")
	time.Sleep(time.Second)

	fmt.Printf("sending message from %s...\n", mes1.ID().Pretty())

	mes1.Broadcast("test", msg)

	waitDoneWithTimeout(t, chanDone, timeoutWaitResponses)

	_ = mes1.Close()
	_ = mes2.Close()
}

func TestLibp2pMessenger_Peers(t *testing.T) {
	_, mes1, mes2 := createMockNetworkOf2()

	adr2 := mes2.Addresses()[0]

	fmt.Printf("Connecting to %s...\n", adr2)

	_ = mes1.ConnectToPeer(adr2)

	//should know both peers
	foundCurrent := false
	foundConnected := false

	for _, p := range mes1.Peers() {
		fmt.Println(p.Pretty())

		if p.Pretty() == mes1.ID().Pretty() {
			foundCurrent = true
		}
		if p.Pretty() == mes2.ID().Pretty() {
			foundConnected = true
		}
	}

	assert.True(t, foundCurrent && foundConnected)

	_ = mes1.Close()
	_ = mes2.Close()
}

func TestLibp2pMessenger_ConnectedPeers(t *testing.T) {
	netw, mes1, mes2 := createMockNetworkOf2()
	mes3, _ := libp2p.NewMockMessenger(createMockNetworkArgs(), netw)

	_ = netw.LinkAll()

	adr2 := mes2.Addresses()[0]

	fmt.Printf("Connecting to %s...\n", adr2)

	_ = mes1.ConnectToPeer(adr2)
	_ = mes3.ConnectToPeer(adr2)

	//connected peers:  1 ----- 2 ----- 3

	assert.Equal(t, []core.PeerID{mes2.ID()}, mes1.ConnectedPeers())
	assert.Equal(t, []core.PeerID{mes2.ID()}, mes3.ConnectedPeers())
	assert.Equal(t, 2, len(mes2.ConnectedPeers()))
	//no need to further test that mes2 is connected to mes1 and mes3 s this was tested in first 2 asserts

	_ = mes1.Close()
	_ = mes2.Close()
	_ = mes3.Close()
}

func TestLibp2pMessenger_ConnectedAddresses(t *testing.T) {
	netw, mes1, mes2 := createMockNetworkOf2()
	mes3, _ := libp2p.NewMockMessenger(createMockNetworkArgs(), netw)

	_ = netw.LinkAll()

	adr2 := mes2.Addresses()[0]

	fmt.Printf("Connecting to %s...\n", adr2)

	_ = mes1.ConnectToPeer(adr2)
	_ = mes3.ConnectToPeer(adr2)

	//connected peers:  1 ----- 2 ----- 3

	foundAddr1 := false
	foundAddr3 := false

	for _, addr := range mes2.ConnectedAddresses() {
		for _, addrMes1 := range mes1.Addresses() {
			if addr == addrMes1 {
				foundAddr1 = true
			}
		}

		for _, addrMes3 := range mes3.Addresses() {
			if addr == addrMes3 {
				foundAddr3 = true
			}
		}
	}

	assert.True(t, foundAddr1)
	assert.True(t, foundAddr3)
	assert.Equal(t, 2, len(mes2.ConnectedAddresses()))
	//no need to further test that mes2 is connected to mes1 and mes3 s this was tested in first 2 asserts

	_ = mes1.Close()
	_ = mes2.Close()
	_ = mes3.Close()
}

func TestLibp2pMessenger_PeerAddressConnectedPeerShouldWork(t *testing.T) {
	netw, mes1, mes2 := createMockNetworkOf2()
	mes3, _ := libp2p.NewMockMessenger(createMockNetworkArgs(), netw)

	_ = netw.LinkAll()

	adr2 := mes2.Addresses()[0]

	fmt.Printf("Connecting to %s...\n", adr2)

	_ = mes1.ConnectToPeer(adr2)
	_ = mes3.ConnectToPeer(adr2)

	//connected peers:  1 ----- 2 ----- 3

	defer func() {
		_ = mes1.Close()
		_ = mes2.Close()
		_ = mes3.Close()
	}()

	addressesRecov := mes2.PeerAddresses(mes1.ID())
	for _, addr := range mes1.Addresses() {
		for _, addrRecov := range addressesRecov {
			if strings.Contains(addr, addrRecov) {
				//address returned is valid, test is successful
				return
			}
		}
	}

	assert.Fail(t, "Returned address is not valid!")
}

func TestLibp2pMessenger_PeerAddressNotConnectedShouldReturnFromPeerstore(t *testing.T) {
	netw := mocknet.New()
	mes, _ := libp2p.NewMockMessenger(createMockNetworkArgs(), netw)
	originalHost := mes.Host()
	defer func() {
		_ = mes.Close()
		_ = originalHost.Close()
	}()

	networkHandler := &mock.NetworkStub{
		ConnsCalled: func() []network.Conn {
			return nil
		},
	}

	peerstoreHandler := &mock.PeerstoreStub{
		AddrsCalled: func(p peer.ID) []multiaddr.Multiaddr {
			addr1, _ := multiaddr.NewMultiaddr("/ip4/127.0.0.1/tcp/1234")
			addr2, _ := multiaddr.NewMultiaddr("/ip4/127.0.0.1/tcp/5678")
			return []multiaddr.Multiaddr{addr1, addr2}
		},
	}

	mes.SetHost(&mock.ConnectableHostStub{
		NetworkCalled: func() network.Network {
			return networkHandler
		},
		PeerstoreCalled: func() peerstore.Peerstore {
			return peerstoreHandler
		},
	})

	addresses := mes.PeerAddresses("pid")
	require.Equal(t, 2, len(addresses))
	assert.Equal(t, addresses[0], "/ip4/127.0.0.1/tcp/1234")
	assert.Equal(t, addresses[1], "/ip4/127.0.0.1/tcp/5678")
}

func TestLibp2pMessenger_PeerAddressDisconnectedPeerShouldWork(t *testing.T) {
	netw, mes1, mes2 := createMockNetworkOf2()
	mes3, _ := libp2p.NewMockMessenger(createMockNetworkArgs(), netw)

	_ = netw.LinkAll()

	adr2 := mes2.Addresses()[0]

	fmt.Printf("Connecting to %s...\n", adr2)

	_ = mes1.ConnectToPeer(adr2)
	_ = mes3.ConnectToPeer(adr2)

	defer func() {
		_ = mes1.Close()
		_ = mes2.Close()
		_ = mes3.Close()
	}()

	_ = netw.UnlinkPeers(peer.ID(mes1.ID().Bytes()), peer.ID(mes2.ID().Bytes()))
	_ = netw.DisconnectPeers(peer.ID(mes1.ID().Bytes()), peer.ID(mes2.ID().Bytes()))
	_ = netw.DisconnectPeers(peer.ID(mes2.ID().Bytes()), peer.ID(mes1.ID().Bytes()))

	//connected peers:  1 --x-- 2 ----- 3

	assert.False(t, mes2.IsConnected(mes1.ID()))
}

func TestLibp2pMessenger_PeerAddressUnknownPeerShouldReturnEmpty(t *testing.T) {
	_, mes1, _ := createMockNetworkOf2()

	defer func() {
		_ = mes1.Close()
	}()

	adr1Recov := mes1.PeerAddresses("unknown peer")
	assert.Equal(t, 0, len(adr1Recov))
}

//------- ConnectedPeersOnTopic

func TestLibp2pMessenger_ConnectedPeersOnTopicInvalidTopicShouldRetEmptyList(t *testing.T) {
	netw, mes1, mes2 := createMockNetworkOf2()
	mes3, _ := libp2p.NewMockMessenger(createMockNetworkArgs(), netw)
	_ = netw.LinkAll()

	adr2 := mes2.Addresses()[0]
	fmt.Printf("Connecting to %s...\n", adr2)

	_ = mes1.ConnectToPeer(adr2)
	_ = mes3.ConnectToPeer(adr2)
	//connected peers:  1 ----- 2 ----- 3
	connPeers := mes1.ConnectedPeersOnTopic("non-existent topic")
	assert.Equal(t, 0, len(connPeers))

	_ = mes1.Close()
	_ = mes2.Close()
	_ = mes3.Close()
}

func TestLibp2pMessenger_ConnectedPeersOnTopicOneTopicShouldWork(t *testing.T) {
	netw, mes1, mes2 := createMockNetworkOf2()
	mes3, _ := libp2p.NewMockMessenger(createMockNetworkArgs(), netw)
	mes4, _ := libp2p.NewMockMessenger(createMockNetworkArgs(), netw)
	_ = netw.LinkAll()

	adr2 := mes2.Addresses()[0]
	fmt.Printf("Connecting to %s...\n", adr2)

	_ = mes1.ConnectToPeer(adr2)
	_ = mes3.ConnectToPeer(adr2)
	_ = mes4.ConnectToPeer(adr2)
	//connected peers:  1 ----- 2 ----- 3
	//                          |
	//                          4
	//1, 2, 3 should be on topic "topic123"
	_ = mes1.CreateTopic("topic123", false)
	_ = mes2.CreateTopic("topic123", false)
	_ = mes3.CreateTopic("topic123", false)

	//wait a bit for topic announcements
	time.Sleep(time.Second)

	peersOnTopic123 := mes2.ConnectedPeersOnTopic("topic123")

	assert.Equal(t, 2, len(peersOnTopic123))
	assert.True(t, containsPeerID(peersOnTopic123, mes1.ID()))
	assert.True(t, containsPeerID(peersOnTopic123, mes3.ID()))

	_ = mes1.Close()
	_ = mes2.Close()
	_ = mes3.Close()
	_ = mes4.Close()
}

func TestLibp2pMessenger_ConnectedPeersOnTopicOneTopicDifferentViewsShouldWork(t *testing.T) {
	netw, mes1, mes2 := createMockNetworkOf2()
	mes3, _ := libp2p.NewMockMessenger(createMockNetworkArgs(), netw)
	mes4, _ := libp2p.NewMockMessenger(createMockNetworkArgs(), netw)
	_ = netw.LinkAll()

	adr2 := mes2.Addresses()[0]
	fmt.Printf("Connecting to %s...\n", adr2)

	_ = mes1.ConnectToPeer(adr2)
	_ = mes3.ConnectToPeer(adr2)
	_ = mes4.ConnectToPeer(adr2)
	//connected peers:  1 ----- 2 ----- 3
	//                          |
	//                          4
	//1, 2, 3 should be on topic "topic123"
	_ = mes1.CreateTopic("topic123", false)
	_ = mes2.CreateTopic("topic123", false)
	_ = mes3.CreateTopic("topic123", false)

	//wait a bit for topic announcements
	time.Sleep(time.Second)

	peersOnTopic123FromMes2 := mes2.ConnectedPeersOnTopic("topic123")
	peersOnTopic123FromMes4 := mes4.ConnectedPeersOnTopic("topic123")

	//keep the same checks as the test above as to be 100% that the returned list are correct
	assert.Equal(t, 2, len(peersOnTopic123FromMes2))
	assert.True(t, containsPeerID(peersOnTopic123FromMes2, mes1.ID()))
	assert.True(t, containsPeerID(peersOnTopic123FromMes2, mes3.ID()))

	assert.Equal(t, 1, len(peersOnTopic123FromMes4))
	assert.True(t, containsPeerID(peersOnTopic123FromMes4, mes2.ID()))

	_ = mes1.Close()
	_ = mes2.Close()
	_ = mes3.Close()
	_ = mes4.Close()
}

func TestLibp2pMessenger_ConnectedPeersOnTopicTwoTopicsShouldWork(t *testing.T) {
	netw, mes1, mes2 := createMockNetworkOf2()
	mes3, _ := libp2p.NewMockMessenger(createMockNetworkArgs(), netw)
	mes4, _ := libp2p.NewMockMessenger(createMockNetworkArgs(), netw)
	_ = netw.LinkAll()

	adr2 := mes2.Addresses()[0]
	fmt.Printf("Connecting to %s...\n", adr2)

	_ = mes1.ConnectToPeer(adr2)
	_ = mes3.ConnectToPeer(adr2)
	_ = mes4.ConnectToPeer(adr2)
	//connected peers:  1 ----- 2 ----- 3
	//                          |
	//                          4
	//1, 2, 3 should be on topic "topic123"
	//2, 4 should be on topic "topic24"
	_ = mes1.CreateTopic("topic123", false)
	_ = mes2.CreateTopic("topic123", false)
	_ = mes2.CreateTopic("topic24", false)
	_ = mes3.CreateTopic("topic123", false)
	_ = mes4.CreateTopic("topic24", false)

	//wait a bit for topic announcements
	time.Sleep(time.Second)

	peersOnTopic123 := mes2.ConnectedPeersOnTopic("topic123")
	peersOnTopic24 := mes2.ConnectedPeersOnTopic("topic24")

	//keep the same checks as the test above as to be 100% that the returned list are correct
	assert.Equal(t, 2, len(peersOnTopic123))
	assert.True(t, containsPeerID(peersOnTopic123, mes1.ID()))
	assert.True(t, containsPeerID(peersOnTopic123, mes3.ID()))

	assert.Equal(t, 1, len(peersOnTopic24))
	assert.True(t, containsPeerID(peersOnTopic24, mes4.ID()))

	_ = mes1.Close()
	_ = mes2.Close()
	_ = mes3.Close()
	_ = mes4.Close()
}

func TestLibp2pMessenger_ConnectedPeersShouldReturnUniquePeers(t *testing.T) {
	pid1 := core.PeerID("pid1")
	pid2 := core.PeerID("pid2")
	pid3 := core.PeerID("pid3")
	pid4 := core.PeerID("pid4")

	hs := &mock.ConnectableHostStub{
		NetworkCalled: func() network.Network {
			return &mock.NetworkStub{
				ConnsCalled: func() []network.Conn {
					//generate a mock list that contain duplicates
					return []network.Conn{
						generateConnWithRemotePeer(pid1),
						generateConnWithRemotePeer(pid1),
						generateConnWithRemotePeer(pid2),
						generateConnWithRemotePeer(pid1),
						generateConnWithRemotePeer(pid4),
						generateConnWithRemotePeer(pid3),
						generateConnWithRemotePeer(pid1),
						generateConnWithRemotePeer(pid3),
						generateConnWithRemotePeer(pid4),
						generateConnWithRemotePeer(pid2),
						generateConnWithRemotePeer(pid1),
						generateConnWithRemotePeer(pid1),
					}
				},
				ConnectednessCalled: func(id peer.ID) network.Connectedness {
					return network.Connected
				},
			}
		},
	}

	netw := mocknet.New()
	mes, _ := libp2p.NewMockMessenger(createMockNetworkArgs(), netw)
	//we can safely close the host as the next operations will be done on a mock
	_ = mes.Close()

	mes.SetHost(hs)

	peerList := mes.ConnectedPeers()

	assert.Equal(t, 4, len(peerList))
	assert.True(t, existInList(peerList, pid1))
	assert.True(t, existInList(peerList, pid2))
	assert.True(t, existInList(peerList, pid3))
	assert.True(t, existInList(peerList, pid4))
}

func existInList(list []core.PeerID, pid core.PeerID) bool {
	for _, p := range list {
		if bytes.Equal(p.Bytes(), pid.Bytes()) {
			return true
		}
	}

	return false
}

func generateConnWithRemotePeer(pid core.PeerID) network.Conn {
	return &mock.ConnStub{
		RemotePeerCalled: func() peer.ID {
			return peer.ID(pid)
		},
	}
}

func TestLibp2pMessenger_SendDirectWithMockNetToConnectedPeerShouldWork(t *testing.T) {
	msg := []byte("test message")

	_, mes1, mes2 := createMockNetworkOf2()

	adr2 := mes2.Addresses()[0]

	fmt.Printf("Connecting to %s...\n", adr2)

	_ = mes1.ConnectToPeer(adr2)

	wg := &sync.WaitGroup{}
	chanDone := make(chan bool)
	wg.Add(1)

	go func() {
		wg.Wait()
		chanDone <- true
	}()

	prepareMessengerForMatchDataReceive(mes2, msg, wg)

	fmt.Println("Delaying as to allow peers to announce themselves on the opened topic...")
	time.Sleep(time.Second)

	fmt.Printf("sending message from %s...\n", mes1.ID().Pretty())

	err := mes1.SendToConnectedPeer("test", msg, mes2.ID())

	assert.Nil(t, err)

	waitDoneWithTimeout(t, chanDone, timeoutWaitResponses)

	_ = mes1.Close()
	_ = mes2.Close()
}

func TestLibp2pMessenger_SendDirectWithMockNetLargestPayloadShouldWork(t *testing.T) {
	framed, err := (&commonMock.ProtoMarshalizerMock{}).Marshal(&data.TopicMessage{
		Version:   libp2p.CurrentTopicMessageVersion,
		Payload:   make([]byte, p2p.MaxSendBuffSize),
		Timestamp: time.Now().Unix(),
	})
	require.Nil(t, err)
	frameSize := len(framed) - p2p.MaxSendBuffSize

	largestPayload := bytes.Repeat([]byte{65}, p2p.MaxSendBuffSize-frameSize)

	_, mes1, mes2 := createMockNetworkOf2()
	_ = mes1.ConnectToPeer(mes2.Addresses()[0])

	wg := &sync.WaitGroup{}
	chanDone := make(chan bool)
	wg.Add(1)

	go func() {
		wg.Wait()
		chanDone <- true
	}()

	prepareMessengerForMatchDataReceive(mes2, largestPayload, wg)

	time.Sleep(time.Second)

	err = mes1.SendToConnectedPeer("test", largestPayload, mes2.ID())
	assert.Nil(t, err)

	waitDoneWithTimeout(t, chanDone, timeoutWaitResponses)

	err = mes1.SendToConnectedPeer("test", append(largestPayload, 65), mes2.ID())
	assert.True(t, errors.Is(err, p2p.ErrMessageTooLarge))

	_ = mes1.Close()
	_ = mes2.Close()
}

func TestLibp2pMessenger_SendDirectWithRealNetToConnectedPeerShouldWork(t *testing.T) {
	msg := []byte("test message")

	fmt.Println("Messenger 1:")
	mes1, _ := libp2p.NewNetworkMessenger(createMockNetworkArgs())

	fmt.Println("Messenger 2:")
	mes2, _ := libp2p.NewNetworkMessenger(createMockNetworkArgs())

	err := mes1.ConnectToPeer(getConnectableAddress(mes2))
	assert.Nil(t, err)

	wg := &sync.WaitGroup{}
	chanDone := make(chan bool)
	wg.Add(2)

	go func() {
		wg.Wait()
		chanDone <- true
	}()

	prepareMessengerForMatchDataReceive(mes1, msg, wg)
	prepareMessengerForMatchDataReceive(mes2, msg, wg)

	fmt.Println("Delaying as to allow peers to announce themselves on the opened topic...")
	time.Sleep(time.Second)

	fmt.Printf("Messenger 1 is sending message from %s...\n", mes1.ID().Pretty())
	err = mes1.SendToConnectedPeer("test", msg, mes2.ID())
	assert.Nil(t, err)

	time.Sleep(time.Second)
	fmt.Printf("Messenger 2 is sending message from %s...\n", mes2.ID().Pretty())
	err = mes2.SendToConnectedPeer("test", msg, mes1.ID())
	assert.Nil(t, err)

	waitDoneWithTimeout(t, chanDone, timeoutWaitResponses)

	_ = mes1.Close()
	_ = mes2.Close()
}

func TestLibp2pMessenger_SendDirectWithRealNetToSelfShouldWork(t *testing.T) {
	msg := []byte("test message")

	fmt.Println("Messenger 1:")
	mes, _ := libp2p.NewNetworkMessenger(createMockNetworkArgs())

	wg := &sync.WaitGroup{}
	chanDone := make(chan bool)
	wg.Add(1)

	go func() {
		wg.Wait()
		chanDone <- true
	}()

	prepareMessengerForMatchDataReceive(mes, msg, wg)

	fmt.Printf("Messenger 1 is sending message from %s to self...\n", mes.ID().Pretty())
	err := mes.SendToConnectedPeer("test", msg, mes.ID())
	assert.Nil(t, err)

	time.Sleep(time.Second)

	waitDoneWithTimeout(t, chanDone, timeoutWaitResponses)

	_ = mes.Close()
}

//------- Bootstrap

func TestNetworkMessenger_BootstrapPeerDiscoveryShouldCallPeerBootstrapper(t *testing.T) {
	wasCalled := false

	netw := mocknet.New()
	pdm := &mock.PeerDiscovererStub{
		BootstrapCalled: func() error {
			wasCalled = true
			return nil
		},
		CloseCalled: func() error {
			return nil
		},
	}
	mes, _ := libp2p.NewMockMessenger(createMockNetworkArgs(), netw)
	mes.SetPeerDiscoverer(pdm)

	_ = mes.Bootstrap()

	assert.True(t, wasCalled)

	_ = mes.Close()
}

//------- SetThresholdMinConnectedPeers

func TestNetworkMessenger_SetThresholdMinConnectedPeersInvalidValueShouldErr(t *testing.T) {
	mes := createMockMessenger()
	defer func() {
		_ = mes.Close()
	}()

	err := mes.SetThresholdMinConnectedPeers(-1)

	assert.Equal(t, p2p.ErrInvalidValue, err)
}

func TestNetworkMessenger_SetThresholdMinConnectedPeersShouldWork(t *testing.T) {
	mes := createMockMessenger()
	defer func() {
		_ = mes.Close()
	}()

	minConnectedPeers := 56
	err := mes.SetThresholdMinConnectedPeers(minConnectedPeers)

	assert.Nil(t, err)
	assert.Equal(t, minConnectedPeers, mes.ThresholdMinConnectedPeers())
}

//------- IsConnectedToTheNetwork

func TestNetworkMessenger_IsConnectedToTheNetworkRetFalse(t *testing.T) {
	mes := createMockMessenger()
	defer func() {
		_ = mes.Close()
	}()

	minConnectedPeers := 56
	_ = mes.SetThresholdMinConnectedPeers(minConnectedPeers)

	assert.False(t, mes.IsConnectedToTheNetwork())
}

func TestNetworkMessenger_IsConnectedToTheNetworkWithZeroRetTrue(t *testing.T) {
	mes := createMockMessenger()
	defer func() {
		_ = mes.Close()
	}()

	minConnectedPeers := 0
	_ = mes.SetThresholdMinConnectedPeers(minConnectedPeers)

	assert.True(t, mes.IsConnectedToTheNetwork())
}

//------- SetPeerShardResolver

func TestNetworkMessenger_SetPeerShardResolverNilShouldErr(t *testing.T) {
	mes := createMockMessenger()
	defer func() {
		_ = mes.Close()
	}()

	err := mes.SetPeerShardResolver(nil)

	assert.Equal(t, p2p.ErrNilPeerShardResolver, err)
}

func TestNetworkMessenger_SetPeerShardResolver(t *testing.T) {
	mes := createMockMessenger()
	defer func() {
		_ = mes.Close()
	}()

	err := mes.SetPeerShardResolver(&mock.PeerShardResolverStub{})

	assert.Nil(t, err)
}

func TestNetworkMessenger_DoubleCloseShouldWork(t *testing.T) {
	mes := createMessenger()

	time.Sleep(time.Second)

	err := mes.Close()
	assert.Nil(t, err)

	err = mes.Close()
	assert.Nil(t, err)
}

func TestNetworkMessenger_PreventReprocessingShouldWork(t *testing.T) {
	args := libp2p.ArgsNetworkMessenger{
		ListenAddress: libp2p.ListenLocalhostAddrWithIp4AndTcp,
		Marshalizer:   &commonMock.ProtoMarshalizerMock{},
		P2pConfig: config.P2PConfig{
			Node: config.NodeConfig{
				Port: "0",
			},
			KadDhtPeerDiscovery: config.KadDhtPeerDiscoveryConfig{
				Enabled: false,
			},
			Sharding: config.ShardingConfig{
				Type: p2p.NilListSharder,
			},
		},
		SyncTimer:     &libp2p.LocalSyncTimer{},
		P2pPrivateKey: createP2pPrivateKey(),
	}

	mes, _ := libp2p.NewNetworkMessenger(args)

	numCalled := uint32(0)
	handler := &mock.MessageProcessorStub{
		ProcessMessageCalled: func(message p2p.MessageP2P, fromConnectedPeer core.PeerID) error {
			atomic.AddUint32(&numCalled, 1)
			return nil
		},
	}

	callBackFunc := mes.PubsubCallback(handler, "")
	ctx := context.Background()
	pid := peer.ID(mes.ID())
	timestamp := time.Now().Unix() - 1
	timestamp -= int64(libp2p.AcceptMessagesInAdvanceDuration.Seconds())
	timestamp -= int64(libp2p.PubsubTimeCacheDuration.Seconds())

	innerMessage := &data.TopicMessage{
		Payload:   []byte("data"),
		Timestamp: timestamp,
	}
	buff, _ := args.Marshalizer.Marshal(innerMessage)
	msg := &pubsub.Message{
		Message: &pubsub_pb.Message{
			From:                 []byte(pid),
			Data:                 buff,
			Seqno:                []byte{0, 0, 0, 1},
			Topic:                nil,
			Signature:            nil,
			Key:                  nil,
			XXX_NoUnkeyedLiteral: struct{}{},
			XXX_unrecognized:     nil,
			XXX_sizecache:        0,
		},
		ReceivedFrom:  "",
		ValidatorData: nil,
	}

	assert.False(t, callBackFunc(ctx, pid, msg)) //this will not call
	assert.False(t, callBackFunc(ctx, pid, msg)) //this will not call
	assert.Equal(t, uint32(0), atomic.LoadUint32(&numCalled))

	_ = mes.Close()
}

func TestNetworkMessenger_PubsubCallbackNotMessageNotValidShouldNotCallHandler(t *testing.T) {
	args := libp2p.ArgsNetworkMessenger{
		Marshalizer:   &commonMock.ProtoMarshalizerMock{},
		ListenAddress: libp2p.ListenLocalhostAddrWithIp4AndTcp,
		P2pConfig: config.P2PConfig{
			Node: config.NodeConfig{
				Port: "0",
			},
			KadDhtPeerDiscovery: config.KadDhtPeerDiscoveryConfig{
				Enabled: false,
			},
			Sharding: config.ShardingConfig{
				Type: p2p.NilListSharder,
			},
		},
		SyncTimer:     &libp2p.LocalSyncTimer{},
		P2pPrivateKey: createP2pPrivateKey(),
	}

	mes, _ := libp2p.NewNetworkMessenger(args)
	numUpserts := int32(0)
	_ = mes.SetPeerDenialEvaluator(&mock.PeerDenialEvaluatorStub{
		UpsertPeerIDCalled: func(pid core.PeerID, duration time.Duration) error {
			atomic.AddInt32(&numUpserts, 1)
			//any error thrown here should not impact the execution
			return fmt.Errorf("expected error")
		},
		IsDeniedCalled: func(pid core.PeerID) bool {
			return false
		},
	})

	numCalled := uint32(0)
	handler := &mock.MessageProcessorStub{
		ProcessMessageCalled: func(message p2p.MessageP2P, fromConnectedPeer core.PeerID) error {
			atomic.AddUint32(&numCalled, 1)
			return nil
		},
	}

	callBackFunc := mes.PubsubCallback(handler, "")
	ctx := context.Background()
	pid := peer.ID(mes.ID())
	innerMessage := &data.TopicMessage{
		Payload:   []byte("data"),
		Timestamp: time.Now().Unix(),
	}
	buff, _ := args.Marshalizer.Marshal(innerMessage)
	msg := &pubsub.Message{
		Message: &pubsub_pb.Message{
			From:                 []byte("not a valid pid"),
			Data:                 buff,
			Seqno:                []byte{0, 0, 0, 1},
			Topic:                nil,
			Signature:            nil,
			Key:                  nil,
			XXX_NoUnkeyedLiteral: struct{}{},
			XXX_unrecognized:     nil,
			XXX_sizecache:        0,
		},
		ReceivedFrom:  "",
		ValidatorData: nil,
	}

	assert.False(t, callBackFunc(ctx, pid, msg))
	assert.Equal(t, uint32(0), atomic.LoadUint32(&numCalled))
	assert.Equal(t, int32(1), atomic.LoadInt32(&numUpserts), "only the originator is blacklisted")

	_ = mes.Close()
}

func TestNetworkMessenger_PubsubCallbackReturnsFalseIfHandlerErrors(t *testing.T) {
	args := libp2p.ArgsNetworkMessenger{
		Marshalizer:   &commonMock.ProtoMarshalizerMock{},
		ListenAddress: libp2p.ListenLocalhostAddrWithIp4AndTcp,
		P2pConfig: config.P2PConfig{
			Node: config.NodeConfig{
				Port: "0",
			},
			KadDhtPeerDiscovery: config.KadDhtPeerDiscoveryConfig{
				Enabled: false,
			},
			Sharding: config.ShardingConfig{
				Type: p2p.NilListSharder,
			},
		},
		SyncTimer:     &libp2p.LocalSyncTimer{},
		P2pPrivateKey: createP2pPrivateKey(),
	}

	mes, _ := libp2p.NewNetworkMessenger(args)

	numCalled := uint32(0)
	expectedErr := errors.New("expected error")
	handler := &mock.MessageProcessorStub{
		ProcessMessageCalled: func(message p2p.MessageP2P, fromConnectedPeer core.PeerID) error {
			atomic.AddUint32(&numCalled, 1)
			return expectedErr
		},
	}

	callBackFunc := mes.PubsubCallback(handler, "")
	ctx := context.Background()
	pid := peer.ID(mes.ID())
	innerMessage := &data.TopicMessage{
		Payload:   []byte("data"),
		Timestamp: time.Now().Unix(),
		Version:   libp2p.CurrentTopicMessageVersion,
	}
	buff, _ := args.Marshalizer.Marshal(innerMessage)
	topic := "topic"
	msg := &pubsub.Message{
		Message: &pubsub_pb.Message{
			From:                 []byte(mes.ID()),
			Data:                 buff,
			Seqno:                []byte{0, 0, 0, 1},
			Topic:                &topic,
			Signature:            nil,
			Key:                  nil,
			XXX_NoUnkeyedLiteral: struct{}{},
			XXX_unrecognized:     nil,
			XXX_sizecache:        0,
		},
		ReceivedFrom:  "",
		ValidatorData: nil,
	}

	assert.False(t, callBackFunc(ctx, pid, msg))
	assert.Equal(t, uint32(1), atomic.LoadUint32(&numCalled))

	_ = mes.Close()
}

// Regression test for GHSA-rm5c-5x2p-48wr: a panic while processing a gossip message
// must be recovered (no node crash), reject the message, and blacklist its originator.
func TestNetworkMessenger_PubsubCallbackRecoversFromHandlerPanic(t *testing.T) {
	args := libp2p.ArgsNetworkMessenger{
		Marshalizer:   &commonMock.ProtoMarshalizerMock{},
		ListenAddress: libp2p.ListenLocalhostAddrWithIp4AndTcp,
		P2pConfig: config.P2PConfig{
			Node: config.NodeConfig{
				Port: "0",
			},
			KadDhtPeerDiscovery: config.KadDhtPeerDiscoveryConfig{
				Enabled: false,
			},
			Sharding: config.ShardingConfig{
				Type: p2p.NilListSharder,
			},
		},
		SyncTimer:     &libp2p.LocalSyncTimer{},
		P2pPrivateKey: createP2pPrivateKey(),
	}

	mes, _ := libp2p.NewNetworkMessenger(args)

	// Distinct ids so we can tell which one gets blacklisted. The originator must be a
	// valid peer id so the message reaches the panicking handler.
	connectedPeer := peer.ID("connected-peer-id")
	originator := []byte(mes.ID())

	var mutBlacklisted sync.Mutex
	blacklisted := make(map[string]struct{})
	_ = mes.SetPeerDenialEvaluator(&mock.PeerDenialEvaluatorStub{
		UpsertPeerIDCalled: func(pid core.PeerID, duration time.Duration) error {
			mutBlacklisted.Lock()
			blacklisted[string(pid)] = struct{}{}
			mutBlacklisted.Unlock()
			return nil
		},
		IsDeniedCalled: func(pid core.PeerID) bool {
			return false
		},
	})

	numCalled := uint32(0)
	handler := &mock.MessageProcessorStub{
		ProcessMessageCalled: func(message p2p.MessageP2P, fromConnectedPeer core.PeerID) error {
			atomic.AddUint32(&numCalled, 1)
			panic("simulated nil-pointer dereference while processing a malicious tx")
		},
	}

	callBackFunc := mes.PubsubCallback(handler, "")
	ctx := context.Background()
	innerMessage := &data.TopicMessage{
		Payload:   []byte("data"),
		Timestamp: time.Now().Unix(),
		Version:   libp2p.CurrentTopicMessageVersion,
	}
	buff, _ := args.Marshalizer.Marshal(innerMessage)
	topic := "topic"
	msg := &pubsub.Message{
		Message: &pubsub_pb.Message{
			From:                 originator,
			Data:                 buff,
			Seqno:                []byte{0, 0, 0, 1},
			Topic:                &topic,
			Signature:            nil,
			Key:                  nil,
			XXX_NoUnkeyedLiteral: struct{}{},
			XXX_unrecognized:     nil,
			XXX_sizecache:        0,
		},
		ReceivedFrom:  "",
		ValidatorData: nil,
	}

	isValid := true
	require.NotPanics(t, func() {
		isValid = callBackFunc(ctx, connectedPeer, msg)
	})
	assert.False(t, isValid)
	assert.Equal(t, uint32(1), atomic.LoadUint32(&numCalled))

	mutBlacklisted.Lock()
	_, connectedBlacklisted := blacklisted[string(connectedPeer)]
	_, originatorBlacklisted := blacklisted[string(originator)]
	mutBlacklisted.Unlock()
	assert.False(t, connectedBlacklisted, "a peer that only delivered the message should not be blacklisted")
	assert.True(t, originatorBlacklisted, "originator should be blacklisted on panic")

	_ = mes.Close()
}

// Regression test for GHSA-rm5c-5x2p-48wr (direct-send variant): a panic in the
// direct-send goroutine must be recovered (no crash) and blacklist the sender.
func TestNetworkMessenger_DirectMessageHandlerRecoversFromPanic(t *testing.T) {
	args := libp2p.ArgsNetworkMessenger{
		Marshalizer:   &commonMock.ProtoMarshalizerMock{},
		ListenAddress: libp2p.ListenLocalhostAddrWithIp4AndTcp,
		P2pConfig: config.P2PConfig{
			Node: config.NodeConfig{
				Port: "0",
			},
			KadDhtPeerDiscovery: config.KadDhtPeerDiscoveryConfig{
				Enabled: false,
			},
			Sharding: config.ShardingConfig{
				Type: p2p.NilListSharder,
			},
		},
		SyncTimer:     &libp2p.LocalSyncTimer{},
		P2pPrivateKey: createP2pPrivateKey(),
	}

	mes, _ := libp2p.NewNetworkMessenger(args)

	// validateDirectMessage enforces From == fromConnectedPeer, so the originator
	// and connected peer are the same on the direct path.
	peerID := mes.ID()

	blacklistedCh := make(chan string, 4)
	_ = mes.SetPeerDenialEvaluator(&mock.PeerDenialEvaluatorStub{
		UpsertPeerIDCalled: func(pid core.PeerID, duration time.Duration) error {
			blacklistedCh <- string(pid)
			return nil
		},
		IsDeniedCalled: func(pid core.PeerID) bool {
			return false
		},
	})

	topic := "topic"
	_ = mes.CreateTopic(topic, false)
	numCalled := uint32(0)
	_ = mes.RegisterMessageProcessor(topic, &mock.MessageProcessorStub{
		ProcessMessageCalled: func(message p2p.MessageP2P, fromConnectedPeer core.PeerID) error {
			atomic.AddUint32(&numCalled, 1)
			panic("simulated nil-pointer dereference while processing a malicious block")
		},
	})

	innerMessage := &data.TopicMessage{
		Payload:   []byte("data"),
		Timestamp: time.Now().Unix(),
		Version:   libp2p.CurrentTopicMessageVersion,
	}
	buff, _ := args.Marshalizer.Marshal(innerMessage)
	msg := &pubsub.Message{
		Message: &pubsub_pb.Message{
			From:  []byte(peerID),
			Data:  buff,
			Seqno: []byte{0, 0, 0, 1},
			Topic: &topic,
		},
	}

	// The recover runs in a goroutine: if it failed, the test binary would crash.
	require.NotPanics(t, func() {
		_ = mes.DirectMessageHandler(msg, peerID)
	})

	// Wait for the recover to blacklist the sender.
	select {
	case pid := <-blacklistedCh:
		assert.Equal(t, string(peerID), pid, "sender should be blacklisted on panic")
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for the sender to be blacklisted")
	}
	assert.Equal(t, uint32(1), atomic.LoadUint32(&numCalled))

	_ = mes.Close()
}

func TestNetworkMessenger_UnjoinAllTopicsShouldWork(t *testing.T) {
	args := libp2p.ArgsNetworkMessenger{
		Marshalizer:   &commonMock.ProtoMarshalizerMock{},
		ListenAddress: libp2p.ListenLocalhostAddrWithIp4AndTcp,
		P2pConfig: config.P2PConfig{
			Node: config.NodeConfig{
				Port: "0",
			},
			KadDhtPeerDiscovery: config.KadDhtPeerDiscoveryConfig{
				Enabled: false,
			},
			Sharding: config.ShardingConfig{
				Type: p2p.NilListSharder,
			},
		},
		SyncTimer:     &libp2p.LocalSyncTimer{},
		P2pPrivateKey: createP2pPrivateKey(),
	}

	mes, _ := libp2p.NewNetworkMessenger(args)

	topic := "topic"
	_ = mes.CreateTopic(topic, true)
	assert.True(t, mes.HasTopic(topic))

	err := mes.UnjoinAllTopics()
	assert.Nil(t, err)

	assert.False(t, mes.HasTopic(topic))
}

func TestNetworkMessenger_ValidMessageByTimestampMessageTooOld(t *testing.T) {
	args := createMockNetworkArgs()
	now := time.Now()
	args.SyncTimer = &mock.SyncTimerStub{
		CurrentTimeCalled: func() time.Time {
			return now
		},
	}
	mes, _ := libp2p.NewNetworkMessenger(args)

	msg := &message.Message{
		TimestampField: now.Unix() - int64(libp2p.PubsubTimeCacheDuration.Seconds()) - 1,
	}
	err := mes.ValidMessageByTimestamp(msg)

	assert.True(t, errors.Is(err, p2p.ErrMessageTooOld))
}

func TestNetworkMessenger_ValidMessageByTimestampMessageAtLowerLimitShouldWork(t *testing.T) {
	mes, _ := libp2p.NewNetworkMessenger(createMockNetworkArgs())

	now := time.Now()
	msg := &message.Message{
		TimestampField: now.Unix() - int64(libp2p.PubsubTimeCacheDuration.Seconds()) + int64(libp2p.AcceptMessagesInAdvanceDuration.Seconds()),
	}
	err := mes.ValidMessageByTimestamp(msg)

	assert.Nil(t, err)
}

func TestNetworkMessenger_ValidMessageByTimestampMessageTooNew(t *testing.T) {
	args := createMockNetworkArgs()
	now := time.Now()
	args.SyncTimer = &mock.SyncTimerStub{
		CurrentTimeCalled: func() time.Time {
			return now
		},
	}
	mes, _ := libp2p.NewNetworkMessenger(args)

	msg := &message.Message{
		TimestampField: now.Unix() + int64(libp2p.AcceptMessagesInAdvanceDuration.Seconds()) + 1,
	}
	err := mes.ValidMessageByTimestamp(msg)

	assert.True(t, errors.Is(err, p2p.ErrMessageTooNew))
}

func TestNetworkMessenger_ValidMessageByTimestampMessageAtUpperLimitShouldWork(t *testing.T) {
	args := createMockNetworkArgs()
	now := time.Now()
	args.SyncTimer = &mock.SyncTimerStub{
		CurrentTimeCalled: func() time.Time {
			return now
		},
	}
	mes, _ := libp2p.NewNetworkMessenger(args)

	msg := &message.Message{
		TimestampField: now.Unix() + int64(libp2p.AcceptMessagesInAdvanceDuration.Seconds()),
	}
	err := mes.ValidMessageByTimestamp(msg)

	assert.Nil(t, err)
}

func TestNetworkMessenger_GetConnectedPeersInfo(t *testing.T) {
	netw := mocknet.New()

	peers := []peer.ID{
		"valI1",
		"valC1",
		"valC2",
		"obsI1",
		"obsI2",
		"obsI3",
		"obsC1",
		"obsC2",
		"obsC3",
		"obsC4",
		"unknown",
	}
	mes, _ := libp2p.NewMockMessenger(createMockNetworkArgs(), netw)
	originalHost := mes.Host()
	defer func() {
		_ = mes.Close()
		_ = originalHost.Close()
	}()
	mes.SetHost(&mock.ConnectableHostStub{
		NetworkCalled: func() network.Network {
			return &mock.NetworkStub{
				PeersCall: func() []peer.ID {
					return peers
				},
				ConnsToPeerCalled: func(p peer.ID) []network.Conn {
					return make([]network.Conn, 0)
				},
			}
		},
	})
	selfShardID := uint32(0)
	crossShardID := uint32(1)
	_ = mes.SetPeerShardResolver(&mock.PeerShardResolverStub{
		GetPeerInfoCalled: func(pid core.PeerID) core.P2PPeerInfo {
			pinfo := core.P2PPeerInfo{
				PeerType: core.UnknownPeer,
			}
			if pid.Pretty() == mes.ID().Pretty() {
				pinfo.ShardID = selfShardID
				pinfo.PeerType = core.ObserverPeer
				return pinfo
			}

			strPid := string(pid)
			if strings.Contains(strPid, "I") {
				pinfo.ShardID = selfShardID
			}
			if strings.Contains(strPid, "C") {
				pinfo.ShardID = crossShardID
			}

			if strings.Contains(strPid, "val") {
				pinfo.PeerType = core.ValidatorPeer
			}

			if strings.Contains(strPid, "obs") {
				pinfo.PeerType = core.ObserverPeer
			}

			return pinfo
		},
	})

	cpi := mes.GetConnectedPeersInfo()

	assert.Equal(t, 4, cpi.NumCrossShardObservers)
	assert.Equal(t, 2, cpi.NumCrossShardValidators)
	assert.Equal(t, 3, cpi.NumIntraShardObservers)
	assert.Equal(t, 1, cpi.NumIntraShardValidators)
	assert.Equal(t, 3, cpi.NumObserversOnShard[selfShardID])
	assert.Equal(t, 4, cpi.NumObserversOnShard[crossShardID])
	assert.Equal(t, 1, cpi.NumValidatorsOnShard[selfShardID])
	assert.Equal(t, 2, cpi.NumValidatorsOnShard[crossShardID])
	assert.Equal(t, selfShardID, cpi.SelfShardID)
	assert.Equal(t, 1, len(cpi.UnknownPeers))
}

func TestNewNetworkMessenger_ScaledWithSubnetAndRateLimitsBuilds(t *testing.T) {
	arg := createMockNetworkArgs()
	arg.P2pConfig.ResourceManager.Strategy = config.ResourceManagerStrategyScaled
	arg.P2pConfig.ResourceManager.ScaledMemoryMiB = 16384
	arg.P2pConfig.ResourceManager.MaxConnsPerIPv4 = 256
	arg.P2pConfig.ResourceManager.MaxConnsPerIPv6Subnet = 256
	arg.P2pConfig.ResourceManager.ConnRatePerSec = 4
	arg.P2pConfig.ResourceManager.ConnRateBurst = 64

	mes, err := libp2p.NewNetworkMessenger(arg)
	require.NoError(t, err)
	require.False(t, check.IfNil(mes))
	defer func() { _ = mes.Close() }()

	// Enforcement of the per-IP limit itself is exercised by libp2p's own rcmgr tests and cannot
	// be reproduced over loopback (127.0.0.0/8 is exempt). Here we assert the tuned RM constructs
	// and is not the null one, i.e. the options were accepted.
	rm := mes.Host().Network().ResourceManager()
	require.NotNil(t, rm)
	_, isNull := rm.(*network.NullResourceManager)
	assert.False(t, isNull, "scaled + subnet/rate limits must produce a bounded ResourceManager")
}

func TestScaledResourceManagerOptions_AppliesOnlyConfiguredKnobs(t *testing.T) {
	cfg := config.ResourceManagerConfig{
		Strategy:        config.ResourceManagerStrategyScaled,
		ScaledMemoryMiB: 16384,
	}
	assert.Empty(t, libp2p.ScaledResourceManagerOptions(cfg),
		"no subnet/rate knobs set => no rcmgr options")

	cfg.MaxConnsPerIPv4 = 256
	assert.Len(t, libp2p.ScaledResourceManagerOptions(cfg), 1,
		"only subnet limit option, no rate limiter")

	cfg.MaxConnsPerIPv6Subnet = 256
	cfg.ConnRatePerSec = 4
	cfg.ConnRateBurst = 64
	assert.Len(t, libp2p.ScaledResourceManagerOptions(cfg), 2,
		"subnet limit option + rate limiter option")
}

func TestConnLimitsPerSubnetV4_FieldsAndDefault(t *testing.T) {
	assert.Nil(t, libp2p.ConnLimitsPerSubnetV4(0), "0 keeps libp2p default (nil)")
	assert.Nil(t, libp2p.ConnLimitsPerSubnetV4(-1), "negative keeps libp2p default (nil)")
	v4 := libp2p.ConnLimitsPerSubnetV4(256)
	require.Len(t, v4, 1)
	assert.Equal(t, 32, v4[0].PrefixLength)
	assert.Equal(t, 256, v4[0].ConnCount)
}

func TestConnLimitsPerSubnetV6_FieldsAndDefault(t *testing.T) {
	assert.Nil(t, libp2p.ConnLimitsPerSubnetV6(0), "0 keeps libp2p default (nil)")
	v6 := libp2p.ConnLimitsPerSubnetV6(256)
	require.Len(t, v6, 2)
	assert.Equal(t, 56, v6[0].PrefixLength)
	assert.Equal(t, 256, v6[0].ConnCount)
	assert.Equal(t, 48, v6[1].PrefixLength)
	assert.Equal(t, 256*8, v6[1].ConnCount, "/48 aggregate is 8x the /56 count")
}

func TestBuildConnRateLimiter_PreservesLoopbackExemptionAndSubnetLimits(t *testing.T) {
	lim := libp2p.BuildConnRateLimiter(4, 64)
	require.NotNil(t, lim)

	// Loopback must be exempt: both 127.0.0.0/8 and ::1/128 present with a zero-value (unlimited) Limit.
	exempt := map[string]rate.Limit{}
	for _, p := range lim.NetworkPrefixLimits {
		exempt[p.Prefix.String()] = p.Limit
	}
	require.Contains(t, exempt, "127.0.0.0/8")
	require.Contains(t, exempt, "::1/128")
	assert.Equal(t, rate.Limit{}, exempt["127.0.0.0/8"], "loopback v4 must be unlimited")
	assert.Equal(t, rate.Limit{}, exempt["::1/128"], "loopback v6 must be unlimited")

	require.Len(t, lim.SubnetRateLimiter.IPv4SubnetLimits, 1)
	assert.Equal(t, 32, lim.SubnetRateLimiter.IPv4SubnetLimits[0].PrefixLength)
	assert.Equal(t, rate.Limit{RPS: 4, Burst: 64}, lim.SubnetRateLimiter.IPv4SubnetLimits[0].Limit)

	require.Len(t, lim.SubnetRateLimiter.IPv6SubnetLimits, 2)
	assert.Equal(t, 56, lim.SubnetRateLimiter.IPv6SubnetLimits[0].PrefixLength)
	assert.Equal(t, rate.Limit{RPS: 4, Burst: 64}, lim.SubnetRateLimiter.IPv6SubnetLimits[0].Limit)
	assert.Equal(t, 48, lim.SubnetRateLimiter.IPv6SubnetLimits[1].PrefixLength)
	assert.Equal(t, rate.Limit{RPS: 4 * 8, Burst: 64 * 8}, lim.SubnetRateLimiter.IPv6SubnetLimits[1].Limit)

	assert.Equal(t, time.Minute, lim.SubnetRateLimiter.GracePeriod)
}

// TestValidateResourceManagerConfig_RejectsNonFiniteConnRate pins the knob that silently disabled
// itself. connRatePerSec is a float64 out of yaml, so `.nan` is representable, and NaN fails every
// ordering comparison: it slips past the non-negative check, defeats the paired check because
// false != false, and then fails `> 0` where the limiter is attached — leaving no rate limiter at
// all, which is the exact silent no-op the validator exists to prevent.
func TestValidateResourceManagerConfig_RejectsNonFiniteConnRate(t *testing.T) {
	t.Parallel()

	for name, rate := range map[string]float64{
		"NaN":               math.NaN(),
		"positive infinity": math.Inf(1),
		"negative infinity": math.Inf(-1),
	} {
		t.Run(name, func(t *testing.T) {
			err := libp2p.ValidateResourceManagerConfig(config.ResourceManagerConfig{
				Strategy:        config.ResourceManagerStrategyScaled,
				ScaledMemoryMiB: 4096,
				ConnRatePerSec:  rate,
				ConnRateBurst:   10,
			})

			require.Error(t, err, "a non-finite connRatePerSec must be rejected, not silently ignored")
		})
	}
}

// TestValidateResourceManagerConfig_RejectsSubnetLimitsThatOverflowTheAggregate guards the /48
// aggregate, which connLimitsPerSubnetV6 derives as 8x the /56 cap. An unbounded input past
// MaxInt/8 wraps negative, turning the aggregate that actually matters against a provider-wide
// Sybil spread into an unbounded one.
func TestValidateResourceManagerConfig_RejectsSubnetLimitsThatOverflowTheAggregate(t *testing.T) {
	t.Parallel()

	for name, rmCfg := range map[string]config.ResourceManagerConfig{
		"ipv6 subnet cap": {
			Strategy:              config.ResourceManagerStrategyScaled,
			ScaledMemoryMiB:       4096,
			MaxConnsPerIPv6Subnet: math.MaxInt32,
		},
		"conn rate burst": {
			Strategy:        config.ResourceManagerStrategyScaled,
			ScaledMemoryMiB: 4096,
			ConnRatePerSec:  16,
			ConnRateBurst:   math.MaxInt32,
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := libp2p.ValidateResourceManagerConfig(rmCfg)

			require.Error(t, err)
		})
	}
}

// TestValidateResourceManagerConfig_AcceptsFiniteValues keeps the guards above from being satisfied
// by a validator that simply rejects everything.
func TestValidateResourceManagerConfig_AcceptsFiniteValues(t *testing.T) {
	t.Parallel()

	err := libp2p.ValidateResourceManagerConfig(config.ResourceManagerConfig{
		Strategy:              config.ResourceManagerStrategyScaled,
		ScaledMemoryMiB:       4096,
		MaxConnsPerIPv4:       256,
		MaxConnsPerIPv6Subnet: 256,
		ConnRatePerSec:        16,
		ConnRateBurst:         32,
	})

	require.Nil(t, err)
}

func TestValidateDirectSendConfig_RejectsNegativeStreamCaps(t *testing.T) {
	t.Parallel()

	for name, dsCfg := range map[string]config.DirectSendConfig{
		"negative per-peer cap":                 {MaxInboundStreamsPerPeer: -1},
		"negative node-wide cap":                {MaxInboundStreamsTotal: -1},
		"negative replay cache cap":             {MaxSeenMessages: -1},
		"replay cache cap below one peer share": {MaxSeenMessages: 63},
	} {
		t.Run(name, func(t *testing.T) {
			err := libp2p.ValidateDirectSendConfig(dsCfg)

			require.Error(t, err, "a negative inbound stream cap must be rejected, not silently ignored")
		})
	}
}

func TestValidateDirectSendConfig_AcceptsUnsetAndPositiveStreamCaps(t *testing.T) {
	t.Parallel()

	require.Nil(t, libp2p.ValidateDirectSendConfig(config.DirectSendConfig{}))
	require.Nil(t, libp2p.ValidateDirectSendConfig(config.DirectSendConfig{
		MaxInboundStreamsPerPeer: 8,
		MaxInboundStreamsTotal:   1024,
		MaxSeenMessages:          4096,
	}))
	require.Nil(t, libp2p.ValidateDirectSendConfig(config.DirectSendConfig{MaxSeenMessages: 64}),
		"exactly one peer share is the smallest honest cap and must be accepted")
}
