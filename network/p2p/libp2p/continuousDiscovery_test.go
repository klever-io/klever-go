package libp2p_test

import (
	"testing"
	"time"

	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/network/p2p/libp2p"
	"github.com/multiformats/go-multiaddr"
	"github.com/stretchr/testify/require"
)

func TestContinuousDiscoverer_NodeWithoutPeersReconnectsAtThresholdZero(t *testing.T) {
	if testing.Short() {
		t.Skip("this test opens real TCP connections")
	}

	seederArgs := createKadDhtNetworkArgs(config.KadDhtTypeContinuous, nil)
	seeder, err := libp2p.NewNetworkMessenger(seederArgs)
	require.NoError(t, err)
	defer func() { _ = seeder.Close() }()
	require.NoError(t, seeder.Bootstrap())

	seederAddress := getConnectableAddress(seeder)
	parsedAddress, err := multiaddr.NewMultiaddr(seederAddress)
	require.NoError(t, err)
	seederPort, err := parsedAddress.ValueForProtocol(multiaddr.P_TCP)
	require.NoError(t, err)

	nodeArgs := createKadDhtNetworkArgs(config.KadDhtTypeContinuous, []string{seederAddress})
	require.Zero(t, nodeArgs.P2pConfig.Node.ThresholdMinConnectedPeers)
	node, err := libp2p.NewNetworkMessenger(nodeArgs)
	require.NoError(t, err)
	defer func() { _ = node.Close() }()
	require.NoError(t, node.Bootstrap())

	seederID := seeder.ID()
	require.Eventually(t, func() bool { return node.IsConnected(seederID) }, 5*time.Second, 50*time.Millisecond)

	require.NoError(t, seeder.Close())
	require.Eventually(t, func() bool { return len(node.ConnectedPeers()) == 0 }, 5*time.Second, 50*time.Millisecond)
	// long enough for a few dials to fail, so the reconnection also has to get past libp2p's dial backoff
	time.Sleep(4 * time.Second)

	seederArgs.P2pConfig.Node.Port = seederPort
	restartedSeeder, err := libp2p.NewNetworkMessenger(seederArgs)
	require.NoError(t, err)
	defer func() { _ = restartedSeeder.Close() }()
	require.Equal(t, seederID, restartedSeeder.ID())
	require.NoError(t, restartedSeeder.Bootstrap())

	require.Eventually(t, func() bool { return node.IsConnected(seederID) }, 5*time.Second, 50*time.Millisecond,
		"the node should have dialed the restarted seeder")
}
