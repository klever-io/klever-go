//go:build go1.27

// Command keyidvectors writes the shared key id test vectors
// (crypto/signing/keyid/testdata/keyid_vectors.json).
//
// It needs Go 1.27 for crypto/mldsa, so the build constraint keeps it out of
// builds on older toolchains. Regenerate from the repository root with:
//
//	go run ./cmd/keyidvectors -o crypto/signing/keyid/testdata/keyid_vectors.json
//
// The vectors are consensus data: once published, a change to a row under
// "vectors" or "invalid" is a breaking change for every wallet and SDK. Only
// add rows there. Rows under "pending" describe the registry as it stands at
// this file's version and change when a fork extends it; such a change bumps
// the version.
package main

import (
	"flag"
	"fmt"
	"os"
)

func main() {
	out := flag.String("o", "", "output file (stdout when empty)")
	flag.Parse()

	data, err := generate()
	if err != nil {
		fmt.Fprintln(os.Stderr, "keyidvectors:", err)
		os.Exit(1)
	}

	if *out == "" {
		_, _ = os.Stdout.Write(data)
		return
	}
	if err = os.WriteFile(*out, data, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "keyidvectors:", err)
		os.Exit(1)
	}
}
