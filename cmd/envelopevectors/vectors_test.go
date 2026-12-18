package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	keyIDVectorsPath    = "../../crypto/signing/keyid/testdata/keyid_vectors.json"
	envelopeVectorsPath = "../../crypto/signing/keyid/testdata/envelope_vectors.json"
)

// TestGenerate_MatchesCommittedFile keeps the committed vectors in step with the generator,
// so a hand edit to the file (or a generator change) can't go unnoticed.
func TestGenerate_MatchesCommittedFile(t *testing.T) {
	t.Parallel()

	want, err := os.ReadFile(envelopeVectorsPath)
	require.NoError(t, err)

	got, err := generate(keyIDVectorsPath)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got))
}

func TestGenerate_RejectsBadKeyIDVectors(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
		return p
	}

	_, err := generate(filepath.Join(dir, "missing.json"))
	assert.Error(t, err, "missing file")

	_, err = generate(write("bad.json", "{"))
	assert.Error(t, err, "malformed JSON")

	_, err = generate(write("empty.json", `{"vectors":[]}`))
	assert.ErrorContains(t, err, "are required")

	_, err = generate(write("wrongid.json", `{"vectors":[{"name":"`+ed25519Row+
		`","algorithm":0,"publicKey":"d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a","keyId":"00"}]}`))
	assert.ErrorContains(t, err, "does not match keyid.KeyID")

	_, err = generate(write("badhex.json", `{"vectors":[{"name":"`+ed25519Row+`","algorithm":0,"publicKey":"zz","keyId":"00"}]}`))
	assert.Error(t, err, "bad hex")
}
