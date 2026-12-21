package process

import (
	"sort"

	"github.com/klever-io/klever-go/crypto/signing/keyid"
)

// EnabledEnvelopeAlgorithms returns the algorithms the envelope accepts, in ascending order
func EnabledEnvelopeAlgorithms() []keyid.Algorithm {
	ids := make([]keyid.Algorithm, 0, len(envelopeAlgorithms))
	for alg := range envelopeAlgorithms {
		ids = append(ids, alg)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}
