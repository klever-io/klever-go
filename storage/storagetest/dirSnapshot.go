// Package storagetest holds helpers for tests that check what a storage
// component leaves on disk.
package storagetest

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

const directoryMarker = "<dir>"

// SnapshotDir returns every directory and file under root, keyed by its path
// relative to root (with forward slashes), with the SHA-256 of each file's
// content. Two snapshots of a tree nobody wrote to are equal. The tree is read
// through an fs.FS rooted at root, so no path outside it is ever opened.
func SnapshotDir(t testing.TB, root string) map[string]string {
	t.Helper()

	tree := os.DirFS(root)
	snapshot := make(map[string]string)
	err := fs.WalkDir(tree, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if entry.IsDir() {
			snapshot[path] = directoryMarker
			return nil
		}

		content, err := fs.ReadFile(tree, path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(content)
		snapshot[path] = hex.EncodeToString(sum[:])

		return nil
	})
	require.NoError(t, err)

	return snapshot
}

// RequireDirUnchanged fails the test when the tree under root differs from
// before: a directory or file added or removed, or a file whose content changed.
func RequireDirUnchanged(t testing.TB, before map[string]string, root string, msgAndArgs ...interface{}) {
	t.Helper()

	require.Equal(t, before, SnapshotDir(t, root), msgAndArgs...)
}
