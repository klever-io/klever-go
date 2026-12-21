package tools

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/crypto"
	"github.com/klever-io/klever-go/crypto/pubkeyConverter"
	"github.com/klever-io/klever-go/crypto/signing"
	"github.com/klever-io/klever-go/crypto/signing/ed25519"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tests in this file swap package variables (nowUnix, renameFile), so none of them runs in parallel.

const (
	testWalletFile   = "walletKey.pem"
	testBackupSecond = int64(1700000000)
)

func walletTestDeps(t *testing.T) (crypto.KeyGenerator, core.PubkeyConverter) {
	t.Helper()

	converter, err := pubkeyConverter.NewBech32PubkeyConverter(32)
	require.NoError(t, err)

	return signing.NewKeyGenerator(ed25519.NewEd25519()), converter
}

// pinBackupClock makes every backup of the test fall in the same second, the case where the
// timestamp alone does not give each backup its own name
func pinBackupClock(t *testing.T) {
	t.Helper()

	original := nowUnix
	nowUnix = func() int64 { return testBackupSecond }
	t.Cleanup(func() { nowUnix = original })
}

func setRenameFile(t *testing.T, rename func(oldpath, newpath string) error) {
	t.Helper()

	original := renameFile
	renameFile = rename
	t.Cleanup(func() { renameFile = original })
}

func fileNames(t *testing.T, dir string) []string {
	t.Helper()

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}

	return names
}

func requireFileContains(t *testing.T, path string, text string) {
	t.Helper()

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(content), text, "file %s", filepath.Base(path))
}

func requireFileMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()

	if runtime.GOOS == "windows" {
		return
	}

	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, mode, info.Mode().Perm(), "file %s", filepath.Base(path))
}

func TestCreateWallet_FirstCreateMakesNoBackup(t *testing.T) {
	keyGen, converter := walletTestDeps(t)
	dir := t.TempDir()
	path := filepath.Join(dir, testWalletFile)

	_, address, err := CreateWallet(path, "", keyGen, converter)
	require.NoError(t, err)

	require.Equal(t, []string{testWalletFile}, fileNames(t, dir))
	requireFileContains(t, path, address)
	requireFileMode(t, path, common.FileModeUserReadWrite)
}

func TestCreateWallet_RepeatedInSameSecondKeepsEveryKey(t *testing.T) {
	pinBackupClock(t)
	keyGen, converter := walletTestDeps(t)
	dir := t.TempDir()
	path := filepath.Join(dir, testWalletFile)

	addresses := make([]string, 0, 3)
	for i := 0; i < 3; i++ {
		_, address, err := CreateWallet(path, "", keyGen, converter)
		require.NoError(t, err)
		addresses = append(addresses, address)
	}

	firstBackup := fmt.Sprintf("%s_%d", testWalletFile, testBackupSecond)
	secondBackup := firstBackup + "_1"
	require.Equal(t, []string{testWalletFile, firstBackup, secondBackup}, fileNames(t, dir))

	requireFileContains(t, filepath.Join(dir, firstBackup), addresses[0])
	requireFileContains(t, filepath.Join(dir, secondBackup), addresses[1])
	requireFileContains(t, path, addresses[2])

	requireFileMode(t, filepath.Join(dir, firstBackup), common.FileModeUserReadWrite)
	requireFileMode(t, filepath.Join(dir, secondBackup), common.FileModeUserReadWrite)
}

func TestPemFromSK_RepeatedOverExistingWalletKeepsEveryKey(t *testing.T) {
	pinBackupClock(t)
	keyGen, converter := walletTestDeps(t)
	dir := t.TempDir()
	path := filepath.Join(dir, testWalletFile)

	_, createdAddress, err := CreateWallet(path, "", keyGen, converter)
	require.NoError(t, err)

	importedAddresses := make([]string, 0, 2)
	for i := 0; i < 2; i++ {
		imported, errGenerate := generateKey(keyGen)
		require.NoError(t, errGenerate)

		address, errImport := PemFromSK(imported.skBytes, path, "", keyGen, converter)
		require.NoError(t, errImport)
		importedAddresses = append(importedAddresses, address)
	}

	firstBackup := fmt.Sprintf("%s_%d", testWalletFile, testBackupSecond)
	secondBackup := firstBackup + "_1"
	require.Equal(t, []string{testWalletFile, firstBackup, secondBackup}, fileNames(t, dir))

	requireFileContains(t, filepath.Join(dir, firstBackup), createdAddress)
	requireFileContains(t, filepath.Join(dir, secondBackup), importedAddresses[0])
	requireFileContains(t, path, importedAddresses[1])
}

func TestCreateWallet_FailedBackupLeavesExistingKeyUntouched(t *testing.T) {
	keyGen, converter := walletTestDeps(t)
	dir := t.TempDir()
	path := filepath.Join(dir, testWalletFile)

	_, _, err := CreateWallet(path, "", keyGen, converter)
	require.NoError(t, err)
	existingKey, err := os.ReadFile(path)
	require.NoError(t, err)

	errRename := errors.New("rename failed")
	setRenameFile(t, func(_, _ string) error { return errRename })

	sk, address, err := CreateWallet(path, "", keyGen, converter)
	require.ErrorIs(t, err, errRename)
	assert.Contains(t, err.Error(), path)
	assert.Empty(t, sk)
	assert.Empty(t, address)

	require.Equal(t, []string{testWalletFile}, fileNames(t, dir), "no backup or placeholder may be left behind")
	keyAfter, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, existingKey, keyAfter)
}

