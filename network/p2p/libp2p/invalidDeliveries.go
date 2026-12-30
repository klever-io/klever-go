package libp2p

import (
	"container/list"
	"sync"
	"time"

	"github.com/klever-io/klever-go/core"
)

const (
	// maxInvalidDeliveries is how many malformed messages authored by others a connected peer may
	// deliver within invalidDeliveriesWindow before it is blacklisted itself
	maxInvalidDeliveries    = 10
	invalidDeliveriesWindow = 10 * time.Minute
	// maxInvalidDeliveriesPeers bounds the tracked peers. Only connected peers are tracked, so
	// reaching it takes that many connections within one window.
	maxInvalidDeliveriesPeers = 4096
)

// invalidDeliveries counts, per connected peer, the malformed messages it delivered on behalf of
// another originator. The deliverer did not author those bytes, so a single one is no proof
// against it, while a peer that keeps delivering them does not validate what it forwards.
//
// The window is fixed: it opens at a peer's first delivery and does not slide. A peer can therefore
// deliver up to 2*maxInvalidDeliveries-3 messages back to back around the end of a window without
// being blacklisted, which still bounds its rate.
//
// Every delivery counts, also when its originator is already blacklisted: otherwise a peer could
// flood this node at no cost with messages signed by one blacklisted identity. The price is that
// maxInvalidDeliveries messages still blacklist a relay without a validator. This version is never
// such a relay, but a node on an older one is while it bootstraps.
type invalidDeliveries struct {
	mut      sync.Mutex
	now      func() time.Time
	maxPeers int
	peers    map[core.PeerID]*list.Element // *deliveryStrikes
	byStart  *list.List                    // front is the oldest window
}

type deliveryStrikes struct {
	pid   core.PeerID
	count int
	start time.Time
}

func newInvalidDeliveries(maxPeers int, now func() time.Time) *invalidDeliveries {
	return &invalidDeliveries{
		now:      now,
		maxPeers: maxPeers,
		peers:    make(map[core.PeerID]*list.Element),
		byStart:  list.New(),
	}
}

// strike records one malformed delivery and returns true when the peer used up its allowance for
// the current window. The peer's count restarts afterwards.
func (id *invalidDeliveries) strike(pid core.PeerID) bool {
	id.mut.Lock()
	defer id.mut.Unlock()

	now := id.now()
	id.dropExpired(now)

	el := id.peers[pid]
	if el == nil {
		if len(id.peers) >= id.maxPeers {
			id.remove(id.byStart.Front())
		}
		el = id.byStart.PushBack(&deliveryStrikes{pid: pid, start: now})
		id.peers[pid] = el
	}

	strikes := el.Value.(*deliveryStrikes)
	strikes.count++
	if strikes.count < maxInvalidDeliveries {
		return false
	}

	id.remove(el)

	return true
}

// dropExpired removes the windows that ended. The list is in start order, so it stops at the first
// live one.
func (id *invalidDeliveries) dropExpired(now time.Time) {
	for el := id.byStart.Front(); el != nil; el = id.byStart.Front() {
		if now.Sub(el.Value.(*deliveryStrikes).start) < invalidDeliveriesWindow {
			return
		}
		id.remove(el)
	}
}

func (id *invalidDeliveries) remove(el *list.Element) {
	id.byStart.Remove(el)
	delete(id.peers, el.Value.(*deliveryStrikes).pid)
}
