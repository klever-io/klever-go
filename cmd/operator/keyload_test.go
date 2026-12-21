package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	logger "github.com/klever-io/klever-go-logger"
	"github.com/klever-io/klever-go/crypto/signing"
	"github.com/klever-io/klever-go/crypto/signing/ed25519"
	"github.com/klever-io/klever-go/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testKeyPassword      = "right-password"
	testKeyWrongPassword = "wrong-password"
)

// isolateKeyState puts the globals the key-loading path reads and writes into the state
// a fresh process starts with, and restores what it found when the test ends. cobra keeps
// flag values and their Changed marks between Execute calls, so those are restored too.
func isolateKeyState(t *testing.T) {
	t.Helper()

	flags := rootCmd.PersistentFlags()
	changed := map[string]bool{}
	for _, name := range []string{"key-file", "password", "password-file", "multi-files", "nonce"} {
		changed[name] = flags.Lookup(name).Changed
	}

	prevWalletPemFile := walletPemFile
	prevPwd := pwd
	prevPwdFilePath := pwdFilePath
	prevMultiSign := multiSign
	prevMultiSignKeys := multiSignKeys
	prevPrivateKey := privateKey
	prevSignerAddress := signerAddress
	prevTxNonce := txNonce
	t.Cleanup(func() {
		walletPemFile = prevWalletPemFile
		pwd = prevPwd
		pwdFilePath = prevPwdFilePath
		multiSign = prevMultiSign
		multiSignKeys = prevMultiSignKeys
		privateKey = prevPrivateKey
		signerAddress = prevSignerAddress
		txNonce = prevTxNonce
		for name, was := range changed {
			flags.Lookup(name).Changed = was
		}
	})

	walletPemFile = flags.Lookup("key-file").DefValue
	pwd = ""
	pwdFilePath = ""
	// the multi-files flag appends to this slice once it has been set in the process
	multiSign = nil
	multiSignKeys = nil
	privateKey = nil
	signerAddress = ""
	txNonce = 0
}

// newOperatorWallet writes a throwaway wallet PEM (plaintext when password is empty) and
// returns its path and address.
func newOperatorWallet(t *testing.T, password string) (string, string) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "wallet.pem")
	_, addr, err := tools.CreateWallet(path, password, signing.NewKeyGenerator(ed25519.NewEd25519()), walletPubKeyConverter)
	require.NoError(t, err)

	return path, addr
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()

	buff := &bytes.Buffer{}
	require.NoError(t, logger.AddLogObserver(buff, &logger.PlainFormatter{}))
	t.Cleanup(func() { _ = logger.RemoveLogObserver(buff) })

	return buff
}

// --nonce 1 keeps PersistentPreRunE from asking a node for the account nonce.

func TestKeyLoad_WrongPasswordFails(t *testing.T) {
	isolateKeyState(t)
	keyFile, _ := newOperatorWallet(t, testKeyPassword)

	_, err := runOperator(t, "account", "-k", keyFile, "--password="+testKeyWrongPassword, "--nonce", "1")
	require.Error(t, err)
	assert.ErrorContains(t, err, "failed PEM decryption")
	assert.ErrorContains(t, err, keyFile)
	assert.Nil(t, privateKey)
	assert.Empty(t, signerAddress)
}

// The default key file may be absent, but one that is there and cannot be read must not
// let the command carry on without a sender.
func TestKeyLoad_DefaultKeyFileWrongPasswordFails(t *testing.T) {
	isolateKeyState(t)
	t.Chdir(t.TempDir())
	_, _, err := tools.CreateWallet(walletPemFile, testKeyPassword, signing.NewKeyGenerator(ed25519.NewEd25519()), walletPubKeyConverter)
	require.NoError(t, err)

	_, err = runOperator(t, "account", "--password="+testKeyWrongPassword, "--nonce", "1")
	require.Error(t, err)
	assert.ErrorContains(t, err, "failed PEM decryption")
	assert.Nil(t, privateKey)
	assert.Empty(t, signerAddress)
}

