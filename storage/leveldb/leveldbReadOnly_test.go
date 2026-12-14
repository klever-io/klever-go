package leveldb_test

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/storage/leveldb"
	"github.com/klever-io/klever-go/storage/storagetest"
	"github.com/stretchr/testify/require"
	goleveldb "github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/journal"
	"github.com/syndtr/goleveldb/leveldb/util"
)

// writeSourceDB creates a LevelDB database at dir holding the given pairs and closes it.
func writeSourceDB(t *testing.T, dir string, pairs map[string]string) {
	t.Helper()

	db, err := leveldb.NewSerialDB(dir, 10, 1, 10)
	require.NoError(t, err)
	for key, value := range pairs {
		require.NoError(t, db.Put([]byte(key), []byte(value)))
	}
	require.NoError(t, db.Close())
}

func TestReadOnlyDB_ReadsTheDatabaseAndLeavesEveryFileAsItWas(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	pairs := map[string]string{"key1": "val1", "key2": "val2"}
	writeSourceDB(t, dir, pairs)
	before := storagetest.SnapshotDir(t, dir)

	db, err := leveldb.NewReadOnlyDB(dir, 10)
	require.NoError(t, err)

	for key, value := range pairs {
		got, errGet := db.Get([]byte(key))
		require.NoError(t, errGet)
		require.Equal(t, []byte(value), got)
		require.NoError(t, db.Has([]byte(key)))
	}
	_, err = db.Get([]byte("missing"))
	require.ErrorIs(t, err, storage.ErrKeyNotFound)
	require.ErrorIs(t, db.Has([]byte("missing")), storage.ErrKeyNotFound)

	seen := make(map[string]string)
	db.RangeKeys(func(key []byte, val []byte) bool {
		seen[string(key)] = string(val)
		return true
	})
	require.Equal(t, pairs, seen)

	require.ErrorIs(t, db.Put([]byte("key3"), []byte("val3")), storage.ErrReadOnlyPersister)
	require.ErrorIs(t, db.Remove([]byte("key1")), storage.ErrReadOnlyPersister)
	require.ErrorIs(t, db.Destroy(), storage.ErrReadOnlyPersister)
	require.NoError(t, db.Init())

	got, err := db.Get([]byte("key1"))
	require.NoError(t, err, "a refused destroy leaves the database open and whole")
	require.Equal(t, []byte("val1"), got)

	require.NoError(t, db.Close())
	require.ErrorIs(t, db.DestroyClosed(), storage.ErrReadOnlyPersister)

	storagetest.RequireDirUnchanged(t, before, dir, "a read-only open changed the database files")
}

func TestReadOnlyDB_MissingPathFailsWithoutCreatingIt(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "Epoch_9", "BlockStorage")

	db, err := leveldb.NewReadOnlyDB(dir, 10)
	require.Nil(t, db)
	require.ErrorIs(t, err, os.ErrNotExist)

	_, err = os.Stat(filepath.Dir(dir))
	require.ErrorIs(t, err, os.ErrNotExist, "the read-only open created a directory")
}

func TestReadOnlyDB_EmptyDirectoryFailsWithoutWritingIntoIt(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	db, err := leveldb.NewReadOnlyDB(dir, 10)
	require.Nil(t, db)
	require.ErrorIs(t, err, os.ErrNotExist)

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, entries, "the read-only open wrote into an empty directory")
}

// goleveldb creates a missing LOCK file even when it opens read-only (on
// Windows), so a database without one is refused instead of written to.
func TestReadOnlyDB_DatabaseWithoutLockFileFailsWithoutCreatingIt(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeSourceDB(t, dir, map[string]string{"key": "val"})
	require.NoError(t, os.Remove(filepath.Join(dir, "LOCK")))
	before := storagetest.SnapshotDir(t, dir)

	db, err := leveldb.NewReadOnlyDB(dir, 10)
	require.Nil(t, db)
	require.ErrorIs(t, err, os.ErrNotExist)

	storagetest.RequireDirUnchanged(t, before, dir, "the read-only open created a LOCK file")
}

func TestReadOnlyDB_PathThatIsAFileFails(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "BlockStorage")
	require.NoError(t, os.WriteFile(file, []byte("not a database"), 0600))

	db, err := leveldb.NewReadOnlyDB(file, 10)
	require.Nil(t, db)
	require.Error(t, err)
}

