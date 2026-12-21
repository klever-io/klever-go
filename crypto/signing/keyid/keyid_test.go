package keyid_test

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/klever-io/klever-go/crypto/pubkeyConverter"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/blake2b"
)

type vectorFile struct {
	Version    int    `json:"version"`
	Domain     string `json:"domain"`
	AddressHRP string `json:"addressHrp"`
	Vectors    []struct {
		Name      string `json:"name"`
		Algorithm uint32 `json:"algorithm"`
		AlgName   string `json:"algorithmName"`
		Seed      string `json:"seed"`
		PublicKey string `json:"publicKey"`
		KeyID     string `json:"keyId"`
		Address   string `json:"address"`
	} `json:"vectors"`
	Invalid []invalidRow `json:"invalid"`
	Pending []invalidRow `json:"pending"`
}

type invalidRow struct {
	Name      string `json:"name"`
	Algorithm uint32 `json:"algorithm"`
	AlgName   string `json:"algorithmName"`
	PublicKey string `json:"publicKey"`
	Error     string `json:"error"`
}

// vectorFileSHA256 pins the whole vector file. The go1.27 tests check that the
// file matches the generator and that each seed gives its public key, but CI
// still runs an older Go; this pin catches any edit on every toolchain. After
// regenerating the file on purpose, update this value in the same change.
const vectorFileSHA256 = "b021d815323e3fcfdc9b157837c74e99d1abe97c7577afec0ee14d222c5b77b3"

func loadVectors(t *testing.T) vectorFile {
	t.Helper()
	data, err := os.ReadFile("testdata/keyid_vectors.json")
	require.NoError(t, err)

	var f vectorFile
	require.NoError(t, json.Unmarshal(data, &f))
	require.Equal(t, 1, f.Version)
	require.Equal(t, keyid.Domain, f.Domain)
	require.Equal(t, "klv", f.AddressHRP)
	require.NotEmpty(t, f.Vectors)
	require.NotEmpty(t, f.Invalid)
	require.NotEmpty(t, f.Pending)
	return f
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	require.NoError(t, err)
	return b
}

func TestKeyID_VectorFileIsPinned(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile("testdata/keyid_vectors.json")
	require.NoError(t, err)
	sum := sha256.Sum256(data)
	assert.Equal(t, vectorFileSHA256, hex.EncodeToString(sum[:]),
		"keyid_vectors.json changed: regenerate it with cmd/keyidvectors and update vectorFileSHA256 together")
}

func TestKeyID_SharedVectors(t *testing.T) {
	t.Parallel()

	f := loadVectors(t)
	converter, err := pubkeyConverter.NewBech32PubkeyConverter(keyid.Size)
	require.NoError(t, err)

	seen := map[keyid.Algorithm]bool{}
	for _, v := range f.Vectors {
		v := v
		t.Run(v.Name, func(t *testing.T) {
			alg := keyid.Algorithm(v.Algorithm)
			assert.Equal(t, v.AlgName, alg.String())

			id, errID := keyid.KeyID(alg, mustHex(t, v.PublicKey))
			require.NoError(t, errID)
			assert.Len(t, id, keyid.Size)
			assert.Equal(t, v.KeyID, hex.EncodeToString(id))
			assert.Equal(t, v.Address, converter.Encode(id))

			decoded, errDecode := converter.Decode(v.Address)
			require.NoError(t, errDecode)
			assert.Equal(t, id, decoded)
		})
		seen[keyid.Algorithm(v.Algorithm)] = true
	}

	// the ticket asks for at least the ed25519 identity case and ML-DSA-44
	assert.True(t, seen[keyid.Ed25519])
	assert.True(t, seen[keyid.MLDSA44])
}

func checkInvalidRows(t *testing.T, rows []invalidRow) {
	sentinels := map[string]error{
		"unknown_algorithm":       keyid.ErrUnknownAlgorithm,
		"format_not_pinned":       keyid.ErrPublicKeyFormatNotPinned,
		"invalid_public_key_size": keyid.ErrInvalidPublicKeySize,
	}

	for _, iv := range rows {
		iv := iv
		t.Run(iv.Name, func(t *testing.T) {
			want, ok := sentinels[iv.Error]
			require.True(t, ok, "unknown error class %q", iv.Error)

			alg := keyid.Algorithm(iv.Algorithm)
			if alg.IsKnown() {
				assert.Equal(t, alg.String(), iv.AlgName)
			} else {
				assert.Empty(t, iv.AlgName)
			}

			id, err := keyid.KeyID(alg, mustHex(t, iv.PublicKey))
			assert.Nil(t, id)
			assert.True(t, errors.Is(err, want), "got %v, want %v", err, want)
		})
	}
}

