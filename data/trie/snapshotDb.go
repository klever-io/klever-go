package trie

import (
	"sync"

	"github.com/klever-io/klever-go/data"
)

// snapshotDb is one snapshot database. A snapshot the storage manager owns knows the directory it
// lives in, so it is removed from there whatever the ids of the other snapshots are.
type snapshotDb struct {
	data.DBWriteCacher
	numReferences   uint32
	shouldBeRemoved bool
	removed         bool
	// directoryRemoved is true once the db was closed and the deletion of its directory started
	directoryRemoved bool
	path             string
	mutex            sync.RWMutex
}

// DecreaseNumReferences decreases the num references counter
func (s *snapshotDb) DecreaseNumReferences() {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	if s.numReferences > 0 {
		s.numReferences--
	}

	s.removeIfUnused()
}

// removeIfUnused removes the db when it is marked for removal and nobody uses it: it closes the db
// and, if that worked, has its directory deleted in the background. It is tried once. A db with no
// directory of its own, such as the one that wraps the main database, is never removed. The caller
// holds the mutex.
func (s *snapshotDb) removeIfUnused() {
	if !s.shouldBeRemoved || s.removed || s.numReferences > 0 {
		return
	}
	if s.path == "" {
		return
	}

	s.removed = true
	s.directoryRemoved = removeSnapshot(s.DBWriteCacher, s.path)
}

// IncreaseNumReferences increases the num references counter
func (s *snapshotDb) IncreaseNumReferences() {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	s.numReferences++
}

// MarkForRemoval marks the current db for removal. The db is removed right away when it is not in use,
// and otherwise when the numReferences counter reaches 0
func (s *snapshotDb) MarkForRemoval() {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	s.shouldBeRemoved = true
	if s.numReferences > 0 {
		log.Debug("trie snapshot db is still in use, and is removed once it is not", "path", s.path)
	}
	s.removeIfUnused()
}

// SetPath sets the db path
func (s *snapshotDb) SetPath(path string) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	s.path = path
}

// IsInUse returns true if the numReferences counter is greater than 0
func (s *snapshotDb) IsInUse() bool {
	s.mutex.RLock()
	defer s.mutex.RUnlock()

	return s.numReferences > 0
}
