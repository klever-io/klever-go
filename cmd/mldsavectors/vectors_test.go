package main

import (
	"encoding/asn1"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klever-io/klever-go/crypto/signing/mldsa44"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	keyIDVectorsPath = "../../crypto/signing/keyid/testdata/keyid_vectors.json"
	mldsaVectorsPath = "../../crypto/signing/keyid/testdata/mldsa44_signature_vectors.json"
)

// TestGenerate_MatchesCommittedFile keeps the committed vectors in step with the generator.
// It keeps the published randomized row as is; the SHA-256 pin in crypto/signing/mldsa44
// catches a change to that row.
func TestGenerate_MatchesCommittedFile(t *testing.T) {
	t.Parallel()

	want, err := os.ReadFile(mldsaVectorsPath)
	require.NoError(t, err)

	got, err := generate(keyIDVectorsPath, want)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got))
}

func TestGenerate_MakesARandomizedRowWhenThereIsNone(t *testing.T) {
	t.Parallel()

	first, err := generate(keyIDVectorsPath, nil)
	require.NoError(t, err)

	var f file
	require.NoError(t, json.Unmarshal(first, &f))
	require.Len(t, f.Randomized, 1)
	assert.Equal(t, randomizedRow, f.Randomized[0].Name)

	again, err := generate(keyIDVectorsPath, first)
	require.NoError(t, err)
	assert.Equal(t, string(first), string(again), "a rerun keeps the randomized row")
}

func TestGenerate_RefusesToDropThePublishedRandomizedRow(t *testing.T) {
	t.Parallel()

	_, err := generate(keyIDVectorsPath, []byte(`{"randomized":[]}`))
	assert.ErrorContains(t, err, "append-only")
}

func TestGenerate_RejectsBadInput(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
		return p
	}
	_, err := generate(filepath.Join(dir, "missing.json"), nil)
	assert.Error(t, err, "missing file")

	_, err = generate(write("bad.json", "{"), nil)
	assert.Error(t, err, "malformed JSON")

	_, err = generate(write("empty.json", `{"vectors":[]}`), nil)
	assert.ErrorContains(t, err, "is required")

	_, err = generate(write("wrongalg.json", `{"vectors":[{"name":"`+seedRows[0]+`","algorithm":2}]}`), nil)
	assert.ErrorContains(t, err, "is not ML-DSA-44")

	_, err = generate(write("badseed.json", `{"vectors":[{"name":"`+seedRows[0]+`","algorithm":1,"seed":"zz"}]}`), nil)
	assert.ErrorContains(t, err, "seed")

	_, err = generate(write("shortseed.json", `{"vectors":[{"name":"`+seedRows[0]+`","algorithm":1,"seed":"00"}]}`), nil)
	assert.ErrorContains(t, err, "seed")

	_, err = generate(write("otherpk.json", `{"vectors":[{"name":"`+seedRows[0]+`","algorithm":1,"seed":"`+
		strings.Repeat("00", 32)+`","publicKey":"00"}]}`), nil)
	assert.ErrorContains(t, err, "does not generate the listed public key")

	_, err = generate(keyIDVectorsPath, []byte("{"))
	assert.ErrorContains(t, err, "existing vectors")

	_, err = generate(keyIDVectorsPath, []byte(`{"randomized":[{"name":"`+randomizedRow+`","signature":"zz"}]}`))
	assert.ErrorContains(t, err, "existing randomized row")

	_, err = generate(keyIDVectorsPath, []byte(`{"randomized":[{"name":"`+randomizedRow+`","signature":"00"}]}`))
	assert.ErrorContains(t, err, "existing randomized row", "a stored signature that no longer verifies")
}

func TestMalformedRows_NeedsAHintItCanBreak(t *testing.T) {
	t.Parallel()

	signature := make([]byte, mldsa44.SignatureSize)
	_, err := malformedRows(key{row: "no indices"}, nil, signature)
	assert.ErrorContains(t, err, "no indices")

	signature[hintCounts], signature[mldsa44.SignatureSize-2], signature[mldsa44.SignatureSize-1] = 2, 2, 2
	_, err = malformedRows(key{row: "none in the last polynomial"}, nil, signature)
	assert.ErrorContains(t, err, "none in the last polynomial")

	signature[mldsa44.SignatureSize-1] = hintSlots
	_, err = malformedRows(key{row: "full hint"}, nil, signature)
	assert.ErrorContains(t, err, "full hint")
}

func TestSHA512OID_IsTheDEREncoding(t *testing.T) {
	t.Parallel()

	want, err := asn1.Marshal(asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 3})
	require.NoError(t, err)
	assert.Equal(t, want, sha512OID)
}
