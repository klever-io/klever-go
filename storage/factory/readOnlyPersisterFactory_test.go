package factory

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/storage/leveldb"
	"github.com/klever-io/klever-go/storage/storageUnit"
	"github.com/stretchr/testify/require"
)

func TestReadOnlyPersisterFactory_Create(t *testing.T) {
	t.Parallel()

	t.Run("empty path", func(t *testing.T) {
		t.Parallel()

		persister, err := NewReadOnlyPersisterFactory(config.DBConfig{Type: string(storageUnit.LvlDBSerial), MaxOpenFiles: 10}).Create("")
		require.Nil(t, persister)
		require.Error(t, err)
	})
	t.Run("unsupported type", func(t *testing.T) {
		t.Parallel()

		persister, err := NewReadOnlyPersisterFactory(config.DBConfig{Type: "unknown", MaxOpenFiles: 10}).Create(t.TempDir())
		require.Nil(t, persister)
		require.ErrorIs(t, err, storage.ErrNotSupportedDBType)
	})
	t.Run("nothing on disk gives an empty persister and creates nothing", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		path := filepath.Join(root, "Epoch_7", "BlockStorage")
		for _, dbType := range []storageUnit.DBType{storageUnit.LvlDB, storageUnit.LvlDBSerial} {
			persister, err := NewReadOnlyPersisterFactory(config.DBConfig{Type: string(dbType), MaxOpenFiles: 10}).Create(path)
			require.NoError(t, err)

			require.NoError(t, persister.Init())
			_, err = persister.Get([]byte("key"))
			require.ErrorIs(t, err, storage.ErrKeyNotFound)
			require.ErrorIs(t, persister.Has([]byte("key")), storage.ErrKeyNotFound)
			require.ErrorIs(t, persister.Put([]byte("key"), []byte("val")), storage.ErrReadOnlyPersister)
			require.ErrorIs(t, persister.Remove([]byte("key")), storage.ErrReadOnlyPersister)
			require.ErrorIs(t, persister.Destroy(), storage.ErrReadOnlyPersister)
			require.ErrorIs(t, persister.DestroyClosed(), storage.ErrReadOnlyPersister)
			persister.RangeKeys(func(_ []byte, _ []byte) bool {
				require.Fail(t, "an empty persister holds no keys")
				return false
			})
			require.NoError(t, persister.Close())
		}

		entries, err := os.ReadDir(root)
		require.NoError(t, err)
		require.Empty(t, entries, "the read-only factory created a directory")
	})
	t.Run("a database on disk is opened read-only", func(t *testing.T) {
		t.Parallel()

		path := t.TempDir()
		db, err := leveldb.NewSerialDB(path, 1, 1, 10)
		require.NoError(t, err)
		require.NoError(t, db.Put([]byte("key"), []byte("val")))
		require.NoError(t, db.Close())

		persister, err := NewReadOnlyPersisterFactory(config.DBConfig{Type: string(storageUnit.LvlDB), MaxOpenFiles: 10}).Create(path)
		require.NoError(t, err)
		require.IsType(t, &leveldb.ReadOnlyDB{}, persister)
		got, err := persister.Get([]byte("key"))
		require.NoError(t, err)
		require.Equal(t, []byte("val"), got)
		require.NoError(t, persister.Close())
	})
	t.Run("a path that cannot be checked is reported as unreadable", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" {
			t.Skip("Windows reports a path under a file as missing")
		}

		root := t.TempDir()
		epochDir := filepath.Join(root, "Epoch_7")
		require.NoError(t, os.WriteFile(epochDir, []byte("not a directory"), 0o600))
		path := filepath.Join(epochDir, "BlockStorage")

		persister, err := NewReadOnlyPersisterFactory(config.DBConfig{Type: string(storageUnit.LvlDBSerial), MaxOpenFiles: 10}).Create(path)
		require.Nil(t, persister)
		require.ErrorIs(t, err, storage.ErrImportSourceUnreadable)
		require.ErrorContains(t, err, "check of "+path)
	})
	t.Run("an invalid max open files is a config error, not an unreadable source", func(t *testing.T) {
		t.Parallel()

		persister, err := NewReadOnlyPersisterFactory(config.DBConfig{Type: string(storageUnit.LvlDBSerial), MaxOpenFiles: 0}).Create(t.TempDir())
		require.Nil(t, persister)
		require.ErrorIs(t, err, storage.ErrInvalidNumOpenFiles)
		require.NotErrorIs(t, err, storage.ErrImportSourceUnreadable)
	})
	t.Run("memory database for tests", func(t *testing.T) {
		t.Parallel()

		persister, err := NewReadOnlyPersisterFactory(config.DBConfig{Type: string(storageUnit.MemoryDB)}).Create("any")
		require.NoError(t, err)
		require.NotNil(t, persister)
	})
}

func TestReadOnlyPersisterFactory_Helpers(t *testing.T) {
	t.Parallel()

	rpf := NewReadOnlyPersisterFactory(config.DBConfig{Type: string(storageUnit.LvlDBSerial), MaxOpenFiles: 10})
	require.False(t, rpf.IsInterfaceNil())
	require.NotNil(t, rpf.CreateDisabled())

	var nilFactory *ReadOnlyPersisterFactory
	require.True(t, nilFactory.IsInterfaceNil())
	var nilAbsent *absentPersister
	require.True(t, nilAbsent.IsInterfaceNil())
}
