package transaction_test

import (
	"math"
	"testing"

	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/tools/marshal"
	"github.com/stretchr/testify/require"
)

// signatureAlgorithmPins pairs every SignatureAlgorithm with its crypto/signing/keyid
// registry id. keyid is the consensus source; the proto enum only names the ids for the
// SDKs that generate code from the protos.
var signatureAlgorithmPins = map[transaction.SignatureAlgorithm]keyid.Algorithm{
	transaction.SignatureAlgorithm_SigEd25519:         keyid.Ed25519,
	transaction.SignatureAlgorithm_SigMLDSA44:         keyid.MLDSA44,
	transaction.SignatureAlgorithm_SigMLDSA65:         keyid.MLDSA65,
	transaction.SignatureAlgorithm_SigMLDSA87:         keyid.MLDSA87,
	transaction.SignatureAlgorithm_SigFNDSA512:        keyid.FNDSA512,
	transaction.SignatureAlgorithm_SigFNDSA1024:       keyid.FNDSA1024,
	transaction.SignatureAlgorithm_SigSLHDSASHA2128s:  keyid.SLHDSASHA2128s,
	transaction.SignatureAlgorithm_SigWebAuthnES256:   keyid.WebAuthnES256,
	transaction.SignatureAlgorithm_SigFalcon512Round3: keyid.Falcon512Round3,
}

func TestSignatureAlgorithm_PinnedToKeyIDRegistry(t *testing.T) {
	t.Parallel()

	t.Run("every enum value has its keyid id", func(t *testing.T) {
		t.Parallel()

		require.Len(t, transaction.SignatureAlgorithm_name, len(signatureAlgorithmPins),
			"a SignatureAlgorithm value was added without a pin to keyid")
		for value, name := range transaction.SignatureAlgorithm_name {
			alg, ok := signatureAlgorithmPins[transaction.SignatureAlgorithm(value)]
			require.True(t, ok, "%s (%d) has no keyid pin", name, value)
			require.Equal(t, uint32(alg), uint32(value), "%s must equal keyid %s", name, alg)
			require.True(t, alg.IsKnown(), "%s is not in the keyid registry", name)
		}
	})

	t.Run("every keyid id has an enum value", func(t *testing.T) {
		t.Parallel()

		known := 0
		for id := uint32(0); id <= math.MaxUint8; id++ {
			if !keyid.Algorithm(id).IsKnown() {
				continue
			}
			known++
			_, ok := transaction.SignatureAlgorithm_name[int32(id)]
			require.True(t, ok, "keyid %s (%d) has no SignatureAlgorithm value", keyid.Algorithm(id), id)
		}
		require.Equal(t, len(signatureAlgorithmPins), known)
	})
}

// The enum on the wire (AccKey) and the uint32 in account state (Key) must encode an id to
// the same varint, so a signer encodes to the same bytes in both messages.
func TestSignatureAlgorithm_AccKeyEncodesLikeStateKey(t *testing.T) {
	t.Parallel()

	m := &marshal.ProtoMarshalizer{}
	for alg := range signatureAlgorithmPins {
		wire, err := m.Marshal(&transaction.AccKey{
			Address: []byte{1, 2, 3}, Weight: 2, Algorithm: alg, PublicKey: []byte{4, 5},
		})
		require.NoError(t, err)
		stored, err := m.Marshal(&state.Key{
			Address: []byte{1, 2, 3}, Weight: 2, Algorithm: uint32(alg), PublicKey: []byte{4, 5},
		})
		require.NoError(t, err)
		require.Equal(t, wire, stored, "%s", alg)
	}
}
