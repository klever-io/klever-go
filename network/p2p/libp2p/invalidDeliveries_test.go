package libp2p

import (
	"fmt"
	"testing"
	"time"

	"github.com/klever-io/klever-go/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestInvalidDeliveries(maxPeers int) (*invalidDeliveries, *time.Time) {
	now := time.Unix(1000, 0)

	return newInvalidDeliveries(maxPeers, func() time.Time { return now }), &now
}

func TestInvalidDeliveries_EscalatesAtTheLimitAndRestarts(t *testing.T) {
	t.Parallel()

	id, _ := newTestInvalidDeliveries(10)
	for round := 0; round < 2; round++ {
		for i := 1; i < maxInvalidDeliveries; i++ {
			require.False(t, id.strike("relay"), "delivery %d", i)
		}
		require.False(t, id.strike("other"), "peers are counted apart")
		require.True(t, id.strike("relay"))
	}
}

func TestInvalidDeliveries_WindowExpiryForgetsThePeer(t *testing.T) {
	t.Parallel()

	id, now := newTestInvalidDeliveries(10)
	for i := 1; i < maxInvalidDeliveries; i++ {
		require.False(t, id.strike("relay"))
	}

	*now = now.Add(invalidDeliveriesWindow)
	assert.False(t, id.strike("relay"))
	assert.Equal(t, 1, len(id.peers))
	assert.Equal(t, 1, id.byStart.Len())
}

func TestInvalidDeliveries_IsBounded(t *testing.T) {
	t.Parallel()

	const maxPeers = 3
	id, _ := newTestInvalidDeliveries(maxPeers)
	for i := 0; i < 10; i++ {
		id.strike(core.PeerID(fmt.Sprintf("peer-%d", i)))
	}

	assert.Equal(t, maxPeers, len(id.peers))
	assert.Equal(t, maxPeers, id.byStart.Len())
	assert.Contains(t, id.peers, core.PeerID("peer-9"))
	assert.NotContains(t, id.peers, core.PeerID("peer-0"))
}
