package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/process/block/bootstrapStorage"
	"github.com/klever-io/klever-go/crypto/hashing"
	"github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/trie"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/storage/leveldb"
	"github.com/klever-io/klever-go/tools/marshal"
	"github.com/klever-io/klever-go/tools/typeConverters/uint64ByteSlice"
)

const (
	epochPrefix     = "Epoch_"
	staticDir       = "Static"
	accountsTrieDir = "AccountsTrie"
	mainDBDir       = "MainDB"
	snapshotDir     = "TrieSnapshot"
	evictionDir     = "EvictionWaitingList"
	metricsDir      = "StatusMetricsStorageDB"
	blocksDir       = "Blocks"
	bootstrapDir    = "BootstrapStorage"

	partialSuffix = ".partial"

	// epochsToSearch covers the recent blocks when each epoch has its own databases
	epochsToSearch = 3

	readMaxOpenFiles  = 500
	writeMaxOpenFiles = 100
	writeBatchSize    = 20000
	writeBatchDelay   = 2
)

var (
	errOutputExists    = errors.New("output already exists")
	errNestedPaths     = errors.New("source and output must not contain each other")
	errNotRegularFile  = errors.New("not a regular file or directory")
	errNoRecentBlock   = errors.New("the source holds no block to restart from")
	errVerifyMismatch  = errors.New("the output state differs from the source state")
	errInvalidKeepArgs = errors.New("the numbers of blocks and metrics to keep must be above 0")
)

type slimmer struct {
	source      string
	output      string
	keepRoots   int
	keepMetrics uint64
	marshalizer marshal.Marshalizer
	hasher      hashing.Hasher
	logf        func(format string, args ...interface{})

	dataTries  int
	codeLeaves int
}

type recentBlock struct {
	nonce uint64
	root  []byte
}

// run writes a slim copy of the source to the output. The source is only read. The output appears under its
// final name only once it is complete and its state was verified.
func (s *slimmer) run() (err error) {
	if s.keepRoots < 1 || s.keepMetrics < 1 {
		return errInvalidKeepArgs
	}
	err = s.checkPaths()
	if err != nil {
		return err
	}

	// held open until the end: its shared lock keeps a node from starting on the source meanwhile
	mainDB, err := leveldb.NewReadOnlyDB(filepath.Join(s.source, staticDir, accountsTrieDir, mainDBDir), readMaxOpenFiles)
	if err != nil {
		return fmt.Errorf("%w (is a node running on the source?)", err)
	}
	defer func() { _ = mainDB.Close() }()

	blocks, err := s.recentBlocks()
	if err != nil {
		return err
	}
	s.logf("latest block: nonce %d, state root %x", blocks[0].nonce, blocks[0].root)

	partial := s.output + partialSuffix
	err = os.Mkdir(partial, 0o700)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(partial))
		}
	}()

	err = s.copyTree("", partial)
	if err != nil {
		return err
	}
	err = s.copyMetrics(partial, blocks[0].nonce)
	if err != nil {
		return err
	}

	mainDBOut := filepath.Join(partial, staticDir, accountsTrieDir, mainDBDir)
	copied, err := s.copyState(mainDB, mainDBOut, blocks)
	if err != nil {
		return err
	}
	err = s.verifyState(mainDBOut, copied)
	if err != nil {
		return err
	}

	return os.Rename(partial, s.output)
}

func (s *slimmer) checkPaths() error {
	var err error
	s.source, err = filepath.EvalSymlinks(s.source)
	if err != nil {
		return err
	}
	s.source, err = filepath.Abs(s.source)
	if err != nil {
		return err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(filepath.Clean(s.output)))
	if err != nil {
		return err
	}
	parent, err = filepath.Abs(parent)
	if err != nil {
		return err
	}
	s.output = filepath.Join(parent, filepath.Base(filepath.Clean(s.output)))

	if isInside(s.source, s.output) || isInside(s.output, s.source) {
		return errNestedPaths
	}
	for _, path := range []string{s.output, s.output + partialSuffix} {
		_, err = os.Lstat(path)
		if err == nil {
			return fmt.Errorf("%w: %s", errOutputExists, path)
		}
		if !os.IsNotExist(err) {
			return err
		}
	}

	return nil
}