func TestKeyLoad_MissingKeyFileFails(t *testing.T) {
	isolateKeyState(t)
	missing := filepath.Join(t.TempDir(), "absent.pem")

	_, err := runOperator(t, "account", "-k", missing)
	require.EqualError(t, err, "KeyLoaded not found")
}

func TestKeyLoad_MissingDefaultKeyFileWarnsAndContinues(t *testing.T) {
	isolateKeyState(t)
	t.Chdir(t.TempDir())
	logs := captureLogs(t)

	out, err := runOperator(t, "account")
	require.NoError(t, err)
	assert.Contains(t, out, "account actions")
	assert.Contains(t, logs.String(), "KeyLoaded not found")
	assert.Nil(t, privateKey)
	assert.Empty(t, signerAddress)
}

// `-k ""` runs a command without a key, even next to a default key file that would not
// decrypt with the password given.
func TestKeyLoad_EmptyKeyFileWarnsAndContinues(t *testing.T) {
	isolateKeyState(t)
	t.Chdir(t.TempDir())
	_, _, err := tools.CreateWallet(walletPemFile, testKeyPassword, signing.NewKeyGenerator(ed25519.NewEd25519()), walletPubKeyConverter)
	require.NoError(t, err)
	logs := captureLogs(t)

	out, err := runOperator(t, "account", "-k", "")
	require.NoError(t, err)
	assert.Contains(t, out, "account actions")
	assert.Contains(t, logs.String(), "KeyLoaded not found")
	assert.Nil(t, privateKey)
	assert.Empty(t, signerAddress)
}

// An empty -m entry is not a key file, so it is refused.
func TestKeyLoad_MultiSignEmptyFileFails(t *testing.T) {
	isolateKeyState(t)
	keyFile, _ := newOperatorWallet(t, "")

	_, err := runOperator(t, "account", "-k", keyFile, "-m", "", "--nonce", "1")
	require.ErrorContains(t, err, "multi-sign key file path is empty")
	assert.Empty(t, multiSignKeys)
}

func TestKeyLoad_MultiSignWrongPasswordFails(t *testing.T) {
	isolateKeyState(t)
	// a plaintext first key loads whatever the password is, so the failure is the -m file's
	keyFile, _ := newOperatorWallet(t, "")
	multiFile, _ := newOperatorWallet(t, testKeyPassword)

	_, err := runOperator(t, "account", "-k", keyFile, "--nonce", "1", "--password="+testKeyWrongPassword, "-m", multiFile)
	require.Error(t, err)
	assert.ErrorContains(t, err, "failed PEM decryption")
	assert.ErrorContains(t, err, multiFile)
	assert.Empty(t, multiSignKeys)
}

func TestKeyLoad_MultiSignMissingFileFails(t *testing.T) {
	isolateKeyState(t)
	keyFile, _ := newOperatorWallet(t, "")
	loaded, _ := newOperatorWallet(t, "")
	missing := filepath.Join(t.TempDir(), "absent.pem")

	_, err := runOperator(t, "account", "-k", keyFile, "--nonce", "1", "-m", loaded, "-m", missing)
	require.Error(t, err)
	assert.ErrorContains(t, err, missing)
	assert.ErrorContains(t, err, "not found")
}

func TestKeyLoad_MultiSignLoadsEveryFile(t *testing.T) {
	isolateKeyState(t)
	keyFile, addr := newOperatorWallet(t, testKeyPassword)
	first, _ := newOperatorWallet(t, testKeyPassword)
	second, _ := newOperatorWallet(t, "")

	_, err := runOperator(t, "account", "-k", keyFile, "--nonce", "1", "--password="+testKeyPassword, "-m", first, "-m", second)
	require.NoError(t, err)
	assert.Equal(t, addr, signerAddress)
	assert.Equal(t, []string{first, second}, multiSign)
	assert.Len(t, multiSignKeys, 2)
}

