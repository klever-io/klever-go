//go:build go1.27

package main

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGenerate_MatchesCommittedFile keeps the committed vectors in step with the generator,
// so a hand edit to the file (or a generator change) can't go unnoticed.
func TestGenerate_MatchesCommittedFile(t *testing.T) {
	t.Parallel()

	want, err := os.ReadFile("../../crypto/signing/keyid/testdata/keyid_vectors.json")
	require.NoError(t, err)

	got, err := generate()
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got))
}
