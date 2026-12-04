// Package storagetest holds helpers for tests that check what a storage
// component leaves on disk.
package storagetest

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

const directoryMarker = "<dir>"

// SnapshotDir returns every directory and file under root, keyed by its path
// relative to root (with forward slashes), with the SHA-256 of each file's
// content. Two snapshots of a tree nobody wrote to are equal.
func SnapshotDir(t testing.TB, root string) map[string]string {
	t.Helper()

	snapshot := make(map[string]string)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)

		if entry.IsDir() {
			snapshot[relative] = directoryMarker
			return nil
		}

		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(content)
		snapshot[relative] = hex.EncodeToString(sum[:])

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
