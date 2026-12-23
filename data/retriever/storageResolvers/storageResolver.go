package storageResolvers

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/data/endProcess"
	"github.com/klever-io/klever-go/data/retriever"
	"github.com/klever-io/klever-go/network/p2p"
	"github.com/klever-io/klever-go/storage"
)

type storageResolver struct {
	messenger                retriever.MessageHandler
	responseTopicName        string
	manualEpochStartNotifier retriever.ManualEpochStartNotifier
	chanGracefullyClose      chan endProcess.ArgEndProcess
	mutSignaled              sync.Mutex
	signaled                 bool
	delayBeforeGracefulClose time.Duration
}

// ProcessReceivedMessage does nothing, won't be able to process network requests
func (sr *storageResolver) ProcessReceivedMessage(_ p2p.MessageP2P, _ core.PeerID) error {
	return nil
}

// SetResolverDebugHandler returns nil, no debugging associated to this implementation
func (sr *storageResolver) SetResolverDebugHandler(_ retriever.ResolverDebugHandler) error {
	return nil
}

// SetNumPeersToQuery does nothing
func (sr *storageResolver) SetNumPeersToQuery(_ int, _ int) {
}

// NumPeersToQuery returns (0, 0) tuple as it won't request any connected peer
func (sr *storageResolver) NumPeersToQuery() (int, int) {
	return 0, 0
}

func (sr *storageResolver) sendToSelf(buffToSend []byte) error {
	return sr.messenger.SendToConnectedPeer(sr.responseTopicName, buffToSend, sr.messenger.ID())
}

// signalGracefullyClose ends the import after a lookup failed with cause. A cause that reports an
// import source database that could not be read (its path could not be checked, it could not be
// opened, or a read failed after it opened), or that has more blocks than could be found, ends it
// as failed, any other as complete.
func (sr *storageResolver) signalGracefullyClose(cause error) {
	sr.mutSignaled.Lock()
	defer sr.mutSignaled.Unlock()

	if sr.signaled {
		return
	}

	sr.signaled = true
	go sr.asyncCallGracefullyClose(cause)
}

func (sr *storageResolver) asyncCallGracefullyClose(cause error) {
	crtEpoch := sr.manualEpochStartNotifier.CurrentEpoch()

	argEndProcess := endProcess.ArgEndProcess{
		Reason: core.ImportComplete,
		Description: fmt.Sprintf("import ended because data from epochs %d or %d does not exist",
			crtEpoch-1, crtEpoch),
	}
	if errors.Is(cause, storage.ErrImportSourceUnreadable) || errors.Is(cause, storage.ErrImportSourceIncomplete) {
		argEndProcess = endProcess.ArgEndProcess{
			Reason:      core.ImportFailed,
			Description: "import stopped: " + cause.Error(),
		}
	}

	time.Sleep(sr.delayBeforeGracefulClose)

	select {
	case sr.chanGracefullyClose <- argEndProcess:
	default:
		log.Debug("storageResolver.RequestDataFromHash: could not wrote on the end chan")
	}
}