func isInside(dir string, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// recentBlocks returns the last blocks a restarting node may load, newest first, one per distinct state root
func (s *slimmer) recentBlocks() ([]recentBlock, error) {
	epochs, err := numberedDirs(s.source, epochPrefix)
	if err != nil {
		return nil, err
	}
	if len(epochs) > epochsToSearch {
		epochs = epochs[len(epochs)-epochsToSearch:]
	}

	var boot, headers newestFirst
	defer func() {
		boot.close()
		headers.close()
	}()
	for i := len(epochs) - 1; i >= 0; i-- {
		epochDir := filepath.Join(s.source, epochPrefix+strconv.FormatUint(epochs[i], 10))
		err = boot.open(filepath.Join(epochDir, bootstrapDir))
		if err != nil {
			return nil, err
		}
		err = headers.open(filepath.Join(epochDir, blocksDir))
		if err != nil {
			return nil, err
		}
	}

	slotBytes, err := boot.Get([]byte(core.HighestSlotFromBootStorage))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errNoRecentBlock, err)
	}
	highest := &bootstrapStorage.SlotNum{}
	err = s.marshalizer.Unmarshal(highest, slotBytes)
	if err != nil {
		return nil, err
	}

	blocks := make([]recentBlock, 0, s.keepRoots)
	seen := make(map[string]struct{})
	slot := highest.Num
	for i := 0; i < s.keepRoots && slot > 0; i++ {
		var found recentBlock
		var previousSlot int64
		found, previousSlot, err = s.loadRecentBlock(slot, boot, headers)
		if err != nil && len(blocks) == 0 {
			return nil, fmt.Errorf("%w: slot %d: %w", errNoRecentBlock, slot, err)
		}
		if errors.Is(err, storage.ErrKeyNotFound) {
			break
		}
		if err != nil {
			return nil, err
		}

		_, isKnown := seen[string(found.root)]
		if !isKnown {
			seen[string(found.root)] = struct{}{}
			blocks = append(blocks, found)
		}
		if previousSlot >= slot {
			break
		}
		slot = previousSlot
	}
	if len(blocks) == 0 {
		return nil, errNoRecentBlock
	}

	return blocks, nil
}

func (s *slimmer) loadRecentBlock(slot int64, boot newestFirst, headers newestFirst) (recentBlock, int64, error) {
	bootBytes, err := boot.Get([]byte(strconv.FormatInt(slot, 10)))
	if err != nil {
		return recentBlock{}, 0, err
	}
	bootData := &bootstrapStorage.BootstrapData{}
	err = s.marshalizer.Unmarshal(bootData, bootBytes)
	if err != nil {
		return recentBlock{}, 0, err
	}

	headerBytes, err := headers.Get(bootData.GetLastHeader().GetHash())
	if err != nil {
		return recentBlock{}, 0, err
	}
	header := &block.Block{}
	err = s.marshalizer.Unmarshal(header, headerBytes)
	if err != nil {
		return recentBlock{}, 0, err
	}

	return recentBlock{nonce: header.GetNonce(), root: header.GetTrieRoot()}, bootData.LastSlot, nil
}

// copyTree copies the source as it is, without the databases that are rebuilt or dropped
func (s *slimmer) copyTree(rel string, output string) error {
	dir := filepath.Join(s.source, rel)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}

	_, err = os.Stat(filepath.Join(dir, "CURRENT"))
	if err == nil {
		// refuses a damaged database, and one a node is still writing to
		db, errOpen := leveldb.NewReadOnlyDB(dir, readMaxOpenFiles)
		if errOpen != nil {
			return errOpen
		}
		defer func() { _ = db.Close() }()
		s.logf("copying %s", rel)
	}

	newestSnapshot := ""
	if filepath.Base(rel) == snapshotDir {
		ids, errIDs := numberedDirs(dir, "")
		if errIDs != nil {
			return errIDs
		}
		if len(ids) > 0 {
			newestSnapshot = strconv.FormatUint(ids[len(ids)-1], 10)
		}
	}

	for _, entry := range entries {
		relEntry := filepath.Join(rel, entry.Name())
		if s.isLeftOut(relEntry) || (newestSnapshot != "" && entry.Name() != newestSnapshot) {
			s.logf("leaving out %s", relEntry)
			continue
		}

		target := filepath.Join(output, relEntry)
		switch {
		case entry.IsDir():
			err = os.MkdirAll(target, 0o700)
			if err == nil {
				err = s.copyTree(relEntry, output)
			}
		case entry.Type().IsRegular():
			err = copyFile(filepath.Join(s.source, relEntry), target)
		default:
			err = fmt.Errorf("%w: %s", errNotRegularFile, relEntry)
		}
		if err != nil {
			return err
		}
	}

	return nil
}

