package utils

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/crypto/pubkeyConverter"
	"github.com/klever-io/klever-go/crypto/signing"
	"github.com/klever-io/klever-go/crypto/signing/ed25519"
	"github.com/klever-io/klever-go/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testWalletPassword = "right-password"

func newTestConverter(t *testing.T) core.PubkeyConverter {
	t.Helper()

	conv, err := pubkeyConverter.NewBech32PubkeyConverter(32)
	require.NoError(t, err)

	return conv
}

// newTestWallet writes a throwaway wallet PEM (plaintext when password is empty) and
// returns its path and address.
func newTestWallet(t *testing.T, conv core.PubkeyConverter, password string) (string, string) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "wallet.pem")
	_, addr, err := tools.CreateWallet(path, password, signing.NewKeyGenerator(ed25519.NewEd25519()), conv)
	require.NoError(t, err)

	return path, addr
}

func requireNoKey(t *testing.T, sk []byte, pk []byte, addr string) {
	t.Helper()

	assert.Empty(t, sk)
	assert.Empty(t, pk)
	assert.Empty(t, addr)
}

func TestLoadKey_CorrectPassword(t *testing.T) {
	conv := newTestConverter(t)
	path, wantAddr := newTestWallet(t, conv, testWalletPassword)

	sk, pk, addr, err := LoadKey(path, 0, conv, testWalletPassword, "")
	require.NoError(t, err)
	assert.Len(t, sk, 64)
	assert.Len(t, pk, 32)
	assert.Equal(t, wantAddr, addr)
}

func TestLoadKey_PlaintextKey(t *testing.T) {
	conv := newTestConverter(t)
	path, wantAddr := newTestWallet(t, conv, "")

	sk, pk, addr, err := LoadKey(path, 0, conv, "", "")
	require.NoError(t, err)
	assert.Len(t, sk, 64)
	assert.Len(t, pk, 32)
	assert.Equal(t, wantAddr, addr)
}

func TestLoadKey_WrongPasswordIsAnError(t *testing.T) {
	conv := newTestConverter(t)
	path, _ := newTestWallet(t, conv, testWalletPassword)

	_, _, cause := tools.LoadSkPkFromPemFile(path, 0, "wrong-password")
	require.Error(t, cause)

	sk, pk, addr, err := LoadKey(path, 0, conv, "wrong-password", "")
	require.Error(t, err)
	assert.ErrorContains(t, err, "failed PEM decryption")
	assert.ErrorContains(t, err, path)
	assert.ErrorContains(t, err, cause.Error())
	assert.NotContains(t, err.Error(), "wrong-password")
	requireNoKey(t, sk, pk, addr)
}

func TestLoadKey_EncryptedKeyWithoutPasswordIsAnError(t *testing.T) {
	conv := newTestConverter(t)
	path, _ := newTestWallet(t, conv, testWalletPassword)

	sk, pk, addr, err := LoadKey(path, 0, conv, "", "")
	require.Error(t, err)
	assert.ErrorContains(t, err, "encrypted key, must provide password")
	assert.ErrorContains(t, err, path)
	requireNoKey(t, sk, pk, addr)
}

func TestLoadKey_InvalidPemIsAnError(t *testing.T) {
	conv := newTestConverter(t)
	path := filepath.Join(t.TempDir(), "wallet.pem")
	require.NoError(t, os.WriteFile(path, []byte("this is not a pem file"), 0o600))

	sk, pk, addr, err := LoadKey(path, 0, conv, "", "")
	require.Error(t, err)
	assert.True(t, errors.Is(err, tools.ErrPemFileIsInvalid), err)
	assert.ErrorContains(t, err, path)
	requireNoKey(t, sk, pk, addr)
}

func TestLoadKey_EmptyFileIsAnError(t *testing.T) {
	conv := newTestConverter(t)
	path := filepath.Join(t.TempDir(), "wallet.pem")
	require.NoError(t, os.WriteFile(path, nil, 0o600))

	sk, pk, addr, err := LoadKey(path, 0, conv, "", "")
	require.Error(t, err)
	assert.True(t, errors.Is(err, tools.ErrEmptyFile), err)
	requireNoKey(t, sk, pk, addr)
}

// A key file that is simply absent is not a failure here: the caller decides what an
// absent file means (the operator tolerates a missing default key file).
func TestLoadKey_MissingFileIsNotAnError(t *testing.T) {
	conv := newTestConverter(t)
	missing := filepath.Join(t.TempDir(), "absent.pem")

	sk, pk, addr, err := LoadKey(missing, 0, conv, "", "")
	require.NoError(t, err)
	requireNoKey(t, sk, pk, addr)

	// a password does not turn an absent file into a failure either
	sk, pk, addr, err = LoadKey(missing, 0, conv, testWalletPassword, "")
	require.NoError(t, err)
	requireNoKey(t, sk, pk, addr)
}

// An empty path names no key file; it must not be resolved to the working directory.
func TestLoadKey_EmptyPathIsNotAnError(t *testing.T) {
	conv := newTestConverter(t)

	sk, pk, addr, err := LoadKey("", 0, conv, "", "")
	require.NoError(t, err)
	requireNoKey(t, sk, pk, addr)
}

// The file being absent is recognised by error type, not by text: a broken key file
// whose path contains the not-found wording must still fail.
func TestLoadKey_NotFoundIsMatchedByTypeNotText(t *testing.T) {
	conv := newTestConverter(t)
	dir := filepath.Join(t.TempDir(), "no such file or directory")
	require.NoError(t, os.Mkdir(dir, 0o700))
	path := filepath.Join(dir, "cannot find the file specified.pem")
	require.NoError(t, os.WriteFile(path, []byte("this is not a pem file"), 0o600))

	sk, pk, addr, err := LoadKey(path, 0, conv, "", "")
	require.Error(t, err)
	assert.True(t, errors.Is(err, tools.ErrPemFileIsInvalid), err)
	requireNoKey(t, sk, pk, addr)
}
