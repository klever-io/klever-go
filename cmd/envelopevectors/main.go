// Command envelopevectors writes the shared signature-envelope serialization vectors
// (crypto/signing/keyid/testdata/envelope_vectors.json), next to the key id vectors.
//
// They pin how the node encodes the PQSignaturesV1 wire messages: one TxSignature, the
// field-9 envelope of a transaction and an AccKey that registers a signer. Wallets and
// SDKs check their encoders against them byte for byte. Regenerate from the repository
// root with:
//
//	go run ./cmd/envelopevectors -o crypto/signing/keyid/testdata/envelope_vectors.json
//
// Like the key id vectors, published rows are consensus data: only add rows.
package main

import (
	"flag"
	"fmt"
	"os"
)

func main() {
	out := flag.String("o", "", "output file (stdout when empty)")
	keyIDVectors := flag.String("keyid", "crypto/signing/keyid/testdata/keyid_vectors.json",
		"key id vectors to take the public keys from")
	signatureVectors := flag.String("signatures", "crypto/signing/keyid/testdata/mldsa44_signature_vectors.json",
		"ML-DSA-44 signature vectors to take the proof of possession from")
	flag.Parse()

	data, err := generate(*keyIDVectors, *signatureVectors)
	if err != nil {
		fmt.Fprintln(os.Stderr, "envelopevectors:", err)
		os.Exit(1)
	}

	if *out == "" {
		_, _ = os.Stdout.Write(data)
		return
	}
	if err = os.WriteFile(*out, data, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "envelopevectors:", err)
		os.Exit(1)
	}
}