func TestKeyID_SharedInvalidVectors(t *testing.T) {
	t.Parallel()
	checkInvalidRows(t, loadVectors(t).Invalid)
}

// TestKeyID_SharedPendingVectors checks the rows that describe the registry at
// version 1. A fork that pins an encoding or adds an id must update them and bump the version.
func TestKeyID_SharedPendingVectors(t *testing.T) {
	t.Parallel()
	checkInvalidRows(t, loadVectors(t).Pending)
}

func TestKeyID_SeedPresentForGeneratedKeys(t *testing.T) {
	t.Parallel()

	for _, v := range loadVectors(t).Vectors {
		switch keyid.Algorithm(v.Algorithm) {
		case keyid.Ed25519, keyid.MLDSA44, keyid.MLDSA65, keyid.MLDSA87:
			seed := mustHex(t, v.Seed)
			assert.Len(t, seed, 32, v.Name)
		default:
			assert.Empty(t, v.Seed, v.Name)
		}
	}
}

func TestKeyID_Ed25519SeedsMatchVectors(t *testing.T) {
	t.Parallel()

	for _, v := range loadVectors(t).Vectors {
		if keyid.Algorithm(v.Algorithm) != keyid.Ed25519 || v.Seed == "" {
			continue
		}
		pk := ed25519.NewKeyFromSeed(mustHex(t, v.Seed)).Public().(ed25519.PublicKey)
		assert.Equal(t, v.PublicKey, hex.EncodeToString(pk), v.Name)
	}
}

// TestKeyID_FrozenValue pins one ML-DSA-44 key id outside the vector file, so
// editing the file and the code together can't silently change the consensus value.
func TestKeyID_FrozenValue(t *testing.T) {
	t.Parallel()

	var pk []byte
	for _, v := range loadVectors(t).Vectors {
		if v.Name == "ML-DSA-44, seed 00..1f" {
			pk = mustHex(t, v.PublicKey)
		}
	}
	require.Len(t, pk, 1312)

	id, err := keyid.KeyID(keyid.MLDSA44, pk)
	require.NoError(t, err)
	assert.Equal(t, "8b7bf4d3f2801382", hex.EncodeToString(id[:8]))
}

func TestKeyID_MatchesFormula(t *testing.T) {
	t.Parallel()

	pk := make([]byte, 1312)
	for i := range pk {
		pk[i] = byte(i * 7)
	}

	msg := append([]byte("KLV-KEYID-v1"), 0, 0, 0, 1) // uint32_be(1)
	msg = append(msg, pk...)
	want := blake2b.Sum256(msg)

	got, err := keyid.KeyID(keyid.MLDSA44, pk)
	require.NoError(t, err)
	assert.Equal(t, want[:], got)
}

func TestKeyID_Ed25519IsIdentityAndDoesNotAlias(t *testing.T) {
	t.Parallel()

	pk := make([]byte, 32)
	for i := range pk {
		pk[i] = byte(0xa0 + i)
	}
	original := append([]byte(nil), pk...)

	id, err := keyid.KeyID(keyid.Ed25519, pk)
	require.NoError(t, err)
	assert.Equal(t, original, id)

	id[0] ^= 0xff
	assert.Equal(t, original, pk, "mutating the key id must not change the caller's key")
}

func TestKeyID_DomainSeparatesAlgorithms(t *testing.T) {
	t.Parallel()

	pk := make([]byte, 32)
	pk[0] = 1

	ed, err := keyid.KeyID(keyid.Ed25519, pk)
	require.NoError(t, err)
	slh, err := keyid.KeyID(keyid.SLHDSASHA2128s, pk)
	require.NoError(t, err)

	assert.NotEqual(t, ed, slh)
	assert.Len(t, slh, keyid.Size)
}

