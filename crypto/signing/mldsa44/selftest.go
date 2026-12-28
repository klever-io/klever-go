package mldsa44

import (
	"bytes"
	"crypto/fips140"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

// ErrSelfTestFailed signals a binary that can't verify ML-DSA-44
var ErrSelfTestFailed = errors.New("this binary can't verify ML-DSA-44 signatures")

// errBadSignatureAccepted signals a verifier that accepts a signature it must refuse
var errBadSignatureAccepted = errors.New("it was accepted")

// selfTestVector is the first transaction and possession rows of keyid's
// testdata/mldsa44_signature_vectors.json
//
//go:embed selftest_vector.json
var selfTestVector []byte

// SelfTest verifies a pinned transaction signature and a pinned proof of possession, and checks that
// each is refused in the other's place and with one byte altered. It fails in a binary built with a
// Go Cryptographic Module that has no ML-DSA, such as GOFIPS140=v1.0.0.
func SelfTest() error {
	return selfTest(selfTestVector, Verify, VerifyProof)
}

type verifier func(publicKey, message, signature []byte) error

func selfTest(vector []byte, verify, verifyProof verifier) error {
	var v struct {
		PublicKey, Message, Signature, PossessionMessage, Proof hexBytes
	}
	err := json.Unmarshal(vector, &v)
	if err != nil {
		return fmt.Errorf("%w: reading the pinned vector: %w", ErrSelfTestFailed, err)
	}

	err = verify(v.PublicKey, v.Message, v.Signature)
	if err != nil {
		return selfTestError("transaction signature", err)
	}
	err = verifyProof(v.PublicKey, v.PossessionMessage, v.Proof)
	if err != nil {
		return selfTestError("proof of possession", err)
	}

	for _, bad := range []struct {
		what               string
		verify             verifier
		message, signature []byte
	}{
		{"transaction signature as a proof of possession", verifyProof, v.Message, v.Signature},
		{"proof of possession as a transaction signature", verify, v.PossessionMessage, v.Proof},
		{"altered transaction signature", verify, v.Message, altered(v.Signature)},
		{"altered proof of possession", verifyProof, v.PossessionMessage, altered(v.Proof)},
	} {
		if bad.verify(v.PublicKey, bad.message, bad.signature) == nil {
			return selfTestError(bad.what, errBadSignatureAccepted)
		}
	}

	return nil
}

// altered returns a copy of a signature that verified, with one byte in its middle changed
func altered(signature []byte) []byte {
	changed := bytes.Clone(signature)
	changed[len(changed)/2] ^= 0xff
	return changed
}

func selfTestError(what string, err error) error {
	return fmt.Errorf("%w: pinned %s: %w (Go Cryptographic Module %s)",
		ErrSelfTestFailed, what, err, moduleHint(fips140.Version()))
}

// moduleHint names the module version, with the fix for the one known to have no ML-DSA
func moduleHint(version string) string {
	if version == "v1.0.0" {
		return version + " has no ML-DSA, rebuild with GOFIPS140 off or a later version"
	}
	return version
}

type hexBytes []byte

// UnmarshalText decodes hex
func (b *hexBytes) UnmarshalText(text []byte) error {
	decoded, err := hex.DecodeString(string(text))
	*b = decoded
	return err
}