// isLeftOut is true for the databases rebuilt on their own, and for the eviction waiting lists: a node only
// reads the entries it wrote itself since it started
func (s *slimmer) isLeftOut(rel string) bool {
	return rel == filepath.Join(staticDir, accountsTrieDir, mainDBDir) ||
		rel == filepath.Join(staticDir, metricsDir) ||
		(filepath.Base(rel) == evictionDir && strings.HasPrefix(rel, staticDir+string(filepath.Separator)))
}

func copyFile(source string, target string) (err error) {
	in, err := os.Open(source) // #nosec G304 - the operator names the database to copy
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()

	_, err = io.Copy(out, in)
	if err != nil {
		return err
	}

	return out.Sync()
}

// copyMetrics keeps the metrics of the last blocks: a restarting node reads those of the block it loads
func (s *slimmer) copyMetrics(output string, latestNonce uint64) (err error) {
	source := filepath.Join(s.source, staticDir, metricsDir)
	_, err = os.Stat(source)
	if os.IsNotExist(err) {
		return nil
	}

	in, err := leveldb.NewReadOnlyDB(source, readMaxOpenFiles)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	out, err := leveldb.NewSerialDB(filepath.Join(output, staticDir, metricsDir), writeBatchDelay, writeBatchSize, writeMaxOpenFiles)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()

	converter := uint64ByteSlice.NewBigEndianConverter()
	keys := [][]byte{[]byte(core.LastNonceKeyMetricsStorage)}
	for i := uint64(0); i < s.keepMetrics && i <= latestNonce; i++ {
		keys = append(keys, converter.ToByteSlice(latestNonce-i))
	}

	copied := 0
	for _, key := range keys {
		var value []byte
		value, err = in.Get(key)
		if errors.Is(err, storage.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		err = out.Put(key, value)
		if err != nil {
			return err
		}
		copied++
	}
	s.logf("kept %d metrics records", copied)

	return nil
}

// copyState copies the state of the latest block, which must be complete, and of the blocks before it that
// the source still holds in full. It returns the hashes of the nodes it wrote.
func (s *slimmer) copyState(in trie.NodeReader, output string, blocks []recentBlock) (copied *stateNodes, err error) {
	out, err := leveldb.NewSerialDB(output, writeBatchDelay, writeBatchSize, writeMaxOpenFiles)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, out.Close()) }()

	copied = newStateNodes()
	written := 0
	err = s.walkState(blocks[0].root, in, newStateNodes(), copied, func(n trie.StoredNode) error {
		written++
		if written%500000 == 0 {
			s.logf("copied %d state nodes", written)
		}
		return out.Put(n.Hash, n.Encoded)
	})
	if err != nil {
		return nil, fmt.Errorf("state of the latest block, nonce %d: %w", blocks[0].nonce, err)
	}
	kept := 1

	for _, older := range blocks[1:] {
		// buffered, so an incomplete state leaves nothing behind
		added := make([]trie.StoredNode, 0)
		visited := newStateNodes()
		err = s.walkState(older.root, in, copied, visited, func(n trie.StoredNode) error {
			added = append(added, n)
			return nil
		})
		if errors.Is(err, storage.ErrKeyNotFound) {
			s.logf("the source no longer holds the full state of block %d", older.nonce)
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("state of block %d: %w", older.nonce, err)
		}

		for _, n := range added {
			err = out.Put(n.Hash, n.Encoded)
			if err != nil {
				return nil, err
			}
		}
		copied.addAll(visited)
		kept++
	}
	s.logf("kept the state of %d recent roots, %d nodes", kept, copied.count())
	s.logf("walked %d account data tries, %d leaves that are not accounts", s.dataTries, s.codeLeaves)

	return copied, nil
}

// verifyState reads the whole output back. It must hold exactly the copied nodes, each matching its hash: the
// copy followed every child of every one of them, so the kept states are then complete.
func (s *slimmer) verifyState(path string, copied *stateNodes) error {
	out, err := leveldb.NewReadOnlyDB(path, readMaxOpenFiles)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()

	verified := 0
	out.RangeKeys(func(key []byte, value []byte) bool {
		if !copied.has(key) || !bytes.Equal(s.hasher.Compute(string(value)), key) {
			err = fmt.Errorf("%w: node %x", errVerifyMismatch, key)
			return false
		}
		verified++

		return true
	})
	if err != nil {
		return err
	}
	// also catches a read that stopped early, which RangeKeys does not report
	if expected := copied.count(); verified != expected {
		return fmt.Errorf("%w: %d nodes instead of %d", errVerifyMismatch, verified, expected)
	}
	s.logf("verified %d state nodes in the output", verified)

	return nil
}