func TestReadOnlyDB_InvalidMaxOpenFilesFails(t *testing.T) {
	t.Parallel()

	db, err := leveldb.NewReadOnlyDB(t.TempDir(), 0)
	require.Nil(t, db)
	require.ErrorIs(t, err, storage.ErrInvalidNumOpenFiles)
}

// A database the node would recover on a normal open is reported, not
// recovered: a recovery rewrites the MANIFEST of the import source.
func TestReadOnlyDB_CorruptedDatabaseFailsWithoutRecovering(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeSourceDB(t, dir, map[string]string{"key": "val"})
	manifests, err := filepath.Glob(filepath.Join(dir, "MANIFEST-*"))
	require.NoError(t, err)
	require.NotEmpty(t, manifests)
	for _, manifest := range manifests {
		require.NoError(t, os.Remove(manifest))
	}
	before := storagetest.SnapshotDir(t, dir)

	db, err := leveldb.NewReadOnlyDB(dir, 10)
	require.Nil(t, db)
	require.Error(t, err)

	storagetest.RequireDirUnchanged(t, before, dir, "the read-only open recovered the database")
}

func TestReadOnlyDB_ReadsAfterCloseReportTheError(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeSourceDB(t, dir, map[string]string{"key": "val"})

	db, err := leveldb.NewReadOnlyDB(dir, 10)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	_, err = db.Get([]byte("key"))
	require.Error(t, err)
	require.NotErrorIs(t, err, storage.ErrKeyNotFound, "a closed database is not reported as a missing key")
	err = db.Has([]byte("key"))
	require.Error(t, err)
	require.NotErrorIs(t, err, storage.ErrKeyNotFound, "a closed database is not reported as a missing key")
}

func TestReadOnlyDB_IsInterfaceNil(t *testing.T) {
	t.Parallel()

	var db *leveldb.ReadOnlyDB
	require.True(t, db.IsInterfaceNil())

	dir := t.TempDir()
	writeSourceDB(t, dir, map[string]string{"key": "val"})
	db, err := leveldb.NewReadOnlyDB(dir, 10)
	require.NoError(t, err)
	require.False(t, db.IsInterfaceNil())
	require.NoError(t, db.Close())
}

// writeCompactedSourceDB creates a LevelDB database at dir whose pairs are in a table file, not
// only in the journal, and closes it.
func writeCompactedSourceDB(t *testing.T, dir string, pairs map[string]string) {
	t.Helper()

	db, err := goleveldb.OpenFile(dir, nil)
	require.NoError(t, err)
	for key, value := range pairs {
		require.NoError(t, db.Put([]byte(key), []byte(value), nil))
	}
	require.NoError(t, db.CompactRange(util.Range{}))
	require.NoError(t, db.Close())
}

// A table the manifest names but that is missing is not checked by a read-only open. The open
// succeeds, and a lookup that needs the table reports the source as unreadable, not as a miss.
func TestReadOnlyDB_MissingTableFailsLookupsAsUnreadable(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeCompactedSourceDB(t, dir, map[string]string{"key": "val"})
	tables, err := filepath.Glob(filepath.Join(dir, "*.ldb"))
	require.NoError(t, err)
	require.NotEmpty(t, tables, "the pairs were written to a table file")
	for _, table := range tables {
		require.NoError(t, os.Remove(table))
	}
	before := storagetest.SnapshotDir(t, dir)

	db, err := leveldb.NewReadOnlyDB(dir, 10)
	require.NoError(t, err)

	_, err = db.Get([]byte("key"))
	require.ErrorIs(t, err, storage.ErrImportSourceUnreadable)
	require.ErrorContains(t, err, dir)
	require.ErrorContains(t, err, "failed after it opened", "the error says the read failed, not the open")
	require.ErrorIs(t, db.Has([]byte("key")), storage.ErrImportSourceUnreadable)
	require.NoError(t, db.Close())

	storagetest.RequireDirUnchanged(t, before, dir, "a failed read changed the database files")
}

