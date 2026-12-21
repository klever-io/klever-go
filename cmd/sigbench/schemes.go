package main

import (
	"crypto"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/rand"
	"errors"
	"fmt"

	falcon3 "falcon.round3/fndsa/fndsa"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/crypto/signing/mldsa44"
	fndsa "github.com/pornin/go-fn-dsa/fndsa"
)

// txContext is the ML-DSA context string fixed by the design (decision 4).
const txContext = mldsa44.Context

// mldsaLibrary names the Go standard library verifier and its settings.
const mldsaLibrary = "Go crypto/mldsa, pure ML-DSA, context \"" + txContext + "\""

// falconLogN selects degree 512 in go-fn-dsa.
const falconLogN = 9

// falconOriginalMode is go-fn-dsa v0.2.0's hash id for round-3 Falcon: the
// message is hashed as SHAKE256(nonce || message), with no context and no
// hashed verifying key.
const falconOriginalMode = crypto.Hash(0xFFFFFFFF)

var errSelfCheck = errors.New("fixture failed its own verification")

// fixture is one key pair and signature, ready to verify repeatedly.
type fixture struct {
	publicKey []byte
	signature []byte
	// verify checks signature over msg with publicKey. It must not cache
	// anything derived from the key between calls, unless the scheme's
	// description says so.
	verify func(msg, sig []byte) bool
}

// scheme is one verifier under test.
type scheme struct {
	Name      string          // short name used in reports
	Algorithm keyid.Algorithm // registry id the numbers are for
	Library   string          // implementation and version
	Notes     string
	setup     func(msg []byte) (*fixture, error)
}

func goSchemes() []scheme {
	return []scheme{
		{
			Name: "ed25519", Algorithm: keyid.Ed25519,
			Library: "Go crypto/ed25519 (the node's verifier today)",
			setup:   setupEd25519,
		},
		{
			Name: "ml-dsa-44", Algorithm: keyid.MLDSA44,
			Library: mldsaLibrary,
			Notes:   "parses the public key on every verify",
			setup:   setupMLDSA(false),
		},
		{
			Name: "ml-dsa-44/parsed", Algorithm: keyid.MLDSA44,
			Library: mldsaLibrary,
			Notes:   "public key parsed once (a key cache by key id)",
			setup:   setupMLDSA(true),
		},
		{
			Name: "falcon-512-r3/go", Algorithm: keyid.Falcon512Round3,
			Library: "github.com/pornin/go-fn-dsa v0.2.0, original Falcon mode",
			Notes:   "padded signature, 666 B",
			setup:   setupFalconRound3Go,
		},
		{
			Name: "fn-dsa-512/go", Algorithm: keyid.FNDSA512,
			Library: "github.com/pornin/go-fn-dsa v0.3.0 (pre-standard FN-DSA guess)",
			Notes:   "context \"" + txContext + "\"; hashes the 897 B key on every verify",
			setup:   setupFNDSAGo,
		},
	}
}

func setupEd25519(msg []byte) (*fixture, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}

	return newFixture(pub, ed25519.Sign(priv, msg), func(m, s []byte) bool {
		return ed25519.Verify(pub, m, s)
	}, msg)
}

func setupMLDSA(preParsed bool) func([]byte) (*fixture, error) {
	return func(msg []byte) (*fixture, error) {
		sk, err := mldsa.GenerateKey(mldsa.MLDSA44())
		if err != nil {
			return nil, err
		}
		opts := &mldsa.Options{Context: txContext}
		sig, err := sk.Sign(rand.Reader, msg, opts)
		if err != nil {
			return nil, err
		}
		pk := sk.PublicKey()
		pkBytes := pk.Bytes()

		verify := func(m, s []byte) bool {
			key := pk
			if !preParsed {
				parsed, parseErr := mldsa.NewPublicKey(mldsa.MLDSA44(), pkBytes)
				if parseErr != nil {
					return false
				}
				key = parsed
			}
			return mldsa.Verify(key, m, s, opts) == nil
		}

		return newFixture(pkBytes, sig, verify, msg)
	}
}

func setupFalconRound3Go(msg []byte) (*fixture, error) {
	sk, vk, err := falcon3.KeyGen(falconLogN, rand.Reader)
	if err != nil {
		return nil, err
	}
	sig, err := falcon3.Sign(rand.Reader, sk, falcon3.DOMAIN_NONE, falconOriginalMode, msg)
	if err != nil {
		return nil, err
	}

	return newFixture(vk, sig, verifyFalconRound3Go(vk), msg)
}

func verifyFalconRound3Go(vk []byte) func(m, s []byte) bool {
	return func(m, s []byte) bool {
		return falcon3.Verify(vk, falcon3.DOMAIN_NONE, falconOriginalMode, m, s)
	}
}

func setupFNDSAGo(msg []byte) (*fixture, error) {
	sk, vk, err := fndsa.KeyGen(falconLogN, rand.Reader)
	if err != nil {
		return nil, err
	}
	ctx := fndsa.DomainContext(txContext)
	sig, err := fndsa.Sign(rand.Reader, sk, ctx, 0, msg)
	if err != nil {
		return nil, err
	}

	return newFixture(vk, sig, func(m, s []byte) bool {
		return fndsa.Verify(vk, ctx, 0, m, s)
	}, msg)
}

// newFixture checks that the signature verifies and that a corrupted one
// does not, so a broken setup can't produce a fast but meaningless number.
func newFixture(pub, sig []byte, verify func(m, s []byte) bool, msg []byte) (*fixture, error) {
	if !verify(msg, sig) {
		return nil, errSelfCheck
	}
	if verify(msg, corrupt(sig)) {
		return nil, fmt.Errorf("%w: corrupted signature accepted", errSelfCheck)
	}

	return &fixture{publicKey: pub, signature: sig, verify: verify}, nil
}

// corrupt returns a copy of sig with one bit flipped past any header byte.
func corrupt(sig []byte) []byte {
	bad := append([]byte(nil), sig...)
	bad[len(bad)/2] ^= 0x01

	return bad
}
