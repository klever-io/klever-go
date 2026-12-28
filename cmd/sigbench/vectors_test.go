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
	Context      string         `json:"context"`
	Valid        []signatureRow `json:"valid"`
	Randomized   []signatureRow `json:"randomized"`
	Invalid      []signatureRow `json:"invalid"`
	Possession   []signatureRow `json:"possession"`
	BadProofs    []signatureRow `json:"possessionInvalid"`
	ProofContext string         `json:"possessionContext"`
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

	if len(v.Possession) == 0 || len(v.BadProofs) == 0 {
		t.Fatal("expected possession and possessionInvalid rows")
	}
	if v.ProofContext != mldsa44.ProofContext {
		t.Fatalf("the file's proof context is %q, the node's is %q", v.ProofContext, mldsa44.ProofContext)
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
	for _, row := range v.Possession {
		if !circlVerify(t, row, v.ProofContext) {
			t.Errorf("%s: CIRCL rejects a proof the file lists as valid", row.Name)
		}
		if circlVerify(t, row, v.Context) {
			t.Errorf("%s: CIRCL accepts a proof as a transaction signature", row.Name)
		}
	}
	for _, row := range v.BadProofs {
		if circlVerify(t, row, v.ProofContext) {
			t.Errorf("%s: CIRCL accepts a proof the file lists as invalid (%s)", row.Name, row.Error)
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

// repairs turns each invalid row back into a good signature, to show the row is one defect away
// from valid: a row that fails for some other reason would let a lax verifier pass it
var repairs = map[string]func(t *testing.T, bad, good signatureRow, context string) bool{
	"signed with the empty context": func(t *testing.T, bad, _ signatureRow, _ string) bool {
		return circlVerify(t, bad, "")
	},
	"signed with another context (\"klever-tx-v2\")": func(t *testing.T, bad, _ signatureRow, _ string) bool {
		return circlVerify(t, bad, "klever-tx-v2")
	},
	"one bit of the signature flipped": func(t *testing.T, bad, good signatureRow, _ string) bool {
		return oneBitApart(t, bad.Signature, good.Signature)
	},
	"one bit of the message flipped": func(t *testing.T, bad, good signatureRow, context string) bool {
		if !oneBitApart(t, bad.Message, good.Message) {
			return false
		}
		bad.Message = good.Message
		return circlVerify(t, bad, context)
	},
	"signature one byte short (2,419 bytes)": func(_ *testing.T, bad, good signatureRow, _ string) bool {
		return bad.Signature == good.Signature[:len(good.Signature)-2]
	},
	"signature one byte long (2,421 bytes)": func(_ *testing.T, bad, good signatureRow, _ string) bool {
		return bad.Signature == good.Signature+"00"
	},
	"verified against another seed's public key": func(t *testing.T, bad, good signatureRow, context string) bool {
		bad.PublicKey = good.PublicKey
		return circlVerify(t, bad, context)
	},
	"public key one byte short (1,311 bytes)": func(_ *testing.T, bad, good signatureRow, _ string) bool {
		return bad.PublicKey == good.PublicKey[:len(good.PublicKey)-2] && bad.Signature == good.Signature
	},
	// CIRCL has no HashML-DSA mode, so this only checks the row's shape: no second implementation
	// confirms the signature. cmd/mldsavectors checks its external-mu path on the pure signature.
	"HashML-DSA (SHA-512) signature, same key, message and context": func(_ *testing.T, bad, good signatureRow, _ string) bool {
		return bad.PublicKey == good.PublicKey && bad.Message == good.Message && bad.Signature != good.Signature
	},
	"malformed: a response coefficient out of range": func(t *testing.T, bad, good signatureRow, _ string) bool {
		return differOnlyIn(t, bad.Signature, good.Signature, 32, 35)
	},
	"malformed: hint indices out of order": func(t *testing.T, bad, good signatureRow, _ string) bool {
		signature := unhex(t, bad.Name, fieldSignature, bad.Signature)
		signature[2336], signature[2337] = signature[2337], signature[2336]
		return bad.Signature != good.Signature && hex.EncodeToString(signature) == good.Signature
	},
	"malformed: an unused hint slot is not zero": func(t *testing.T, bad, good signatureRow, _ string) bool {
		signature := unhex(t, bad.Name, fieldSignature, good.Signature)
		used := 2336 + int(signature[2419])
		return signature[used] == 0 && differOnlyIn(t, bad.Signature, good.Signature, used, used+1)
	},
	"malformed: hint count above 80": func(t *testing.T, bad, good signatureRow, _ string) bool {
		return differOnlyIn(t, bad.Signature, good.Signature, 2419, 2420)
	},
	"malformed: a hint index repeated": func(t *testing.T, bad, good signatureRow, _ string) bool {
		signature := unhex(t, bad.Name, fieldSignature, bad.Signature)
		last := 2336 + int(signature[2419]) - 1
		repeated := signature[last] == signature[last-1]
		signature[last] = 0
		signature[2419]--
		return repeated && hex.EncodeToString(signature) == good.Signature
	},
}

// differOnlyIn reports whether two hex strings differ, and only in the bytes from start to end
func differOnlyIn(t *testing.T, a, b string, start, end int) bool {
	t.Helper()
	x, y := unhex(t, "differOnlyIn", "a", a), unhex(t, "differOnlyIn", "b", b)
	return len(x) == len(y) && !bytes.Equal(x, y) && bytes.Equal(x[:start], y[:start]) && bytes.Equal(x[end:], y[end:])
}

// oneBitApart reports whether two hex strings of the same length differ in exactly one bit
func oneBitApart(t *testing.T, a, b string) bool {
	t.Helper()
	x, y := unhex(t, "oneBitApart", "a", a), unhex(t, "oneBitApart", "b", b)
	if len(x) != len(y) {
		return false
	}
	bits := 0
	for i := range x {
		for d := x[i] ^ y[i]; d != 0; d &= d - 1 {
			bits++
		}
	}
	return bits == 1
}

func TestMLDSA44Vectors_InvalidRowsAreNearMisses(t *testing.T) {
	var v signatureVectors
	readJSON(t, signatureVectorsPath, &v)
	good := v.Valid[1]
	if v.Randomized[0].PublicKey != good.PublicKey || v.Randomized[0].Message != good.Message ||
		v.Randomized[0].Signature == good.Signature {
		t.Errorf("the randomized row must sign %s's key and message with another signature", good.Name)
	}

	for _, row := range v.Invalid {
		repair, ok := repairs[row.Name]
		if !ok {
			t.Errorf("%s: no repair check for this row; add one", row.Name)
			continue
		}
		if !repair(t, row, good, v.Context) {
			t.Errorf("%s: repairing the one defect does not give a good signature", row.Name)
		}
	}
}
