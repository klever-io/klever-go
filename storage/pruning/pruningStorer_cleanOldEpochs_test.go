package pruning_test

import (
	"fmt"
	"sync"
	"testing"

	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/storage/memorydb"
	"github.com/klever-io/klever-go/storage/pruning"
	"github.com/stretchr/testify/require"
)

// destroyCounter counts the DestroyClosed calls made on the persisters it wraps.
type destroyCounter struct {
	mut   sync.Mutex
	count int
}

func (dc *destroyCounter) destroyed() int {
	dc.mut.Lock()
	defer dc.mut.Unlock()

	return dc.count
}

type countingPersister struct {
	storage.Persister
	counter *destroyCounter
}

func (cp *countingPersister) DestroyClosed() error {
	cp.counter.mut.Lock()
	cp.counter.count++
	cp.counter.mut.Unlock()

	return cp.Persister.DestroyClosed()
}

// newImportSourceStorerArgs mirrors the pruning storers import-db opens over the
// import source: numOfActivePersisters forced equal to numOfEpochsToKeep,
// shallow persisters for every older epoch (DbLookupExtensions), opened at an
// epoch that already has older epochs on disk.
func newImportSourceStorerArgs(cleanOldEpochsData bool, counter *destroyCounter) *pruning.StorerArgs {
	args := getDefaultArgs()
	args.CleanOldEpochsData = cleanOldEpochsData
	args.StartingEpoch = 5
	args.NumOfEpochsToKeep = 3
	args.NumOfActivePersisters = 3
	args.EnabledDbLookupExtensions = true
	args.PathManager = &mock.PathManagerStub{PathForEpochCalled: func(epoch uint32, identifier string) string {
		return fmt.Sprintf("Epoch_%d/%s", epoch, identifier)
	}}
	args.PersisterFactory = &mock.PersisterFactoryStub{
		CreateCalled: func(path string) (storage.Persister, error) {
			return &countingPersister{Persister: memorydb.New(), counter: counter}, nil
		},
		CreateDisabledCalled: func() storage.Persister {
			return &countingPersister{Persister: memorydb.New(), counter: counter}
		},
	}

	return args
}

func TestPruningStorer_ChangeEpochPastTheCurrentOneDestroysOldEpochsWhenCleaningIsOn(t *testing.T) {
	t.Parallel()

	counter := &destroyCounter{}
	ps, err := pruning.NewPruningStorer(newImportSourceStorerArgs(true, counter))
	require.NoError(t, err)

	require.NoError(t, ps.ChangeEpochSimple(6))

	require.Positive(t, counter.destroyed(), "with cleaning on, moving past the current epoch destroys the oldest epochs")
}

func TestPruningStorer_ChangeEpochPastTheCurrentOneDestroysNothingWhenCleaningIsOff(t *testing.T) {
	t.Parallel()

	counter := &destroyCounter{}
	ps, err := pruning.NewPruningStorer(newImportSourceStorerArgs(false, counter))
	require.NoError(t, err)

	require.NoError(t, ps.ChangeEpochSimple(6))
	require.NoError(t, ps.ChangeEpochSimple(7))

	require.Zero(t, counter.destroyed(), "with cleaning off, no epoch of the import source may be destroyed")
}
