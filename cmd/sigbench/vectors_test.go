package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"

	c44 "github.com/cloudflare/circl/sign/mldsa/mldsa44"
	"github.com/klever-io/klever-go/crypto/signing/mldsa44"
)

// The shared vectors are made with Go's crypto/mldsa. These tests check them
// against an independent implementation, Cloudflare's CIRCL, so a bug shared
// by the generator and the node's verifier can't hide in the file.
const (
	signatureVectorsPath = "../../crypto/signing/keyid/testdata/mldsa44_signature_vectors.json"
	keyIDVectorsPath     = "../../crypto/signing/keyid/testdata/keyid_vectors.json"

	fieldMessage   = "message"
	fieldSignature = "signature"
)

type signatureRow struct {
	Name      string `json:"name"`
	KeyIDRow  string `json:"keyIdRow"`
	PublicKey string `json:"publicKey"`
	Message   string `json:"message"`
	Signature string `json:"signature"`
	Error     string `json:"error"`
}

type signatureVectors struct {
	Context    string         `json:"context"`
	Valid      []signatureRow `json:"valid"`
	Randomized []signatureRow `json:"randomized"`
	Invalid    []signatureRow `json:"invalid"`
}

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func unhex(t *testing.T, name, field, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("%s: %s: %v", name, field, err)
	}
	return b
}

// circlVerify reports whether CIRCL accepts the row under the file's context.
func circlVerify(t *testing.T, row signatureRow, context string) bool {
	t.Helper()
	var key c44.PublicKey
	if key.UnmarshalBinary(unhex(t, row.Name, "publicKey", row.PublicKey)) != nil {
		return false
	}
	return c44.Verify(&key, unhex(t, row.Name, fieldMessage, row.Message), []byte(context),
		unhex(t, row.Name, fieldSignature, row.Signature))
}

func TestMLDSA44Vectors_VerifyWithCIRCL(t *testing.T) {
	var v signatureVectors
	readJSON(t, signatureVectorsPath, &v)
	if v.Context != mldsa44.Context {
		t.Fatalf("the file's context is %q, the node's is %q", v.Context, mldsa44.Context)
	}
	if len(v.Valid) == 0 || len(v.Randomized) == 0 || len(v.Invalid) == 0 {
		t.Fatalf("expected valid, randomized and invalid rows, got %d, %d, %d",
			len(v.Valid), len(v.Randomized), len(v.Invalid))
	}

	for _, row := range append(append([]signatureRow{}, v.Valid...), v.Randomized...) {
		if !circlVerify(t, row, v.Context) {
			t.Errorf("%s: CIRCL rejects a signature the file lists as valid", row.Name)
		}
	}
	for _, row := range v.Invalid {
		if circlVerify(t, row, v.Context) {
			t.Errorf("%s: CIRCL accepts a signature the file lists as invalid (%s)", row.Name, row.Error)
		}
	}
}

// TestMLDSA44Vectors_CIRCLSignsTheSameBytes re-signs every deterministic row
// with CIRCL from the key id row's seed: FIPS 204 deterministic signing has
// one answer, so the bytes must match the file's.
func TestMLDSA44Vectors_CIRCLSignsTheSameBytes(t *testing.T) {
	var v signatureVectors
	readJSON(t, signatureVectorsPath, &v)
	var ids struct {
		Vectors []struct {
			Name string `json:"name"`
			Seed string `json:"seed"`
		} `json:"vectors"`
	}
	readJSON(t, keyIDVectorsPath, &ids)
	seeds := make(map[string]string, len(ids.Vectors))
	for _, row := range ids.Vectors {
		seeds[row.Name] = row.Seed
	}

	for _, row := range v.Valid {
		var seed [c44.SeedSize]byte
		if copy(seed[:], unhex(t, row.Name, "seed", seeds[row.KeyIDRow])) != c44.SeedSize {
			t.Fatalf("%s: key id row %q has no %d-byte seed", row.Name, row.KeyIDRow, c44.SeedSize)
		}
		pub, priv := c44.NewKeyFromSeed(&seed)
		pubBytes, err := pub.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}
		if hex.EncodeToString(pubBytes) != row.PublicKey {
			t.Errorf("%s: CIRCL derives another public key from the seed", row.Name)
			continue
		}
		sig := make([]byte, c44.SignatureSize)
		if err = c44.SignTo(priv, unhex(t, row.Name, fieldMessage, row.Message), []byte(v.Context), false, sig); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(sig, unhex(t, row.Name, fieldSignature, row.Signature)) {
			t.Errorf("%s: CIRCL's deterministic signature differs from the file's", row.Name)
		}
	}
}
