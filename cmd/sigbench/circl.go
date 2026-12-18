package main

import (
	"crypto/mldsa"
	"crypto/rand"

	c44 "github.com/cloudflare/circl/sign/mldsa/mldsa44"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
)

// circlLibrary names Cloudflare's CIRCL ML-DSA-44 and its settings.
const circlLibrary = "github.com/cloudflare/circl sign/mldsa/mldsa44, context \"" + txContext + "\""

func circlSchemes() []scheme {
	return []scheme{
		{
			Name: "ml-dsa-44/circl", Algorithm: keyid.MLDSA44, Library: circlLibrary,
			Notes: "decodes the public key on every verify (expands the matrix A each time)",
			setup: setupCIRCL(false),
		},
		{
			Name: "ml-dsa-44/circl-cached", Algorithm: keyid.MLDSA44, Library: circlLibrary,
			Notes: "public key decoded once (a key cache by key id keeps the expanded A)",
			setup: setupCIRCL(true),
		},
	}
}

func setupCIRCL(cached bool) func([]byte) (*fixture, error) {
	return func(msg []byte) (*fixture, error) {
		pub, priv, err := c44.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		sig := make([]byte, c44.SignatureSize)
		if err = c44.SignTo(priv, msg, []byte(txContext), true, sig); err != nil {
			return nil, err
		}
		pkBytes, err := pub.MarshalBinary()
		if err != nil {
			return nil, err
		}
		ctx := []byte(txContext)

		verify := func(m, s []byte) bool {
			if cached {
				return c44.Verify(pub, m, ctx, s)
			}
			var key c44.PublicKey
			if key.UnmarshalBinary(pkBytes) != nil {
				return false
			}
			return c44.Verify(&key, m, ctx, s)
		}

		return newFixture(pkBytes, sig, verify, msg)
	}
}

// goCrossChecks checks the pure-Go ML-DSA-44 implementations against each
// other; they run without liboqs.
func goCrossChecks(msg []byte) []crossCheck {
	return []crossCheck{
		runCrossCheck("ML-DSA-44: Go crypto/mldsa signs, CIRCL verifies", func() error {
			return crossMLDSAToCIRCL(msg)
		}),
		runCrossCheck("ML-DSA-44: CIRCL signs, Go crypto/mldsa verifies", func() error {
			return crossCIRCLToMLDSA(msg)
		}),
	}
}

func crossMLDSAToCIRCL(msg []byte) error {
	pub, sig, err := mldsaSignFresh(msg)
	if err != nil {
		return err
	}
	var key c44.PublicKey
	if err = key.UnmarshalBinary(pub); err != nil {
		return err
	}
	ctx := []byte(txContext)

	return expectAgreement(c44.Verify(&key, msg, ctx, sig), c44.Verify(&key, msg, ctx, corrupt(sig)))
}

func crossCIRCLToMLDSA(msg []byte) error {
	f, err := setupCIRCL(true)(msg)
	if err != nil {
		return err
	}
	pk, err := mldsa.NewPublicKey(mldsa.MLDSA44(), f.publicKey)
	if err != nil {
		return err
	}
	opts := &mldsa.Options{Context: txContext}

	return expectAgreement(mldsa.Verify(pk, msg, f.signature, opts) == nil,
		mldsa.Verify(pk, msg, corrupt(f.signature), opts) == nil)
}
