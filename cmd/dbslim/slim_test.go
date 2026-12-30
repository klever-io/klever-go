package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/process/block/bootstrapStorage"
	"github.com/klever-io/klever-go/crypto/hashing"
	hashingFactory "github.com/klever-io/klever-go/crypto/hashing/factory"
	"github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/trie"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/storage/leveldb"
	"github.com/klever-io/klever-go/tools/marshal"
	"github.com/klever-io/klever-go/tools/typeConverters/uint64ByteSlice"
	"github.com/stretchr/testify/require"
)

const (
	testBlocks   = 30
	testAccounts = 200
)

type fixture struct {
	t           *testing.T
	source      string
	marshalizer marshal.Marshalizer
	hasher      hashing.Hasher
	roots       [][]byte
	dataRoot    []byte
}

func (f *fixture) openDB(parts ...string) *leveldb.SerialDB {
	db, err := leveldb.NewSerialDB(filepath.Join(append([]string{f.source}, parts...)...), 1, 1000, 10)
	require.NoError(f.t, err)
	return db
}

func (f *fixture) put(db *leveldb.SerialDB, key []byte, value interface{}) {
	raw, isRaw := value.([]byte)
	if !isRaw {
		var err error
		raw, err = f.marshalizer.Marshal(value)
		require.NoError(f.t, err)
	}
	require.NoError(f.t, db.Put(key, raw))
}

func (f *fixture) address(i int) []byte {
	return f.hasher.Compute(fmt.Sprintf("account %d", i))
}

// newFixture writes a database whose accounts trie changes in every block and is never pruned
func newFixture(t *testing.T) *fixture {
	f := &fixture{t: t, source: filepath.Join(t.TempDir(), "108"), marshalizer: &marshal.ProtoMarshalizer{}}
	var err error
	f.hasher, err = hashingFactory.NewHasher("blake2b")
	require.NoError(t, err)

	mainDB := f.openDB(staticDir, accountsTrieDir, mainDBDir)
	tsm, err := trie.NewTrieStorageManagerWithoutPruning(mainDB)
	require.NoError(t, err)

	dataTrie, err := trie.NewTrie(tsm, f.marshalizer, f.hasher, 5)
	require.NoError(t, err)
	for i := 0; i < 50; i++ {
		require.NoError(t, dataTrie.Update(f.hasher.Compute(fmt.Sprintf("slot %d", i)), []byte("contract storage")))
	}
	require.NoError(t, dataTrie.Commit())
	f.dataRoot, err = dataTrie.RootHash()
	require.NoError(t, err)

	accounts, err := trie.NewTrie(tsm, f.marshalizer, f.hasher, 5)
	require.NoError(t, err)
	require.NoError(t, accounts.Update(f.hasher.Compute("code"), []byte{0xff, 0xff, 0xff}))

	blocks := f.openDB(epochPrefix+"0", blocksDir)
	boot := f.openDB(epochPrefix+"0", bootstrapDir)
	metrics := f.openDB(staticDir, metricsDir)
	converter := uint64ByteSlice.NewBigEndianConverter()

	for n := 1; n <= testBlocks; n++ {
		for i := 0; i < testAccounts; i++ {
			account := &state.UserAccountData{Address: f.address(i), Balance: int64(n*1000 + i)}
			if i == 0 {
				account.RootHash = f.dataRoot
			}
			raw, errMarshal := f.marshalizer.Marshal(account)
			require.NoError(t, errMarshal)
			require.NoError(t, accounts.Update(account.Address, raw))
		}
		require.NoError(t, accounts.Commit())
		root, errRoot := accounts.RootHash()
		require.NoError(t, errRoot)
		f.roots = append(f.roots, root)

		hash := f.hasher.Compute(fmt.Sprintf("block %d", n))
		f.put(blocks, hash, &block.Block{Header: &block.BlockHeader{Nonce: uint64(n), TrieRoot: root}})
		f.put(boot, []byte(strconv.Itoa(n)), &bootstrapStorage.BootstrapData{
			LastHeader: &bootstrapStorage.BootstrapHeaderInfo{Nonce: uint64(n), Hash: hash},
			LastSlot:   int64(n - 1),
		})
		f.put(metrics, converter.ToByteSlice(uint64(n)), []byte("metrics"))
	}
	f.put(boot, []byte(core.HighestSlotFromBootStorage), &bootstrapStorage.SlotNum{Num: testBlocks})
	f.put(metrics, []byte(core.LastNonceKeyMetricsStorage), converter.ToByteSlice(testBlocks))

	for _, db := range []*leveldb.SerialDB{mainDB, blocks, boot, metrics} {
		require.NoError(t, db.Close())
	}
	for _, id := range []string{"9", "10", "11"} {
		require.NoError(t, f.openDB(staticDir, accountsTrieDir, snapshotDir, id).Close())
	}
	for _, name := range []string{accountsTrieDir, "PeerAccountsTrie"} {
		require.NoError(t, f.openDB(staticDir, name, evictionDir).Close())
	}
	require.NoError(t, f.openDB(staticDir, "PeerAccountsTrie", mainDBDir).Close())

	return f
}

