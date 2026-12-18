//go:build liboqs && cgo

package main

/*
#cgo LDFLAGS: -loqs
#include <stdlib.h>
#include <oqs/oqs.h>

static void sigbench_noop(void) {}
static int sigbench_has_avx2(void) { return OQS_CPU_has_extension(OQS_CPU_EXT_AVX2); }
*/
import "C"

import (
	"errors"
	"fmt"
	"unsafe"

	"github.com/klever-io/klever-go/crypto/signing/keyid"
)

const (
	oqsMLDSA44        = "ML-DSA-44"
	oqsFalcon512      = "Falcon-512"
	oqsFalconPadded   = "Falcon-padded-512"
	liboqsLibraryName = "liboqs " + C.OQS_VERSION_TEXT + " through cgo"
)

// falconPaddedHeader is the first byte of a padded Falcon-512 signature.
const falconPaddedHeader = 0x39

var errOQS = errors.New("liboqs call failed")

func liboqsAvailable() bool { return true }

func liboqsInfo() string {
	path := "portable C"
	if C.sigbench_has_avx2() != 0 {
		path = "AVX2"
	}

	return fmt.Sprintf("%s, %s code path", liboqsLibraryName, path)
}

// cgoNoop is one empty cgo call, to separate the call overhead from the
// verifier's own cost.
func cgoNoop() { C.sigbench_noop() }

func liboqsSchemes() []scheme {
	return []scheme{
		{
			Name: "ml-dsa-44/liboqs", Algorithm: keyid.MLDSA44, Library: liboqsLibraryName,
			Notes: "context \"" + txContext + "\"",
			setup: setupOQS(oqsMLDSA44, true),
		},
		{
			Name: "falcon-512-r3/liboqs", Algorithm: keyid.Falcon512Round3, Library: liboqsLibraryName,
			Notes: "padded signature, 666 B",
			setup: setupOQS(oqsFalconPadded, false),
		},
		{
			Name: "falcon-512-r3c/liboqs", Algorithm: keyid.Falcon512Round3, Library: liboqsLibraryName,
			Notes: "compressed signature, variable length up to 752 B",
			setup: setupOQS(oqsFalcon512, false),
		},
	}
}

type oqsSig struct {
	ptr *C.OQS_SIG
}

func newOQSSig(name string) (*oqsSig, error) {
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	ptr := C.OQS_SIG_new(cname)
	if ptr == nil {
		return nil, fmt.Errorf("%w: %s is not enabled in this liboqs build", errOQS, name)
	}
	// The handle is read-only after creation and is kept for the process.
	return &oqsSig{ptr: ptr}, nil
}

func (s *oqsSig) keypair() (pub, priv []byte, err error) {
	pub = make([]byte, s.ptr.length_public_key)
	priv = make([]byte, s.ptr.length_secret_key)
	if C.OQS_SIG_keypair(s.ptr, ptr(pub), ptr(priv)) != C.OQS_SUCCESS {
		return nil, nil, fmt.Errorf("%w: keypair", errOQS)
	}

	return pub, priv, nil
}

func (s *oqsSig) sign(priv, msg []byte, ctx string) ([]byte, error) {
	sig := make([]byte, s.ptr.length_signature)
	var sigLen C.size_t
	var rc C.OQS_STATUS
	if ctx == "" {
		rc = C.OQS_SIG_sign(s.ptr, ptr(sig), &sigLen, ptr(msg), C.size_t(len(msg)), ptr(priv))
	} else {
		c := []byte(ctx)
		rc = C.OQS_SIG_sign_with_ctx_str(s.ptr, ptr(sig), &sigLen, ptr(msg), C.size_t(len(msg)),
			ptr(c), C.size_t(len(c)), ptr(priv))
	}
	if rc != C.OQS_SUCCESS {
		return nil, fmt.Errorf("%w: sign", errOQS)
	}

	return sig[:sigLen], nil
}