// A damaged journal record is refused on a read-only open instead of being skipped while the journal
// is replayed in memory, even with CURRENT and LOCK present.
func TestReadOnlyDB_DamagedJournalRecordFailsTheOpen(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	db, err := goleveldb.OpenFile(dir, nil)
	require.NoError(t, err)
	for i := 0; i < 10; i++ {
		require.NoError(t, db.Put([]byte(fmt.Sprintf("key%d", i)), []byte("val"), nil))
	}
	require.NoError(t, db.Close())

	journals, err := filepath.Glob(filepath.Join(dir, "*.log"))
	require.NoError(t, err)
	require.Len(t, journals, 1, "the pairs are only in the journal")
	journal, err := os.ReadFile(journals[0])
	require.NoError(t, err)
	require.Greater(t, len(journal), 40)
	// flip a byte inside the payload of the first record, past its 7-byte chunk header
	journal[20] ^= 0xff
	require.NoError(t, os.WriteFile(journals[0], journal, 0o600))
	for _, name := range []string{"CURRENT", "LOCK"} {
		_, err = os.Stat(filepath.Join(dir, name))
		require.NoError(t, err, "%s is present", name)
	}
	before := storagetest.SnapshotDir(t, dir)

	readOnly, err := leveldb.NewReadOnlyDB(dir, 10)
	require.Nil(t, readOnly)
	require.ErrorContains(t, err, journalDamagedText, "the journal check refuses it before goleveldb opens it")

	storagetest.RequireDirUnchanged(t, before, dir, "a refused open changed the database files")
}

// writeJournalOnlyDB creates a LevelDB database at dir with count pairs that are only in its journal,
// closes it, and returns the path of the journal.
func writeJournalOnlyDB(t *testing.T, dir string, count int) string {
	t.Helper()

	db, err := goleveldb.OpenFile(dir, nil)
	require.NoError(t, err)
	for i := 0; i < count; i++ {
		require.NoError(t, db.Put([]byte(fmt.Sprintf("key%d", i)), []byte("val"), nil))
	}
	require.NoError(t, db.Close())

	journals, err := filepath.Glob(filepath.Join(dir, "*.log"))
	require.NoError(t, err)
	require.Len(t, journals, 1, "the pairs are only in the journal")

	return journals[0]
}

// A journal whose last record was cut short, as a crash of the source node leaves it, still opens:
// every record before it is read and only the torn one is dropped, as the node itself does.
func TestReadOnlyDB_TornLastJournalRecordIsDropped(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	journalPath := writeJournalOnlyDB(t, dir, 50)
	journal, err := os.ReadFile(journalPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(journalPath, journal[:len(journal)-5], 0o600))
	before := storagetest.SnapshotDir(t, dir)

	db, err := leveldb.NewReadOnlyDB(dir, 10)
	require.NoError(t, err)
	got, err := db.Get([]byte("key48"))
	require.NoError(t, err, "a record before the torn one is read")
	require.Equal(t, []byte("val"), got)
	_, err = db.Get([]byte("key49"))
	require.ErrorIs(t, err, storage.ErrKeyNotFound, "the torn record is dropped")
	require.NoError(t, db.Close())

	storagetest.RequireDirUnchanged(t, before, dir, "opening a torn journal changed the database files")
}

// A last record cut short and followed by zeros, as a power loss leaves it on a filesystem that
// extends the file before writing its data, is dropped like any torn last record.
func TestReadOnlyDB_TornLastJournalRecordFollowedByZerosIsDropped(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	journalPath := writeJournalOnlyDB(t, dir, 50)
	journal, err := os.ReadFile(journalPath) // #nosec G304 -- a journal under the test directory
	require.NoError(t, err)
	journal = append(journal[:len(journal)-5], make([]byte, 4096)...)
	require.NoError(t, os.WriteFile(journalPath, journal, 0o600))
	before := storagetest.SnapshotDir(t, dir)

	db, err := leveldb.NewReadOnlyDB(dir, 10)
	require.NoError(t, err)
	got, err := db.Get([]byte("key48"))
	require.NoError(t, err, "a record before the torn one is read")
	require.Equal(t, []byte("val"), got)
	_, err = db.Get([]byte("key49"))
	require.ErrorIs(t, err, storage.ErrKeyNotFound, "the torn record is dropped")
	require.NoError(t, db.Close())

	storagetest.RequireDirUnchanged(t, before, dir, "opening a torn journal changed the database files")
}

