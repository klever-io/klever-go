package main

import (
	"sort"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// keylessCommands is every command that runs without loading the key file, and how. A
// command belongs here only if neither it nor a helper it calls reads privateKey,
// signerAddress or multiSignKeys.
var keylessCommands = map[string]string{
	"operator account create":         skipKeyLoadAlways,
	"operator account import-sk":      skipKeyLoadAlways,
	"operator account balance":        skipKeyLoadWithAddress,
	"operator account info":           skipKeyLoadWithAddress,
	"operator broadcast":              skipKeyLoadAlways,
	"operator fb":                     skipKeyLoadAlways,
	"operator helper convert-address": skipKeyLoadAlways,
	"operator ms append":              skipKeyLoadAlways,
	"operator ms broadcast":           skipKeyLoadAlways,
	"operator ms by-address":          skipKeyLoadAlways,
	"operator ms by-hash":             skipKeyLoadAlways,
	"operator ms decode":              skipKeyLoadAlways,
	"operator ms encode":              skipKeyLoadAlways,
	"operator sc parse-output":        skipKeyLoadAlways,
	"operator sc run-scenarios":       skipKeyLoadAlways,
	"operator tx-by-id":               skipKeyLoadAlways,
	"operator version":                skipKeyLoadAlways,
}

func walkCommands(cmd *cobra.Command, visit func(*cobra.Command)) {
	visit(cmd)
	for _, sub := range cmd.Commands() {
		walkCommands(sub, visit)
	}
}

// versionCommand is registered in main(), which tests do not run.
func versionCommand(t *testing.T) *cobra.Command {
	t.Helper()

	for _, cmd := range rootCmd.Commands() {
		if cmd.Name() == "version" {
			return cmd
		}
	}

	return nil
}

// The set of keyless commands is pinned: annotating a command that signs, or dropping the
// annotation from one listed here, has to be a deliberate change to this list.
func TestKeylessCommandsArePinned(t *testing.T) {
	expected := map[string]string{}
	for path, mode := range keylessCommands {
		expected[path] = mode
	}
	if versionCommand(t) == nil {
		delete(expected, "operator version")
	}

	found := map[string]string{}
	walkCommands(rootCmd, func(cmd *cobra.Command) {
		if mode, ok := cmd.Annotations[skipKeyLoadAnnotation]; ok {
			found[cmd.CommandPath()] = mode
		}
	})

	assert.Equal(t, expected, found)
}

func TestSkipsKeyLoad(t *testing.T) {
	find := func(args ...string) *cobra.Command {
		cmd, _, err := rootCmd.Find(args)
		require.NoError(t, err)
		return cmd
	}

	always := find("helper", "convert-address")
	assert.True(t, skipsKeyLoad(always, nil))
	assert.True(t, skipsKeyLoad(always, []string{"klv1"}))

	// the address defaults to the loaded key's when it is not given
	withAddress := find("account", "balance")
	assert.False(t, skipsKeyLoad(withAddress, nil))
	assert.True(t, skipsKeyLoad(withAddress, []string{"klv1"}))

	needsKey := [][]string{
		{"sign"},
		{"ms", "sign"},
		{"account", "send"},
		{"account", "address"},
		{"account", "export-sk"},
		{"account", "allowance"},
		{"account"},
	}
	for _, path := range needsKey {
		cmd := find(path...)
		assert.Falsef(t, skipsKeyLoad(cmd, []string{"klv1"}), "%v must load the key", path)
	}
}

// Every command not listed as keyless still stops on a key file it cannot load.
func TestKeyLoad_EveryOtherCommandIsStrict(t *testing.T) {
	var strict []string
	walkCommands(rootCmd, func(cmd *cobra.Command) {
		if _, keyless := keylessCommands[cmd.CommandPath()]; keyless {
			return
		}
		if isCompletionRequest(cmd) || cmd.Name() == "help" {
			return
		}
		assert.Falsef(t, skipsKeyLoad(cmd, []string{"arg"}), "%s must load the key", cmd.CommandPath())
		strict = append(strict, cmd.CommandPath())
	})

	sort.Strings(strict)
	assert.Contains(t, strict, "operator sign")
	assert.Contains(t, strict, "operator ms sign")
	assert.Greater(t, len(strict), 30)
}

// A command that never uses the key runs next to a default key file that cannot be
// decrypted; one that needs the key's address still stops there.
func TestKeylessCommand_NextToUndecryptableDefaultKey(t *testing.T) {
	isolateKeyState(t)
	newEncryptedDefaultKey(t)
	_, addr := newSecretKeyHex(t)

	_, err := runOperator(t, "helper", "convert-address", addr)
	require.NoError(t, err)

	_, err = runOperator(t, "account", "balance")
	require.ErrorContains(t, err, "encrypted key, must provide password")
}
