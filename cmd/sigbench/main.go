// Command sigbench measures transaction signature verification for the
// post-quantum signature work (KLC-3130): ed25519, ML-DSA-44 (Go standard
// library and Cloudflare CIRCL) and Falcon-512,
// on the machine it runs on, plus the transaction sizes each one produces.
// The numbers feed the per-algorithm verification cost and the
// signature-byte fee (KLC-2924, KLC-3184).
//
// It is a standalone module that needs Go 1.27 (crypto/mldsa). Run it on
// hardware comparable to the validators, from this directory:
//
//	go run . -json results.json
//
// With liboqs installed (https://github.com/open-quantum-safe/liboqs), add
// its verifiers and the cross-checks between libraries:
//
//	CGO_CFLAGS=-I$PREFIX/include CGO_LDFLAGS=-L$PREFIX/lib \
//	    go run -tags liboqs . -json results.json
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/klever-io/klever-go/crypto/signing/keyid"
)

// verificationsPerTx is how often a node verifies one transaction's
// signatures: at mempool admission and again in block processing.
const verificationsPerTx = 2

type report struct {
	Host        string       `json:"host"`
	CPU         string       `json:"cpu"`
	Liboqs      string       `json:"liboqs"`
	StartedAt   time.Time    `json:"startedAt"`
	BenchTime   string       `json:"benchTime"`
	Count       int          `json:"count"`
	CgoCallNs   *timing      `json:"cgoCallNs,omitempty"`
	CrossChecks []crossCheck `json:"crossChecks,omitempty"`
	Results     []result     `json:"results"`
	Sizes       []sizeRow    `json:"sizes"`
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "sigbench:", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("sigbench", flag.ContinueOnError)
	benchTime := fs.String("benchtime", "1s", "time per benchmark run")
	count := fs.Int("count", 5, "runs per benchmark; the report shows the median")
	parallel := fs.Bool("parallel", true, "also measure throughput on all CPUs")
	jsonPath := fs.String("json", "", "also write the full results to this file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := setBenchTime(*benchTime); err != nil {
		return err
	}

	rep, err := collect(*benchTime, *count, *parallel)
	if err != nil {
		return err
	}
	printReport(out, rep)
	if *jsonPath == "" {
		return nil
	}

	return writeJSON(*jsonPath, rep)
}

func setBenchTime(d string) error {
	testing.Init()

	return flag.Set("test.benchtime", d)
}

func collect(benchTime string, count int, parallel bool) (*report, error) {
	msg := benchMessage()
	rep := &report{
		Host: hostSummary(), CPU: cpuModel(), Liboqs: liboqsInfo(),
		StartedAt: time.Now().UTC(), BenchTime: benchTime, Count: count,
		CrossChecks: append(goCrossChecks(msg), liboqsCrossChecks(msg)...),
	}
	for _, c := range rep.CrossChecks {
		if !c.Ok {
			return rep, fmt.Errorf("cross-check failed, timings would not be comparable: %s: %s", c.Name, c.Error)
		}
	}
	if t, ok := measureCgoOverhead(count); ok {
		rep.CgoCallNs = &t
	}

	cfg := benchConfig{count: count, parallel: parallel}
	schemes := append(goSchemes(), circlSchemes()...)
	for _, s := range append(schemes, liboqsSchemes()...) {
		fmt.Fprintf(os.Stderr, "measuring %s...\n", s.Name)
		rep.Results = append(rep.Results, measureScheme(s, cfg, msg))
	}

	sizes, err := sizeModel()
	if err != nil {
		return rep, err
	}
	rep.Sizes = sizes

	return rep, nil
}

func cpuModel() string {
	data, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return "unknown"
	}

	return parseCPUModel(string(data))
}

func writeJSON(path string, rep *report) error {
	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}

	return os.WriteFile(path, append(data, '\n'), 0o644)
}

func printReport(out io.Writer, rep *report) {
	fmt.Fprintf(out, "Host:   %s\nCPU:    %s\nliboqs: %s\n", rep.Host, rep.CPU, rep.Liboqs)
	fmt.Fprintf(out, "Runs:   %d x %s each, median shown\n", rep.Count, rep.BenchTime)
	if rep.CgoCallNs != nil {
		fmt.Fprintf(out, "Empty cgo call: %.0f ns\n", rep.CgoCallNs.MedianNs)
	}
	printCrossChecks(out, rep.CrossChecks)
	printVerify(out, rep.Results)
	printSizes(out, rep.Sizes)
	printBlockBudget(out, rep.Results, rep.Sizes)
}