// walkState walks the accounts trie at root and the data trie of every account in it. It skips what done or
// visited holds, and adds what it walks to visited.
func (s *slimmer) walkState(root []byte, in trie.NodeReader, done, visited *stateNodes, onNode func(trie.StoredNode) error) error {
	inAccounts := func(hash []byte) bool { return done.accounts.has(hash) || visited.accounts.has(hash) }
	inData := func(hash []byte) bool { return done.data.has(hash) || visited.data.has(hash) }

	return trie.WalkStoredNodes(root, in, s.marshalizer, s.hasher, inAccounts, func(n trie.StoredNode) error {
		visited.accounts.add(n.Hash)
		err := onNode(n)
		if err != nil || !n.IsLeaf {
			return err
		}

		account := &state.UserAccountData{}
		err = s.marshalizer.Unmarshal(account, n.LeafValue)
		if err != nil {
			// a leaf with contract code, as in AccountsDB.RecreateAllTries
			s.codeLeaves++
			return nil
		}
		if len(account.RootHash) > 0 {
			s.dataTries++
		}

		err = trie.WalkStoredNodes(account.RootHash, in, s.marshalizer, s.hasher, inData, func(n trie.StoredNode) error {
			visited.data.add(n.Hash)
			return onNode(n)
		})
		if err != nil {
			return fmt.Errorf("data trie of account %x: %w", account.Address, err)
		}

		return nil
	})
}

type hashSet map[string]struct{}

func (h hashSet) add(hash []byte) {
	h[string(hash)] = struct{}{}
}

func (h hashSet) has(hash []byte) bool {
	_, ok := h[string(hash)]
	return ok
}

// stateNodes keeps the two kinds of trie apart: contracts choose what their data tries hold, so a node there can
// equal an accounts trie node, and only in the accounts trie does its leaf lead to another data trie.
type stateNodes struct {
	accounts hashSet
	data     hashSet
}

func newStateNodes() *stateNodes {
	return &stateNodes{accounts: make(hashSet), data: make(hashSet)}
}

func (sn *stateNodes) has(hash []byte) bool {
	return sn.accounts.has(hash) || sn.data.has(hash)
}

func (sn *stateNodes) addAll(other *stateNodes) {
	maps.Copy(sn.accounts, other.accounts)
	maps.Copy(sn.data, other.data)
}

// count returns the number of distinct nodes
func (sn *stateNodes) count() int {
	total := len(sn.accounts)
	for hash := range sn.data {
		if _, ok := sn.accounts[hash]; !ok {
			total++
		}
	}

	return total
}

// newestFirst reads a key from the databases of several epochs, starting with the newest
type newestFirst []*leveldb.ReadOnlyDB

func (nf *newestFirst) open(path string) error {
	db, err := leveldb.NewReadOnlyDB(path, readMaxOpenFiles)
	if err != nil {
		return err
	}
	*nf = append(*nf, db)

	return nil
}

// Get returns the value of key in the newest database that has it
func (nf newestFirst) Get(key []byte) ([]byte, error) {
	for _, db := range nf {
		value, err := db.Get(key)
		if !errors.Is(err, storage.ErrKeyNotFound) {
			return value, err
		}
	}

	return nil, storage.ErrKeyNotFound
}

func (nf newestFirst) close() {
	for _, db := range nf {
		_ = db.Close()
	}
}

// numberedDirs returns the numbers of the directories named prefix+number, in ascending order
func numberedDirs(path string, prefix string) ([]uint64, error) {
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}

	numbers := make([]uint64, 0)
	for _, entry := range entries {
		name, hasPrefix := strings.CutPrefix(entry.Name(), prefix)
		number, errParse := strconv.ParseUint(name, 10, 64)
		if entry.IsDir() && hasPrefix && errParse == nil {
			numbers = append(numbers, number)
		}
	}
	sort.Slice(numbers, func(i, j int) bool { return numbers[i] < numbers[j] })

	return numbers, nil
}