func (f *fixture) slimmer(keepRoots int) *slimmer {
	return &slimmer{
		source:      f.source,
		output:      filepath.Join(f.t.TempDir(), "slim"),
		keepRoots:   keepRoots,
		keepMetrics: 5,
		marshalizer: f.marshalizer,
		hasher:      f.hasher,
		logf:        f.t.Logf,
	}
}

func (f *fixture) removeNode(hash []byte) {
	db := f.openDB(staticDir, accountsTrieDir, mainDBDir)
	require.NoError(f.t, db.Remove(hash))
	require.NoError(f.t, db.Close())
}

func fingerprint(t *testing.T, dir string) map[string][32]byte {
	files := make(map[string][32]byte)
	require.NoError(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		content, errRead := os.ReadFile(path) // #nosec G122 - the test owns this directory
		files[path] = sha256.Sum256(content)
		return errRead
	}))
	return files
}

func countKeys(t *testing.T, path string) int {
	db, err := leveldb.NewReadOnlyDB(path, 10)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	count := 0
	db.RangeKeys(func(_, _ []byte) bool {
		count++
		return true
	})
	return count
}

func requireNoOutput(t *testing.T, s *slimmer) {
	require.NoDirExists(t, s.output)
	require.NoDirExists(t, s.output+partialSuffix)
}

func TestSlim_KeepsRecentStateAndHistory(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	before := fingerprint(t, f.source)
	s := f.slimmer(3)
	require.NoError(t, s.run())
	require.Equal(t, before, fingerprint(t, f.source), "the source must not change")

	mainDB := filepath.Join(staticDir, accountsTrieDir, mainDBDir)
	out, err := leveldb.NewSerialDB(filepath.Join(s.output, mainDB), 1, 1000, 10)
	require.NoError(t, err)
	tsm, err := trie.NewTrieStorageManagerWithoutPruning(out)
	require.NoError(t, err)
	empty, err := trie.NewTrie(tsm, f.marshalizer, f.hasher, 5)
	require.NoError(t, err)

	// the node's own trie code reads every kept state
	for n := testBlocks - 2; n <= testBlocks; n++ {
		recreated, errRecreate := empty.Recreate(f.roots[n-1])
		require.NoError(t, errRecreate)
		for i := 0; i < testAccounts; i++ {
			raw, errGet := recreated.Get(f.address(i))
			require.NoError(t, errGet)
			account := &state.UserAccountData{}
			require.NoError(t, f.marshalizer.Unmarshal(account, raw))
			require.Equal(t, int64(n*1000+i), account.Balance)
		}
	}
	contract, err := empty.Recreate(f.dataRoot)
	require.NoError(t, err)
	value, err := contract.Get(f.hasher.Compute("slot 49"))
	require.NoError(t, err)
	require.Equal(t, []byte("contract storage"), value)
	_, err = out.Get(f.roots[0])
	require.ErrorIs(t, err, storage.ErrKeyNotFound)
	require.NoError(t, out.Close())

	require.Less(t, countKeys(t, filepath.Join(s.output, mainDB)), countKeys(t, filepath.Join(f.source, mainDB))/5)
	require.Equal(t, testBlocks, countKeys(t, filepath.Join(s.output, epochPrefix+"0", blocksDir)))
	require.Equal(t, 5+1, countKeys(t, filepath.Join(s.output, staticDir, metricsDir)))

	require.NoDirExists(t, filepath.Join(s.output, staticDir, accountsTrieDir, evictionDir))
	require.NoDirExists(t, filepath.Join(s.output, staticDir, "PeerAccountsTrie", evictionDir))
	require.DirExists(t, filepath.Join(s.output, staticDir, "PeerAccountsTrie", mainDBDir))
	ids, err := numberedDirs(filepath.Join(s.output, staticDir, accountsTrieDir, snapshotDir), "")
	require.NoError(t, err)
	require.Equal(t, []uint64{11}, ids)
}

func TestSlim_SkipsOlderStateTheSourceNoLongerHolds(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.removeNode(f.roots[testBlocks-2])
	s := f.slimmer(3)
	require.NoError(t, s.run())

	out, err := leveldb.NewReadOnlyDB(filepath.Join(s.output, staticDir, accountsTrieDir, mainDBDir), 10)
	require.NoError(t, err)
	defer func() { _ = out.Close() }()
	require.NoError(t, out.Has(f.roots[testBlocks-1]))
	require.ErrorIs(t, out.Has(f.roots[testBlocks-2]), storage.ErrKeyNotFound)
	require.NoError(t, out.Has(f.roots[testBlocks-3]))
}

