package mldsa44

import (
	"crypto/fips140"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

// ErrSelfTestFailed signals a binary that can't verify ML-DSA-44
var ErrSelfTestFailed = errors.New("this binary can't verify ML-DSA-44 signatures")

// selfTestVector is the first transaction and possession rows of keyid's
// testdata/mldsa44_signature_vectors.json
//
//go:embed selftest_vector.json
var selfTestVector []byte

// SelfTest verifies a pinned transaction signature and a pinned proof of possession. It fails in a
// binary built with a Go Cryptographic Module that has no ML-DSA, such as GOFIPS140=v1.0.0.
func SelfTest() error {
	return selfTest(selfTestVector)
}

func selfTest(vector []byte) error {
	var v struct {
		PublicKey, Message, Signature, PossessionMessage, Proof hexBytes
	}
	err := json.Unmarshal(vector, &v)
	if err != nil {
		return fmt.Errorf("%w: reading the pinned vector: %w", ErrSelfTestFailed, err)
	}

	err = Verify(v.PublicKey, v.Message, v.Signature)
	if err != nil {
		return selfTestError("transaction signature", err)
	}
	err = VerifyProof(v.PublicKey, v.PossessionMessage, v.Proof)
	if err != nil {
		return selfTestError("proof of possession", err)
	}

	return nil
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