func (s *oqsSig) verify(pub, msg, sig []byte, ctx []byte) bool {
	if len(ctx) == 0 {
		return C.OQS_SIG_verify(s.ptr, ptr(msg), C.size_t(len(msg)), ptr(sig), C.size_t(len(sig)), ptr(pub)) == C.OQS_SUCCESS
	}

	return C.OQS_SIG_verify_with_ctx_str(s.ptr, ptr(msg), C.size_t(len(msg)), ptr(sig), C.size_t(len(sig)),
		ptr(ctx), C.size_t(len(ctx)), ptr(pub)) == C.OQS_SUCCESS
}

func setupOQS(name string, withContext bool) func([]byte) (*fixture, error) {
	return func(msg []byte) (*fixture, error) {
		s, err := newOQSSig(name)
		if err != nil {
			return nil, err
		}
		ctx := ""
		if withContext {
			ctx = txContext
		}
		pub, priv, err := s.keypair()
		if err != nil {
			return nil, err
		}
		sig, err := s.sign(priv, msg, ctx)
		if err != nil {
			return nil, err
		}
		ctxBytes := []byte(ctx)

		return newFixture(pub, sig, func(m, sg []byte) bool {
			return s.verify(pub, m, sg, ctxBytes)
		}, msg)
	}
}

// liboqsCrossChecks verifies each library's signatures with the other one.
// They must agree before their timings can be compared.
func liboqsCrossChecks(msg []byte) []crossCheck {
	return []crossCheck{
		runCrossCheck("ML-DSA-44: liboqs signs, Go crypto/mldsa verifies", func() error {
			return crossMLDSAFromOQS(msg)
		}),
		runCrossCheck("ML-DSA-44: Go crypto/mldsa signs, liboqs verifies", func() error {
			return crossMLDSAToOQS(msg)
		}),
		runCrossCheck("Falcon-512 round 3 (padded): liboqs signs, go-fn-dsa v0.2.0 verifies", func() error {
			return crossFalconFromOQS(msg)
		}),
		runCrossCheck("Falcon-512 round 3 (padded): go-fn-dsa v0.2.0 signs, liboqs verifies", func() error {
			return crossFalconToOQS(msg)
		}),
	}
}

func crossMLDSAFromOQS(msg []byte) error {
	s, err := newOQSSig(oqsMLDSA44)
	if err != nil {
		return err
	}
	pub, priv, err := s.keypair()
	if err != nil {
		return err
	}
	sig, err := s.sign(priv, msg, txContext)
	if err != nil {
		return err
	}

	return expectAgreement(mldsaVerifyBytes(pub, msg, sig), mldsaVerifyBytes(pub, msg, corrupt(sig)))
}

func crossMLDSAToOQS(msg []byte) error {
	s, err := newOQSSig(oqsMLDSA44)
	if err != nil {
		return err
	}
	pub, sig, err := mldsaSignFresh(msg)
	if err != nil {
		return err
	}
	ctx := []byte(txContext)

	return expectAgreement(s.verify(pub, msg, sig, ctx), s.verify(pub, msg, corrupt(sig), ctx))
}

func crossFalconFromOQS(msg []byte) error {
	s, err := newOQSSig(oqsFalconPadded)
	if err != nil {
		return err
	}
	pub, priv, err := s.keypair()
	if err != nil {
		return err
	}
	sig, err := s.sign(priv, msg, "")
	if err != nil {
		return err
	}
	verify := verifyFalconRound3Go(pub)

	return expectAgreement(verify(msg, sig), verify(msg, corrupt(sig)))
}

func crossFalconToOQS(msg []byte) error {
	s, err := newOQSSig(oqsFalconPadded)
	if err != nil {
		return err
	}
	f, err := setupFalconRound3Go(msg)
	if err != nil {
		return err
	}
	if f.signature[0] != falconPaddedHeader {
		return fmt.Errorf("unexpected Falcon-512 signature header 0x%02x", f.signature[0])
	}

	return expectAgreement(s.verify(f.publicKey, msg, f.signature, nil),
		s.verify(f.publicKey, msg, corrupt(f.signature), nil))
}

func ptr(b []byte) *C.uint8_t {
	if len(b) == 0 {
		return nil
	}

	return (*C.uint8_t)(unsafe.Pointer(&b[0]))
}