func TestSlim_FailsWhenTheLatestStateIsIncomplete(t *testing.T) {
	t.Parallel()

	for name, missing := range map[string]func(f *fixture) []byte{
		"accounts root": func(f *fixture) []byte { return f.roots[testBlocks-1] },
		"data trie":     func(f *fixture) []byte { return f.dataRoot },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.removeNode(missing(f))
			s := f.slimmer(1)
			require.ErrorIs(t, s.run(), storage.ErrKeyNotFound)
			requireNoOutput(t, s)
		})
	}
}

func TestSlim_FailsOnACorruptNode(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	db := f.openDB(staticDir, accountsTrieDir, mainDBDir)
	require.NoError(t, db.Put(f.dataRoot, []byte("corrupt")))
	require.NoError(t, db.Close())

	s := f.slimmer(1)
	require.ErrorIs(t, s.run(), trie.ErrNodeHashMismatch)
	requireNoOutput(t, s)
}

func TestSlim_RefusesASourceInUse(t *testing.T) {
	t.Parallel()

	for _, dir := range []string{filepath.Join(staticDir, accountsTrieDir, mainDBDir), filepath.Join(epochPrefix+"0", blocksDir)} {
		t.Run(dir, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			db := f.openDB(dir)
			s := f.slimmer(1)
			require.Error(t, s.run())
			requireNoOutput(t, s)
			require.NoError(t, db.Close())
		})
	}
}

func TestSlim_RefusesUnsafePaths(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	inside := f.slimmer(1)
	inside.output = filepath.Join(f.source, "slim")
	require.ErrorIs(t, inside.run(), errNestedPaths)

	same := f.slimmer(1)
	same.output = f.source
	require.ErrorIs(t, same.run(), errNestedPaths)

	existing := f.slimmer(1)
	require.NoError(t, os.Mkdir(existing.output, 0o700))
	require.ErrorIs(t, existing.run(), errOutputExists)

	leftover := f.slimmer(1)
	require.NoError(t, os.Mkdir(leftover.output+partialSuffix, 0o700))
	require.ErrorIs(t, leftover.run(), errOutputExists)
	require.DirExists(t, leftover.output+partialSuffix)
}

// A data trie can hold the same nodes as the accounts trie. Reaching them there first must not hide the data
// tries of the accounts they stand for.
func TestCopyState_FollowsAccountsAlsoStoredInADataTrie(t *testing.T) {
	t.Parallel()

	hasher, err := hashingFactory.NewHasher("blake2b")
	require.NoError(t, err)
	marshalizer := &marshal.ProtoMarshalizer{}
	db, err := leveldb.NewSerialDB(filepath.Join(t.TempDir(), "source"), 1, 1000, 10)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	tsm, err := trie.NewTrieStorageManagerWithoutPruning(db)
	require.NoError(t, err)

	type entry struct{ key, value []byte }
	commit := func(entries ...entry) []byte {
		tr, errTrie := trie.NewTrie(tsm, marshalizer, hasher, 5)
		require.NoError(t, errTrie)
		for _, e := range entries {
			require.NoError(t, tr.Update(e.key, e.value))
		}
		require.NoError(t, tr.Commit())
		root, errTrie := tr.RootHash()
		require.NoError(t, errTrie)
		return root
	}
	account := func(key []byte, dataRoot []byte) entry {
		raw, errMarshal := marshalizer.Marshal(&state.UserAccountData{Address: key, RootHash: dataRoot})
		require.NoError(t, errMarshal)
		return entry{key, raw}
	}

	dataRoot := commit(entry{bytes.Repeat([]byte{0x33}, 32), []byte("contract storage")})
	first := account(bytes.Repeat([]byte{0x11}, 32), dataRoot)
	second := account(append([]byte{0x12}, first.key[1:]...), nil)
	// walked before the other two, and its data trie holds their leaves
	copycat := account(make([]byte, 32), commit(first, second))

	all := recentBlock{nonce: 1, root: commit(copycat, first, second)}
	copycatOnly := recentBlock{nonce: 2, root: commit(copycat)}

	for name, blocks := range map[string][]recentBlock{
		"in the same state": {all},
		"in an older state": {copycatOnly, all},
	} {
		t.Run(name, func(t *testing.T) {
			s := &slimmer{marshalizer: marshalizer, hasher: hasher, logf: t.Logf}
			output := filepath.Join(t.TempDir(), "out")
			copied, errCopy := s.copyState(db, output, blocks)
			require.NoError(t, errCopy)
			require.NoError(t, s.verifyState(output, copied))

			out, errOpen := leveldb.NewReadOnlyDB(output, 10)
			require.NoError(t, errOpen)
			defer func() { _ = out.Close() }()
			_, errGet := out.Get(dataRoot)
			require.NoError(t, errGet, "the data trie of an account is missing")
		})
	}
}
