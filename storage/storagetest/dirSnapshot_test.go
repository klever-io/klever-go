package storagetest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func writeTree(t *testing.T) string {
	t.Helper()

	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "Epoch_0", "Blocks"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "Epoch_0", "Blocks", "CURRENT"), []byte("MANIFEST-000000\n"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "LOCK"), nil, 0600))

	return root
}

func TestSnapshotDir_ListsEveryDirectoryAndFileWithItsHash(t *testing.T) {
	t.Parallel()

	root := writeTree(t)

	snapshot := SnapshotDir(t, root)

	require.Equal(t, directoryMarker, snapshot["."])
	require.Equal(t, directoryMarker, snapshot["Epoch_0"])
	require.Equal(t, directoryMarker, snapshot["Epoch_0/Blocks"])
	// sha256 of the empty file
	require.Equal(t, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", snapshot["LOCK"])
	require.Len(t, snapshot["Epoch_0/Blocks/CURRENT"], 64)
	require.Len(t, snapshot, 5)
}

func TestSnapshotDir_TellsEveryKindOfChangeApart(t *testing.T) {
	t.Parallel()

	root := writeTree(t)
	before := SnapshotDir(t, root)
	RequireDirUnchanged(t, before, root, "nothing was written")

	require.NoError(t, os.WriteFile(filepath.Join(root, "Epoch_0", "Blocks", "CURRENT"), []byte("MANIFEST-000004\n"), 0600))
	changed := SnapshotDir(t, root)
	require.NotEqual(t, before["Epoch_0/Blocks/CURRENT"], changed["Epoch_0/Blocks/CURRENT"], "a rewritten file")

	require.NoError(t, os.MkdirAll(filepath.Join(root, "Epoch_1"), 0700))
	require.Contains(t, SnapshotDir(t, root), "Epoch_1", "an added directory")

	require.NoError(t, os.Remove(filepath.Join(root, "LOCK")))
	require.NotContains(t, SnapshotDir(t, root), "LOCK", "a removed file")
}
