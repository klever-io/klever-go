package main

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGenerateFile_RepeatedGenerationKeepsEveryEarlierKey(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	// no pause between the generations: their backups share a second and still need a name each
	keys := []string{"first key", "second key", "third key"}
	for _, key := range keys {
		file, err := generateFile(0, 1, false, walletKeyFilenameTemplate)
		require.NoError(t, err)
		_, err = file.WriteString(key)
		require.NoError(t, err)
		require.NoError(t, file.Close())
	}

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, len(keys))

	backupName := regexp.MustCompile(`^walletKey_\d+(_\d+)?\.pem$`)
	var onDisk strings.Builder
	for _, entry := range entries {
		if entry.Name() != "walletKey.pem" {
			assert.Regexp(t, backupName, entry.Name())
		}

		content, errRead := os.ReadFile(filepath.Join(dir, entry.Name()))
		require.NoError(t, errRead)
		onDisk.Write(content)
		onDisk.WriteString("\n")
	}
	for _, key := range keys {
		assert.Contains(t, onDisk.String(), key)
	}

	current, err := os.ReadFile(filepath.Join(dir, "walletKey.pem"))
	require.NoError(t, err)
	assert.Equal(t, "third key", string(current))
}

// A backup that cannot be made must stop the generation while the existing key file is
// still in place.
func TestGenerateFile_FailedBackupLeavesExistingKeyUntouched(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	require.NoError(t, os.WriteFile("walletKey.pem", []byte("existing key"), 0o600))

	errBackup := errors.New("backup failed")
	original := backupFileIfExists
	backupFileIfExists = func(string, func(string) string) error { return errBackup }
	t.Cleanup(func() { backupFileIfExists = original })

	file, err := generateFile(0, 1, false, walletKeyFilenameTemplate)
	require.ErrorIs(t, err, errBackup)
	require.Nil(t, file)

	content, err := os.ReadFile(filepath.Join(dir, "walletKey.pem"))
	require.NoError(t, err)
	require.Equal(t, "existing key", string(content))
}
