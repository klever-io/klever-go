# sigbench

Measures transaction signature verification for the post-quantum signature
work (KLC-3130): ed25519, ML-DSA-44 and Falcon-512, on the machine it runs
on, and prices the transaction sizes each one produces against the chain's
bulk, block and slot limits. Its numbers feed the per-algorithm verification
cost and the signature-byte fee (KLC-2924, KLC-3184).

It is its own Go module, so the node keeps its Go version and doesn't depend
on `go-fn-dsa`, which promises no compatibility before 1.0. It needs Go 1.27
for `crypto/mldsa`.

## What it measures

| Name | Algorithm (registry id) | Implementation |
|---|---|---|
| `ed25519` | Ed25519 (0) | Go `crypto/ed25519`, the node's verifier today |
| `ml-dsa-44` | ML-DSA-44 (1) | Go `crypto/mldsa`, pure ML-DSA, context `klever-tx-v1`, key parsed on every verify |
| `ml-dsa-44/parsed` | ML-DSA-44 (1) | the same, key parsed once (a cache by key id) |
| `ml-dsa-44/circl` | ML-DSA-44 (1) | Cloudflare CIRCL `sign/mldsa/mldsa44`, context `klever-tx-v1`, key decoded on every verify |
| `ml-dsa-44/circl-cached` | ML-DSA-44 (1) | the same, key decoded once; decoding expands the matrix A, so this is what a key cache by key id buys |
| `falcon-512-r3/go` | Falcon-512 round 3 (8) | `go-fn-dsa` v0.2.0, original Falcon mode, padded |
| `fn-dsa-512/go` | FN-DSA-512 (4) | `go-fn-dsa` v0.3.0, a guess at the FN-DSA draft |
| `ml-dsa-44/liboqs` | ML-DSA-44 (1) | liboqs through cgo, context `klever-tx-v1` |
| `falcon-512-r3/liboqs` | Falcon-512 round 3 (8) | liboqs through cgo, padded |
| `falcon-512-r3c/liboqs` | Falcon-512 round 3 (8) | liboqs through cgo, compressed |

For each one: single-core verify and reject time (median, min and max of
`-count` runs), allocations, and verifies per second on all CPUs. Reject is
a well-formed signature over another message, the full verification an
attacker can force without paying a fee. It first checks that the Go
standard library and CIRCL verify each other's ML-DSA-44 signatures and,
with liboqs built in, that liboqs and the Go verifiers do too. It stops if
one doesn't. It also prints the cost of an empty cgo call.

## Run

On hardware comparable to the validators:

```sh
cd cmd/sigbench
go run . -json results.json
```

With liboqs (0.17.0 was measured; Falcon-512, Falcon-padded-512 and
ML-DSA-44 are enough):

```sh
cmake -S liboqs -B liboqs/build -DCMAKE_BUILD_TYPE=Release \
  -DOQS_USE_OPENSSL=OFF -DBUILD_SHARED_LIBS=OFF -DOQS_BUILD_ONLY_LIB=ON \
  -DOQS_DIST_BUILD=ON -DOQS_MINIMAL_BUILD="SIG_falcon_512;SIG_falcon_padded_512;SIG_ml_dsa_44" \
  -DCMAKE_INSTALL_PREFIX=$PREFIX
cmake --build liboqs/build -j && cmake --install liboqs/build

CGO_CFLAGS=-I$PREFIX/include CGO_LDFLAGS=-L$PREFIX/lib \
  go run -tags liboqs . -json results.json
```

`OQS_DIST_BUILD` picks the AVX2 code at run time when the CPU has it; the
report says which path ran.

Flags: `-benchtime` (per run, default 1s), `-count` (runs, default 5),
`-parallel` (all-CPU throughput, default on), `-json` (write full results).

## The models

**Size.** Sizes come from marshalling a real one-contract transfer and adding
the field-9 envelope of the design (section 4.3). A block carries only
transaction hashes, and the transactions travel separately in 256 KiB gossip
bulks, so signature size doesn't change how many transactions fit in a block.
It changes the gossip bandwidth and the storage per transaction. The report
shows how many transactions fit in a bulk and the transaction bytes a node
receives per second when every block holds 12,000 transactions, before any
gossip fan-out.

**Time.** A block holds at most 12,000 transactions
(`MaxNumOfTxsToSelect`). The node computes a block size limit
(`BlockSizeThrottle`) but never applies it, and plain transfers that pay the
exact fee carry no gas. The proposer selects and executes transactions until
slot start + 0.3 × slot (`srBlockEndTime`), 1,200 ms with 4 s slots. It
executes them one at a time and verifies each transaction's signatures again
on the way. The report shows the signature share of that window for a full
block, how many transactions fit in it on signatures alone, and how long the
same signatures would take verified in parallel on all CPUs. State reads and
writes come on top, so these are upper bounds.

## Results

`results/` keeps each run's report and JSON, named by date and host.
`2026-12-18-epyc-rome-8vcpu` is the KLC-3130 run: an 8-vCPU AMD EPYC Rome
KVM guest with AVX2, idle, `-benchtime 2s -count 10`, Go 1.27.5, CIRCL
v1.6.5 and liboqs 0.17.0 built as above. An earlier run on the same host
priced block capacity by bytes, which was wrong (see "The models"); git
history keeps it.
