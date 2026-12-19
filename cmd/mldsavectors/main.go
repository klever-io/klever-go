// Command mldsavectors writes the shared ML-DSA-44 signature vectors
// (crypto/signing/keyid/testdata/mldsa44_signature_vectors.json), next to the key id and
// envelope vectors.
//
// They pin how a KleverChain ML-DSA-44 transaction signature is made: pure ML-DSA (FIPS 204)
// over the 32-byte transaction hash, with the context string "klever-tx-v1". Keys come from the
// ML-DSA-44 seeds in the key id vectors. Valid rows are deterministic signatures, so any
// implementation can reproduce them byte for byte, plus one randomized signature, which
// verifiers must accept as well. Invalid rows must fail. Regenerate from the repository root
// with:
//
//	go run ./cmd/mldsavectors -o crypto/signing/keyid/testdata/mldsa44_signature_vectors.json
//
// The randomized row can't be reproduced, so the generator keeps the one already in the output
// file. Like the other shared vectors, published rows are consensus data: only add rows.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

const defaultOutput = "crypto/signing/keyid/testdata/mldsa44_signature_vectors.json"

func main() {
	out := flag.String("o", defaultOutput, "output file; its randomized row is kept")
	keyIDVectors := flag.String("keyid", "crypto/signing/keyid/testdata/keyid_vectors.json",
		"key id vectors to take the ML-DSA-44 seeds from")
	flag.Parse()

	existing, err := os.ReadFile(filepath.Clean(*out))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		fail(err)
	}

	data, err := generate(*keyIDVectors, existing)
	if err != nil {
		fail(err)
	}
	if err = os.WriteFile(*out, data, 0o600); err != nil { //nolint:gosec // G703: the path is the developer's own -o flag
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "mldsavectors:", err)
	os.Exit(1)
}