func TestExportSK_NoKeyLoadedFails(t *testing.T) {
	isolateKeyState(t)
	t.Chdir(t.TempDir())

	var err error
	require.NotPanics(t, func() {
		_, err = runOperator(t, "account", "export-sk")
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "no key loaded")
	assert.ErrorContains(t, err, walletPemFile)
}

func TestExportSK_KeyLoaded(t *testing.T) {
	isolateKeyState(t)
	keyFile, addr := newOperatorWallet(t, testKeyPassword)

	_, err := runOperator(t, "account", "export-sk", "-k", keyFile, "--password="+testKeyPassword, "--nonce", "1")
	require.NoError(t, err)
	assert.Equal(t, addr, signerAddress)
	assert.NotNil(t, privateKey)
}

// resetImportPathFlag puts import-sk's --path flag back as found: cobra keeps a flag's value
// and its Changed mark between Execute calls.
func resetImportPathFlag(t *testing.T) {
	t.Helper()

	cmd, _, err := rootCmd.Find([]string{"account", "import-sk"})
	require.NoError(t, err)
	flag := cmd.Flags().Lookup("path")
	require.NotNil(t, flag)
	value, changed := flag.Value.String(), flag.Changed
	t.Cleanup(func() {
		_ = flag.Value.Set(value)
		flag.Changed = changed
	})
}

// newEncryptedDefaultKey writes an encrypted ./walletKey.pem in a fresh working directory
// and returns the directory.
func newEncryptedDefaultKey(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	t.Chdir(dir)
	_, _, err := tools.CreateWallet(walletPemFile, testKeyPassword, signing.NewKeyGenerator(ed25519.NewEd25519()), walletPubKeyConverter)
	require.NoError(t, err)

	return dir
}

// newSecretKeyHex returns the hex encoded secret key of a throwaway wallet and its address.
func newSecretKeyHex(t *testing.T) (string, string) {
	t.Helper()

	sk, addr, err := tools.CreateWallet(filepath.Join(t.TempDir(), "source.pem"), "", signing.NewKeyGenerator(ed25519.NewEd25519()), walletPubKeyConverter)
	require.NoError(t, err)

	return string(sk), addr
}

// import-sk writes a key file and does not use the loaded key, so an existing key file it
// cannot decrypt must not stop it.
func TestImportSK_NextToUndecryptableDefaultKey(t *testing.T) {
	isolateKeyState(t)
	resetImportPathFlag(t)
	dir := newEncryptedDefaultKey(t)
	skHex, addr := newSecretKeyHex(t)
	target := filepath.Join(dir, "other.pem")

	_, err := runOperator(t, "account", "import-sk", skHex, "--path", target)
	require.NoError(t, err)

	_, loadedAddr, err := tools.LoadSkPkFromPemFile(target, 0, "")
	require.NoError(t, err)
	assert.Equal(t, addr, loadedAddr)
}

// Replacing a key file that cannot be opened: the import goes through with the new
// password, and the old file is kept as a backup.
func TestImportSK_OverUndecryptableDefaultKey(t *testing.T) {
	isolateKeyState(t)
	resetImportPathFlag(t)
	dir := newEncryptedDefaultKey(t)
	skHex, addr := newSecretKeyHex(t)

	_, err := runOperator(t, "account", "import-sk", skHex, "--password=new-password")
	require.NoError(t, err)

	_, loadedAddr, err := tools.LoadSkPkFromPemFile(walletPemFile, 0, "new-password")
	require.NoError(t, err)
	assert.Equal(t, addr, loadedAddr)

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 2, "the replaced key file is kept as a backup")
}

// create is exempt from key loading in the same way.
func TestCreate_OverUndecryptableDefaultKey(t *testing.T) {
	isolateKeyState(t)
	dir := newEncryptedDefaultKey(t)

	_, err := runOperator(t, "account", "create")
	require.NoError(t, err)

	_, _, err = tools.LoadSkPkFromPemFile(walletPemFile, 0, "")
	require.NoError(t, err)

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 2, "the replaced key file is kept as a backup")
}
