package pqsig

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

type forks bool

func (f forks) PQSignaturesV1() bool { return bool(f) }

// KLC-3240: every algorithm is complete and waits for a fork
func TestAlgorithms_AreCompleteAndGated(t *testing.T) {
	t.Parallel()

	for alg, info := range algorithms {
		assert.True(t, alg.IsKnown(), "%s is not in the keyid registry", alg)
		assert.Positive(t, info.signatureSize, alg.String())
		assert.NotNil(t, info.verify, alg.String())
		assert.NotNil(t, info.verifyProof, alg.String())
		if assert.NotNil(t, info.enabled, alg.String()) {
			assert.False(t, Enabled(alg, forks(false)), "%s is enabled before any fork", alg)
			assert.True(t, Enabled(alg, forks(true)), "%s is never enabled", alg)
		}
	}
}
