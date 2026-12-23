package pqsig

import (
	"reflect"
	"testing"

	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/stretchr/testify/assert"
)

// onlyFork has one fork active, named by its Forks method; "" has none
type onlyFork string

func (f onlyFork) PQSignaturesV1() bool { return f == "PQSignaturesV1" }

func enabledBy(fork onlyFork) []keyid.Algorithm {
	var enabled []keyid.Algorithm
	for alg := range algorithms {
		if Enabled(alg, fork) {
			enabled = append(enabled, alg)
		}
	}
	return enabled
}

func TestAlgorithms_AreComplete(t *testing.T) {
	t.Parallel()

	for alg, info := range algorithms {
		assert.True(t, alg.IsKnown(), "%s is not in the keyid registry", alg)
		_, pinned := alg.PublicKeySize()
		assert.True(t, pinned, "%s has no public key size", alg)
		assert.NotNil(t, info.enabled, alg.String())
		assert.Positive(t, info.signatureSize, alg.String())
		assert.NotNil(t, info.verify, alg.String())
		assert.NotNil(t, info.verifyProof, alg.String())
	}
}

// KLC-3240: every algorithm waits for a fork of its own
func TestAlgorithms_EachHasItsOwnFork(t *testing.T) {
	t.Parallel()

	assert.Empty(t, enabledBy(""), "enabled before any fork")

	forks := reflect.TypeFor[Forks]()
	assert.Equal(t, len(algorithms), forks.NumMethod(), "one fork for each algorithm")
	for i := range forks.NumMethod() {
		fork := forks.Method(i).Name
		assert.Len(t, enabledBy(onlyFork(fork)), 1, "%s must enable exactly one algorithm", fork)
	}
}