func TestBackupFileIfExists_MissingFileIsNotBackedUp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, testWalletFile)

	err := BackupFileIfExists(path, func(suffix string) string {
		require.Fail(t, "no backup name should be asked for")
		return path + suffix
	})
	require.NoError(t, err)
	require.Empty(t, fileNames(t, dir))
}

func TestBackupFileIfExists_NeverReplacesExistingBackup(t *testing.T) {
	pinBackupClock(t)
	dir := t.TempDir()
	path := filepath.Join(dir, testWalletFile)

	firstCandidate := fmt.Sprintf("%s_%d", path, testBackupSecond)
	secondCandidate := firstCandidate + "_1"
	freeCandidate := firstCandidate + "_2"
	require.NoError(t, os.WriteFile(path, []byte("current key"), common.FileModeUserReadWrite))
	require.NoError(t, os.WriteFile(firstCandidate, []byte("earlier backup"), common.FileModeUserReadWrite))
	require.NoError(t, os.WriteFile(secondCandidate, []byte("another earlier backup"), common.FileModeUserReadWrite))

	err := BackupFileIfExists(path, func(suffix string) string { return path + suffix })
	require.NoError(t, err)

	require.Equal(t,
		[]string{filepath.Base(firstCandidate), filepath.Base(secondCandidate), filepath.Base(freeCandidate)},
		fileNames(t, dir),
	)
	requireFileContains(t, firstCandidate, "earlier backup")
	requireFileContains(t, secondCandidate, "another earlier backup")
	requireFileContains(t, freeCandidate, "current key")
}

func TestBackupFileIfExists_GivesUpWhenNoNameIsFree(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, testWalletFile)
	taken := filepath.Join(dir, "taken")
	require.NoError(t, os.WriteFile(path, []byte("current key"), common.FileModeUserReadWrite))
	require.NoError(t, os.WriteFile(taken, []byte("earlier backup"), common.FileModeUserReadWrite))

	suffixes := make(map[string]struct{})
	err := BackupFileIfExists(path, func(suffix string) string {
		suffixes[suffix] = struct{}{}
		return taken
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), path)
	assert.Len(t, suffixes, maxBackupAttempts, "every attempt must ask for a different name")

	require.Equal(t, []string{"taken", testWalletFile}, fileNames(t, dir))
	requireFileContains(t, taken, "earlier backup")
	requireFileContains(t, path, "current key")
}

func TestBackupFileIfExists_RenameErrorAfterTheFileMovedKeepsTheBackup(t *testing.T) {
	pinBackupClock(t)
	dir := t.TempDir()
	path := filepath.Join(dir, testWalletFile)
	require.NoError(t, os.WriteFile(path, []byte("current key"), common.FileModeUserReadWrite))

	errRename := errors.New("rename reported an error")
	setRenameFile(t, func(oldpath, newpath string) error {
		require.NoError(t, os.Rename(oldpath, newpath))
		return errRename
	})

	err := BackupFileIfExists(path, func(suffix string) string { return path + suffix })
	require.ErrorIs(t, err, errRename)

	backup := fmt.Sprintf("%s_%d", testWalletFile, testBackupSecond)
	require.Equal(t, []string{backup}, fileNames(t, dir))
	requireFileContains(t, filepath.Join(dir, backup), "current key")
}

func TestBackupFileIfExists_BackupNameKeepsTheExtension(t *testing.T) {
	pinBackupClock(t)
	dir := t.TempDir()
	template := filepath.Join(dir, "walletKey%s.pem")
	path := fmt.Sprintf(template, "")
	backupName := func(suffix string) string { return fmt.Sprintf(template, suffix) }

	for _, content := range []string{"first key", "second key"} {
		require.NoError(t, os.WriteFile(path, []byte(content), common.FileModeUserReadWrite))
		require.NoError(t, BackupFileIfExists(path, backupName))
	}

	firstBackup := fmt.Sprintf("walletKey_%d.pem", testBackupSecond)
	secondBackup := fmt.Sprintf("walletKey_%d_1.pem", testBackupSecond)
	require.Equal(t, []string{firstBackup, secondBackup}, fileNames(t, dir))
	requireFileContains(t, filepath.Join(dir, firstBackup), "first key")
	requireFileContains(t, filepath.Join(dir, secondBackup), "second key")
}

func TestBackupFileIfExists_UsesTheCurrentSecondWhenTheNameIsFree(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, testWalletFile)
	require.NoError(t, os.WriteFile(path, []byte("current key"), common.FileModeUserReadWrite))

	before := nowUnix()
	require.NoError(t, BackupFileIfExists(path, func(suffix string) string { return path + suffix }))
	after := nowUnix()

	names := fileNames(t, dir)
	require.Len(t, names, 1)
	var second int64
	_, err := fmt.Sscanf(strings.TrimPrefix(names[0], testWalletFile), "_%d", &second)
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("%s_%d", testWalletFile, second), names[0])
	assert.GreaterOrEqual(t, second, before)
	assert.LessOrEqual(t, second, after)
}