func TestKeyID_DoesNotModifyInput(t *testing.T) {
	t.Parallel()

	pk := make([]byte, 1312)
	pk[100] = 9
	original := append([]byte(nil), pk...)

	_, err := keyid.KeyID(keyid.MLDSA44, pk)
	require.NoError(t, err)
	assert.Equal(t, original, pk)
}

// TestAlgorithm_Registry keys the expected names on literal ids, not on the
// constants, so renumbering a constant fails here even if the vectors are
// regenerated with it.
func TestAlgorithm_Registry(t *testing.T) {
	t.Parallel()

	names := map[uint32]string{
		0: "Ed25519",
		1: "ML-DSA-44",
		2: "ML-DSA-65",
		3: "ML-DSA-87",
		4: "FN-DSA-512",
		5: "FN-DSA-1024",
		6: "SLH-DSA-SHA2-128s",
		7: "WebAuthn-ES256",
		8: "Falcon-512-round3",
	}
	for id, name := range names {
		alg := keyid.Algorithm(id)
		assert.True(t, alg.IsKnown(), "id %d", id)
		assert.Equal(t, name, alg.String(), "id %d", id)
	}

	constants := map[uint32]keyid.Algorithm{
		0: keyid.Ed25519,
		1: keyid.MLDSA44,
		2: keyid.MLDSA65,
		3: keyid.MLDSA87,
		4: keyid.FNDSA512,
		5: keyid.FNDSA1024,
		6: keyid.SLHDSASHA2128s,
		7: keyid.WebAuthnES256,
		8: keyid.Falcon512Round3,
	}
	for id, alg := range constants {
		assert.Equal(t, id, uint32(alg), names[id])
	}

	for _, id := range []uint32{9, 10, 255, 0xffffffff} {
		alg := keyid.Algorithm(id)
		assert.False(t, alg.IsKnown(), "id %d", id)
		assert.Contains(t, alg.String(), "Unknown")
		_, ok := alg.PublicKeySize()
		assert.False(t, ok)
	}
}

func TestAlgorithm_PublicKeySize(t *testing.T) {
	t.Parallel()

	// keyed on literal ids, for the same reason as TestAlgorithm_Registry
	pinned := map[uint32]int{
		0: 32,   // Ed25519
		1: 1312, // ML-DSA-44
		2: 1952, // ML-DSA-65
		3: 2592, // ML-DSA-87
		6: 32,   // SLH-DSA-SHA2-128s
	}
	for id, size := range pinned {
		alg := keyid.Algorithm(id)
		got, ok := alg.PublicKeySize()
		assert.True(t, ok, "id %d", id)
		assert.Equal(t, size, got, "id %d", id)
	}

	for _, id := range []uint32{4, 5, 7, 8} {
		alg := keyid.Algorithm(id)
		_, ok := alg.PublicKeySize()
		assert.False(t, ok, alg.String())

		_, err := keyid.KeyID(alg, make([]byte, 897))
		assert.True(t, errors.Is(err, keyid.ErrPublicKeyFormatNotPinned), alg.String())
	}
}

func TestKeyID_NilPublicKey(t *testing.T) {
	t.Parallel()

	for _, alg := range []keyid.Algorithm{keyid.Ed25519, keyid.MLDSA44} {
		id, err := keyid.KeyID(alg, nil)
		assert.Nil(t, id)
		assert.True(t, errors.Is(err, keyid.ErrInvalidPublicKeySize), alg.String())
	}
}

func TestKnown_ListsTheRegistryInOrder(t *testing.T) {
	t.Parallel()

	known := keyid.Known()
	require.Equal(t, []keyid.Algorithm{
		keyid.Ed25519, keyid.MLDSA44, keyid.MLDSA65, keyid.MLDSA87, keyid.FNDSA512,
		keyid.FNDSA1024, keyid.SLHDSASHA2128s, keyid.WebAuthnES256, keyid.Falcon512Round3,
	}, known)
	for _, alg := range known {
		require.True(t, alg.IsKnown(), "%s", alg)
	}

	known[0] = 99
	require.Equal(t, keyid.Ed25519, keyid.Known()[0], "callers get a copy")
}