// Damage before the last record is refused even when the journal also ends torn.
func TestReadOnlyDB_DamagedJournalRecordWithATornTailFailsTheOpen(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	journalPath := writeJournalOnlyDB(t, dir, 50)
	journal, err := os.ReadFile(journalPath)
	require.NoError(t, err)
	journal = journal[:len(journal)-5]
	journal[20] ^= 0xff
	require.NoError(t, os.WriteFile(journalPath, journal, 0o600))
	before := storagetest.SnapshotDir(t, dir)

	db, err := leveldb.NewReadOnlyDB(dir, 10)
	require.Nil(t, db)
	require.Error(t, err)

	storagetest.RequireDirUnchanged(t, before, dir, "a refused open changed the database files")
}

// journalDamagedText is the message of a journal damaged before its last record
const journalDamagedText = "the journal is damaged before its last record"

// rewriteJournal replaces the records of the journal at path with records, written the way goleveldb
// writes them
func rewriteJournal(t *testing.T, path string, records [][]byte) {
	t.Helper()

	file, err := os.Create(path) // #nosec G304 -- a journal under the test directory
	require.NoError(t, err)
	writer := journal.NewWriter(file)
	for _, record := range records {
		recordWriter, errNext := writer.Next()
		require.NoError(t, errNext)
		_, errWrite := recordWriter.Write(record)
		require.NoError(t, errWrite)
	}
	require.NoError(t, writer.Close())
	require.NoError(t, file.Close())
}

// readJournal returns the records of the journal at path
func readJournal(t *testing.T, path string) [][]byte {
	t.Helper()

	file, err := os.Open(path) // #nosec G304 -- a journal under the test directory
	require.NoError(t, err)
	defer func() {
		require.NoError(t, file.Close())
	}()

	var records [][]byte
	reader := journal.NewReader(file, nil, true, true)
	for {
		recordReader, errNext := reader.Next()
		if errors.Is(errNext, io.EOF) {
			return records
		}
		require.NoError(t, errNext)
		record, errRead := io.ReadAll(recordReader)
		require.NoError(t, errRead)
		records = append(records, record)
	}
}

// A journal record whose chunks are whole but whose batch cannot be decoded passes the journal check.
// goleveldb refuses it only because the open is strict about the journal: otherwise the record would
// be skipped and the source read as if it were whole.
func TestReadOnlyDB_UndecodableJournalBatchFailsTheOpen(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	journalPath := writeJournalOnlyDB(t, dir, 10)
	records := readJournal(t, journalPath)
	require.Len(t, records, 10)
	// a batch shorter than its 12-byte header
	records[0] = []byte("bad")
	rewriteJournal(t, journalPath, records)
	before := storagetest.SnapshotDir(t, dir)

	db, err := leveldb.NewReadOnlyDB(dir, 10)
	require.Nil(t, db)
	require.Error(t, err)
	require.NotContains(t, err.Error(), journalDamagedText, "the journal chunks are whole")

	storagetest.RequireDirUnchanged(t, before, dir, "a refused open changed the database files")
}

// A torn last journal record does not relax the replay: an undecodable batch before it is still
// refused, and only the torn record itself is dropped.
func TestReadOnlyDB_UndecodableJournalBatchWithATornTailFailsTheOpen(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	journalPath := writeJournalOnlyDB(t, dir, 10)
	records := readJournal(t, journalPath)
	records[0] = []byte("bad")
	rewriteJournal(t, journalPath, records)
	journal, err := os.ReadFile(journalPath) // #nosec G304 -- a journal under the test directory
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(journalPath, journal[:len(journal)-5], 0o600))
	before := storagetest.SnapshotDir(t, dir)

	db, err := leveldb.NewReadOnlyDB(dir, 10)
	require.Nil(t, db)
	require.Error(t, err)
	require.NotContains(t, err.Error(), journalDamagedText, "the journal chunks before the torn tail are whole")

	storagetest.RequireDirUnchanged(t, before, dir, "a refused open changed the database files")
}

