package main

import (
	"crypto/sha256"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// otherMessage returns a different 32-byte message of the same shape.
func otherMessage(msg []byte) []byte {
	sum := sha256.Sum256(msg)

	return sum[:]
}

// timing is the spread of ns/op over the repeated runs of one benchmark.
type timing struct {
	MedianNs float64   `json:"medianNs"`
	MinNs    float64   `json:"minNs"`
	MaxNs    float64   `json:"maxNs"`
	Runs     []float64 `json:"runs"`
}

// result is what one scheme measured.
type result struct {
	Name           string  `json:"name"`
	Algorithm      uint32  `json:"algorithm"`
	AlgorithmName  string  `json:"algorithmName"`
	Library        string  `json:"library"`
	Notes          string  `json:"notes,omitempty"`
	PublicKeyBytes int     `json:"publicKeyBytes"`
	SignatureBytes int     `json:"signatureBytes"`
	Verify         timing  `json:"verify"`
	Reject         timing  `json:"reject"`
	AllocsPerOp    int64   `json:"allocsPerOp"`
	BytesPerOp     int64   `json:"bytesPerOp"`
	ParallelPerSec float64 `json:"parallelVerifiesPerSec,omitempty"`
	Error          string  `json:"error,omitempty"`
}

type benchConfig struct {
	count    int
	parallel bool
}

// benchMessage is the 32-byte value the node verifies: the tx hash.
func benchMessage() []byte {
	sum := sha256.Sum256([]byte("sigbench tx hash"))

	return sum[:]
}

func measureScheme(s scheme, cfg benchConfig, msg []byte) result {
	r := result{
		Name: s.Name, Algorithm: uint32(s.Algorithm), AlgorithmName: s.Algorithm.String(),
		Library: s.Library, Notes: s.Notes,
	}
	f, err := s.setup(msg)
	if err != nil {
		r.Error = err.Error()
		return r
	}
	r.PublicKeyBytes = len(f.publicKey)
	r.SignatureBytes = len(f.signature)

	var last testing.BenchmarkResult
	r.Verify, last = repeat(cfg.count, verifyLoop(f, msg, f.signature, true))
	r.AllocsPerOp = last.AllocsPerOp()
	r.BytesPerOp = last.AllocedBytesPerOp()
	// A well-formed signature over another message: the full verification an
	// attacker can force without paying a fee, unlike a corrupted encoding
	// that some verifiers reject early.
	r.Reject, _ = repeat(cfg.count, verifyLoop(f, otherMessage(msg), f.signature, false))
	if cfg.parallel {
		r.ParallelPerSec = parallelThroughput(f, msg)
	}

	return r
}

func verifyLoop(f *fixture, msg, sig []byte, want bool) func(b *testing.B) {
	return func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if f.verify(msg, sig) != want {
				b.Fatal("unexpected verification result")
			}
		}
	}
}

func parallelThroughput(f *fixture, msg []byte) float64 {
	res := testing.Benchmark(func(b *testing.B) {
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if !f.verify(msg, f.signature) {
					panic("valid signature rejected in parallel run")
				}
			}
		})
	})
	if res.N == 0 || res.T == 0 {
		return 0
	}

	return float64(res.N) / res.T.Seconds()
}

func repeat(count int, fn func(b *testing.B)) (timing, testing.BenchmarkResult) {
	var t timing
	var last testing.BenchmarkResult
	for range count {
		last = testing.Benchmark(fn)
		t.Runs = append(t.Runs, nsPerOp(last))
	}
	sorted := slices.Clone(t.Runs)
	slices.Sort(sorted)
	t.MinNs = sorted[0]
	t.MaxNs = sorted[len(sorted)-1]
	t.MedianNs = sorted[len(sorted)/2]

	return t, last
}

func nsPerOp(r testing.BenchmarkResult) float64 {
	if r.N == 0 {
		return 0
	}

	return float64(r.T.Nanoseconds()) / float64(r.N)
}

// measureCgoOverhead times one empty cgo call; zero without liboqs.
func measureCgoOverhead(count int) (timing, bool) {
	if !liboqsAvailable() {
		return timing{}, false
	}
	t, _ := repeat(count, func(b *testing.B) {
		for b.Loop() {
			cgoNoop()
		}
	})

	return t, true
}

func hostSummary() string {
	return fmt.Sprintf("%s/%s, %d logical CPUs, GOMAXPROCS %d, %s",
		runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), runtime.GOMAXPROCS(0), runtime.Version())
}

// parseCPUModel returns the first "model name" in /proc/cpuinfo text.
func parseCPUModel(cpuinfo string) string {
	for line := range strings.Lines(cpuinfo) {
		key, value, ok := strings.Cut(line, ":")
		if ok && strings.TrimSpace(key) == "model name" {
			return strings.TrimSpace(value)
		}
	}

	return "unknown"
}
