package leveldb_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/storage/leveldb"
	"github.com/klever-io/klever-go/storage/storagetest"
	"github.com/stretchr/testify/require"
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