// Only the journals goleveldb replays are checked: an obsolete journal and a .log file that is not a
// journal are left alone, even damaged, as goleveldb itself ignores them.
func TestReadOnlyDB_JournalsThatAreNotReplayedAreNotChecked(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeJournalOnlyDB(t, dir, 10)
	// reopening the database moves the pairs to a table and starts a newer journal
	reopened, err := goleveldb.OpenFile(dir, nil)
	require.NoError(t, err)
	require.NoError(t, reopened.Close())
	journals, err := filepath.Glob(filepath.Join(dir, "*.log"))
	require.NoError(t, err)
	require.Len(t, journals, 1)
	var current int
	_, err = fmt.Sscanf(filepath.Base(journals[0]), "%06d.log", &current)
	require.NoError(t, err)
	require.Greater(t, current, 1, "an older journal number is free and is not the previous journal")

	damaged := []byte{0xde, 0xad, 0xbe, 0xef, 4, 0, 1, 'j', 'u', 'n', 'k', 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 1}
	require.NoError(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("%06d.log", current-1)), damaged, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "debug.log"), damaged, 0o600))
	before := storagetest.SnapshotDir(t, dir)

	db, err := leveldb.NewReadOnlyDB(dir, 10)
	require.NoError(t, err)
	got, err := db.Get([]byte("key9"))
	require.NoError(t, err)
	require.Equal(t, []byte("val"), got)
	require.NoError(t, db.Close())

	storagetest.RequireDirUnchanged(t, before, dir, "opening the database changed its files")
}

// Close releases the storage under the database with its shared lock, so a writer can open the
// database again.
func TestReadOnlyDB_CloseReleasesTheLock(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeSourceDB(t, dir, map[string]string{"key": "val"})

	db, err := leveldb.NewReadOnlyDB(dir, 10)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	writer, err := goleveldb.OpenFile(dir, nil)
	require.NoError(t, err, "the read-only open still holds the lock")
	require.NoError(t, writer.Close())
}

// A refused open closes the storage it opened, so it does not keep the shared lock on the source.
// The batch cannot be decoded, so the open fails inside goleveldb, after the storage is open.
func TestReadOnlyDB_RefusedOpenReleasesTheLock(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	journalPath := writeJournalOnlyDB(t, dir, 10)
	records := readJournal(t, journalPath)
	records[0] = []byte("bad")
	rewriteJournal(t, journalPath, records)

	db, err := leveldb.NewReadOnlyDB(dir, 10)
	require.Nil(t, db)
	require.Error(t, err)

	writer, err := goleveldb.OpenFile(dir, nil)
	require.NoError(t, err, "the refused open still holds the lock")
	require.NoError(t, writer.Close())
}

// A damaged manifest edit is refused: goleveldb would otherwise drop it and open the database with
// an older view of its tables.
func TestReadOnlyDB_DamagedManifestEditFailsTheOpen(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeSourceDB(t, dir, map[string]string{"key": "val"})
	current, err := os.ReadFile(filepath.Join(dir, "CURRENT"))
	require.NoError(t, err)
	manifestPath := filepath.Join(dir, strings.TrimSpace(string(current)))
	manifest, err := os.ReadFile(manifestPath) // #nosec G304 -- the manifest under the test directory
	require.NoError(t, err)
	// one more edit, a full chunk whose checksum does not match its payload
	edit := []byte{0xde, 0xad, 0xbe, 0xef, 4, 0, 1, 'e', 'd', 'i', 't'}
	require.Less(t, len(manifest)%(32*1024)+len(edit), 32*1024, "the edit fits in the last block")
	require.NoError(t, os.WriteFile(manifestPath, append(manifest, edit...), 0o600))
	before := storagetest.SnapshotDir(t, dir)

	db, err := leveldb.NewReadOnlyDB(dir, 10)
	require.Nil(t, db)
	require.Error(t, err)

	storagetest.RequireDirUnchanged(t, before, dir, "a refused open changed the database files")
}

// A database without CURRENT is refused even with LOCK present, and nothing is written to it.
func TestReadOnlyDB_DatabaseWithoutCurrentFileFailsWithoutWriting(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeSourceDB(t, dir, map[string]string{"key": "val"})
	require.NoError(t, os.Remove(filepath.Join(dir, "CURRENT")))
	_, err := os.Stat(filepath.Join(dir, "LOCK"))
	require.NoError(t, err, "LOCK is present")
	before := storagetest.SnapshotDir(t, dir)

	db, err := leveldb.NewReadOnlyDB(dir, 10)
	require.Nil(t, db)
	require.ErrorContains(t, err, "CURRENT")

	storagetest.RequireDirUnchanged(t, before, dir, "a refused open changed the database files")
}
