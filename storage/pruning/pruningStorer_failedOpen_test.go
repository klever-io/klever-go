package pruning_test

import (
	"errors"
	"sync"
	"testing"

	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/storage/memorydb"
	"github.com/klever-io/klever-go/storage/pruning"
	"github.com/klever-io/klever-go/storage/storageUnit"
	"github.com/stretchr/testify/require"
)

// closeTrackingPersister records whether it was closed or destroyed.
type closeTrackingPersister struct {
	storage.Persister
	mut       sync.Mutex
	closed    bool
	destroyed bool
}

func (ctp *closeTrackingPersister) Close() error {
	ctp.mut.Lock()
	ctp.closed = true
	ctp.mut.Unlock()

	return ctp.Persister.Close()
}

func (ctp *closeTrackingPersister) Destroy() error {
	ctp.mut.Lock()
	ctp.destroyed = true
	ctp.mut.Unlock()

	return ctp.Persister.Destroy()
}

func (ctp *closeTrackingPersister) DestroyClosed() error {
	ctp.mut.Lock()
	ctp.destroyed = true
	ctp.mut.Unlock()

	return ctp.Persister.DestroyClosed()
}

// When an older epoch fails to open, the epochs a storer had already opened
// are closed, not left open and not destroyed: a storer that is never built
// holds no database open, and over the import source every epoch stays on disk.
func TestPruningStorer_FailedEpochOpenClosesTheEpochsAlreadyOpened(t *testing.T) {
	t.Parallel()

	errOpen := errors.New("damaged epoch")
	opened := make([]*closeTrackingPersister, 0)

	args := getDefaultArgs()
	args.StartingEpoch = 5
	args.NumOfEpochsToKeep = 3
	args.NumOfActivePersisters = 3
	args.PersisterFactory = &mock.PersisterFactoryStub{
		CreateCalled: func(path string) (storage.Persister, error) {
			// epochs open from the newest down: 5 and 4 open, 3 fails
			if len(opened) == 2 {
				return nil, errOpen
			}
			persister := &closeTrackingPersister{Persister: memorydb.New()}
			opened = append(opened, persister)

			return persister, nil
		},
	}

	ps, err := pruning.NewPruningStorer(args)
	require.Nil(t, ps)
	require.ErrorIs(t, err, errOpen)

	require.Len(t, opened, 2)
	for _, persister := range opened {
		require.True(t, persister.closed, "an epoch opened before the failure is left open")
		require.False(t, persister.destroyed, "an epoch opened before the failure is destroyed")
	}
}

// When the bloom filter cannot be built after the epochs were opened, they are
// closed, with pruning on (epochs kept by epoch) and off (one persister).
func TestPruningStorer_FailedBloomFilterClosesTheEpochsAlreadyOpened(t *testing.T) {
	t.Parallel()

	for _, pruningEnabled := range []bool{true, false} {
		opened := make([]*closeTrackingPersister, 0)

		args := getDefaultArgs()
		args.PruningEnabled = pruningEnabled
		args.StartingEpoch = 5
		args.NumOfEpochsToKeep = 3
		args.NumOfActivePersisters = 2
		args.BloomFilterConf = storageUnit.BloomConfig{Size: 2048, HashFunc: []storageUnit.HasherType{"not a hasher"}}
		args.PersisterFactory = &mock.PersisterFactoryStub{
			CreateCalled: func(path string) (storage.Persister, error) {
				persister := &closeTrackingPersister{Persister: memorydb.New()}
				opened = append(opened, persister)

				return persister, nil
			},
		}

		ps, err := pruning.NewPruningStorer(args)
		require.Nil(t, ps)
		require.Error(t, err)

		require.NotEmpty(t, opened)
		for _, persister := range opened {
			require.True(t, persister.closed, "pruning enabled %v: an epoch opened before the failure is left open", pruningEnabled)
			require.False(t, persister.destroyed, "pruning enabled %v: an epoch opened before the failure is destroyed", pruningEnabled)
		}
	}
}