func printCrossChecks(out io.Writer, checks []crossCheck) {
	if len(checks) == 0 {
		return
	}
	fmt.Fprintln(out, "\nCross-checks")
	for _, c := range checks {
		fmt.Fprintf(out, "  ok  %s\n", c.Name)
	}
}

func printVerify(out io.Writer, results []result) {
	base := baselineNs(results)
	fmt.Fprintln(out, "\nVerification, one core (µs per signature)")
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(w, "scheme\tid\tpk B\tsig B\tverify\tmin–max\treject\tvs ed25519\tallocs\tall CPUs /s\t")
	for _, r := range results {
		if r.Error != "" {
			fmt.Fprintf(w, "%s\t%d\terror: %s\t\t\t\t\t\t\t\t\n", r.Name, r.Algorithm, r.Error)
			continue
		}
		fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%.1f\t%.1f–%.1f\t%.1f\t%.1f×\t%d\t%.0f\t\n",
			r.Name, r.Algorithm, r.PublicKeyBytes, r.SignatureBytes,
			r.Verify.MedianNs/1e3, r.Verify.MinNs/1e3, r.Verify.MaxNs/1e3, r.Reject.MedianNs/1e3,
			r.Verify.MedianNs/base, r.AllocsPerOp, r.ParallelPerSec)
	}
	_ = w.Flush()
	for _, r := range results {
		if r.Notes != "" {
			fmt.Fprintf(out, "  %s: %s; %s\n", r.Name, r.Library, r.Notes)
		}
	}
}

func baselineNs(results []result) float64 {
	for _, r := range results {
		if r.Algorithm == uint32(keyid.Ed25519) && r.Error == "" {
			return r.Verify.MedianNs
		}
	}

	return 1
}

func printSizes(out io.Writer, sizes []sizeRow) {
	fmt.Fprintf(out, "\nTransaction size, one-contract KLV transfer (bulk %d B, block %d B, max %d txs, %d ms slot)\n",
		bulkBytes, blockBytes, maxTxsPerBlock, slotMillis)
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(w, "shape\ttx B\tsig B\tvs today\ttxs/bulk\ttxs/block\tmax TPS\tsig fee KLV @4000/B\t")
	for _, s := range sizes {
		fmt.Fprintf(w, "%s\t%d\t%d\t%.1f×\t%d\t%d\t%.0f\t%.3f\t\n",
			s.Name, s.TxBytes, s.EnvelopeBytes, s.VsLegacy, s.TxsPerBulk, s.TxsPerBlock, s.MaxTPS, s.EnvelopeFeeKLV)
	}
	_ = w.Flush()
}

// printBlockBudget shows the CPU time to verify a full block of one-signer
// transfers, twice per node, against the slot.
func printBlockBudget(out io.Writer, results []result, sizes []sizeRow) {
	fmt.Fprintf(out, "\nFull block of one-signer transfers, verified %d× per node (ms of one core; %% of a %d ms slot)\n",
		verificationsPerTx, slotMillis)
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(w, "scheme\ttxs/block\tone core ms\t% of slot\tall CPUs ms\t")
	for _, r := range results {
		perBlock := txsPerBlockFor(keyid.Algorithm(r.Algorithm), sizes)
		if r.Error != "" || perBlock == 0 {
			continue
		}
		oneCore := float64(perBlock*verificationsPerTx) * r.Verify.MedianNs / 1e6
		allCPUs := 0.0
		if r.ParallelPerSec > 0 {
			allCPUs = float64(perBlock*verificationsPerTx) / r.ParallelPerSec * 1e3
		}
		fmt.Fprintf(w, "%s\t%d\t%.0f\t%.1f\t%.0f\t\n", r.Name, perBlock, oneCore, oneCore/slotMillis*100, allCPUs)
	}
	_ = w.Flush()
}

func txsPerBlockFor(alg keyid.Algorithm, sizes []sizeRow) int {
	idx := map[keyid.Algorithm]int{keyid.Ed25519: 0, keyid.MLDSA44: 2, keyid.Falcon512Round3: 4, keyid.FNDSA512: 4}
	i, ok := idx[alg]
	if !ok || i >= len(sizes) {
		return 0
	}

	return sizes[i].TxsPerBlock
}
