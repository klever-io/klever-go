package keyid_test

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"testing"

	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/blake2b"
	"google.golang.org/protobuf/proto"
)

func TestPossessionMessage_IsBLAKE2bOfTheDomainAndKeyID(t *testing.T) {
	t.Parallel()

	keyID := bytes.Repeat([]byte{0xab}, keyid.Size)
	got, err := keyid.PossessionMessage(keyID)
	require.NoError(t, err)

	want := blake2b.Sum256(append([]byte("KLV-KEYPROOF-v1"), keyID...))
	assert.Equal(t, want[:], got)
	assert.Len(t, got, 32)
}

// TestPossessionMessage_Vector pins the message for the all-zero key id, so the SDKs can
// check their implementation against a fixed value.
func TestPossessionMessage_Vector(t *testing.T) {
	t.Parallel()

	got, err := keyid.PossessionMessage(make([]byte, keyid.Size))
	require.NoError(t, err)
	assert.Equal(t, "72a12a312c07e1c0e76a1e3932ec552b3b80f6a3243a8519641a1f47f2db4b9f", hex.EncodeToString(got))
}

func TestPossessionMessage_RejectsAKeyIDOfTheWrongSize(t *testing.T) {
	t.Parallel()

	for _, n := range []int{0, keyid.Size - 1, keyid.Size + 1} {
		_, err := keyid.PossessionMessage(make([]byte, n))
		assert.Error(t, err, "size %d", n)
	}
}

func TestPossessionMessage_DiffersFromTheKeyIDHash(t *testing.T) {
	t.Parallel()

	keyID := bytes.Repeat([]byte{0x11}, keyid.Size)
	msg, err := keyid.PossessionMessage(keyID)
	require.NoError(t, err)
	assert.NotEqual(t, keyID, msg)
}

// A proof is a signature over BLAKE2b-256(preimage). A transaction signature is over the
// same hash of the received RawData bytes. The preimage never decodes as RawData, so a
// proof can never stand in for a transaction signature.
func TestPossessionMessage_PreimageIsNeverATransaction(t *testing.T) {
	t.Parallel()

	keyIDs := [][]byte{make([]byte, keyid.Size), bytes.Repeat([]byte{0xff}, keyid.Size)}
	for i := 0; i < 64; i++ {
		id := make([]byte, keyid.Size)
		_, err := rand.Read(id)
		require.NoError(t, err)
		keyIDs = append(keyIDs, id)
	}

	for _, id := range keyIDs {
		preimage := append([]byte(keyid.PossessionDomain), id...)
		err := proto.Unmarshal(preimage, &transaction.Transaction_Raw{})
		assert.Error(t, err, "key id %x", id)
	}
}
