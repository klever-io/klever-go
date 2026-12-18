//go:build go1.27

package vectorgen_test

import (
	"os"
	"testing"

	"github.com/klever-io/klever-go/crypto/signing/keyid/internal/vectorgen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGenerate_MatchesCommittedFile keeps the committed vectors in step with the generator,
// so a hand edit to the file (or a generator change) can't go unnoticed.
func TestGenerate_MatchesCommittedFile(t *testing.T) {
	t.Parallel()

	want, err := os.ReadFile("../../testdata/keyid_vectors.json")
	require.NoError(t, err)

	got, err := vectorgen.Generate()
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got))
}
