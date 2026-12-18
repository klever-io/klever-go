//go:build go1.27

// Command vectorgen writes the shared key id test vectors. See package vectorgen.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/klever-io/klever-go/crypto/signing/keyid/internal/vectorgen"
)

func main() {
	out := flag.String("o", "", "output file (stdout when empty)")
	flag.Parse()

	data, err := vectorgen.Generate()
	if err != nil {
		fmt.Fprintln(os.Stderr, "vectorgen:", err)
		os.Exit(1)
	}

	if *out == "" {
		_, _ = os.Stdout.Write(data)
		return
	}
	if err = os.WriteFile(*out, data, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "vectorgen:", err)
		os.Exit(1)
	}
}
