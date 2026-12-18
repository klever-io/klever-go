package main

import (
	"testing"

	"github.com/klever-io/klever-go/data/transaction"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

func TestSizeModelLegacyMatchesMarshal(t *testing.T) {
	raw, err := transferRaw()
	if err != nil {
		t.Fatal(err)
	}
	signed, err := proto.Marshal(&transaction.Transaction{
		RawData:   raw,
		Signature: [][]byte{make([]byte, ed25519SignatureSize)},
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := sizeModel()
	if err != nil {
		t.Fatal(err)
	}
	if rows[0].TxBytes != len(signed) {
		t.Fatalf("legacy row is %d bytes, a marshalled transfer is %d", rows[0].TxBytes, len(signed))
	}
}

func TestEncodeSignaturesParses(t *testing.T) {
	for _, c := range sizeCases() {
		b := encodeSignatures(c.signers)
		entries := 0
		for len(b) > 0 {
			_, _, n := protowire.ConsumeField(b)
			if n < 0 {
				t.Fatalf("%s: malformed envelope", c.Name)
			}
			b = b[n:]
			entries++
		}
		want := max(len(c.signers), 1)
		if entries != want {
			t.Fatalf("%s: %d entries, want %d", c.Name, entries, want)
		}
	}
}

func TestParseCPUModel(t *testing.T) {
	got := parseCPUModel("processor\t: 0\nmodel name\t: Test CPU @ 3.0GHz\nflags\t: avx\n")
	if got != "Test CPU @ 3.0GHz" {
		t.Fatalf("got %q", got)
	}
	if parseCPUModel("") != "unknown" {
		t.Fatal("empty input should be unknown")
	}
}
