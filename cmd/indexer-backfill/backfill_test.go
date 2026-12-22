package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elastic/go-elasticsearch/v8"
	"github.com/elastic/go-elasticsearch/v8/esapi"
	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/crypto/pubkeyConverter"
	"github.com/klever-io/klever-go/indexer"
	"github.com/klever-io/klever-go/indexer/templates"
	"github.com/stretchr/testify/require"
)

// contractBytes builds a 32-byte address core.IsSmartContractAddress accepts.
func contractBytes(tail byte) []byte {
	address := make([]byte, 32)
	copy(address[core.NumInitCharactersForScAddress-core.VMTypeLen:], common.WasmVirtualMachine)
	address[31] = tail

	return address
}

func walletBytes(tail byte) []byte {
	address := bytes.Repeat([]byte{0xAB}, 32)
	address[31] = tail

	return address
}

func bech32(t *testing.T, address []byte) string {
	t.Helper()

	converter, err := pubkeyConverter.NewBech32PubkeyConverter(addressLength)
	require.NoError(t, err)

	return converter.Encode(address)
}

func hashOf(raw string) string { return hex.EncodeToString([]byte(raw)) }

func eventsOf(addresses ...string) []struct {
	Address string `json:"address"`
} {
	events := make([]struct {
		Address string `json:"address"`
	}, 0, len(addresses))
	for _, address := range addresses {
		events = append(events, struct {
			Address string `json:"address"`
		}{Address: address})
	}

	return events
}

// TestDerivation_IsTheIndexersOwn feeds log documents through the real indexer processor,
// wired exactly as main wires it, and checks the field comes out as the indexer writes it:
// the invoked contract (reachable only through the log's own address here) and the inner
// contract, sorted; the wallet and the empty system address left out; a transaction whose
// log names no contract absent.
func TestDerivation_IsTheIndexersOwn(t *testing.T) {
	derive, err := indexerDerivation()
	require.NoError(t, err)

	invoked, inner := bech32(t, contractBytes(1)), bech32(t, contractBytes(2))
	wallet, empty := bech32(t, walletBytes(9)), bech32(t, make([]byte, 32))

	derived := derive(map[string]logDocument{
		hashOf("swap"):   {Address: invoked, Events: eventsOf(inner, wallet, empty)},
		hashOf("plain"):  {Address: wallet, Events: eventsOf(wallet)},
		"not-hex-at-all": {Address: invoked},
	})

	want := []string{invoked, inner}
	if invoked > inner {
		want = []string{inner, invoked}
	}
	require.Equal(t, map[string][]string{hashOf("swap"): want}, derived,
		"only the transaction with contracts gets an entry, and it lists the contracts sorted")
}

func TestBulkBody_IsOneUpdatePerTransactionInHashOrder(t *testing.T) {
	body, err := bulkBody("transactions-000001", map[string][]string{
		"bb": {"klv1two"},
		"aa": {"klv1one", "klv1three"},
	})
	require.NoError(t, err)

	lines := bytes.Split(bytes.TrimSpace(body), []byte("\n"))
	require.Len(t, lines, 4)
	require.JSONEq(t, `{"update":{"_id":"aa","_index":"transactions-000001","retry_on_conflict":3}}`, string(lines[0]))
	require.JSONEq(t, `{"update":{"_id":"bb","_index":"transactions-000001","retry_on_conflict":3}}`, string(lines[2]))
	for i, want := range [][]string{{"klv1one", "klv1three"}, {"klv1two"}} {
		var update struct {
			Script struct {
				Source string              `json:"source"`
				Lang   string              `json:"lang"`
				Params map[string][]string `json:"params"`
			} `json:"script"`
			Upsert json.RawMessage `json:"upsert"`
		}
		require.NoError(t, json.Unmarshal(lines[i*2+1], &update))
		require.Equal(t, mergeAddressesScript, update.Script.Source)
		require.Equal(t, "painless", update.Script.Lang)
		require.Equal(t, want, update.Script.Params[fieldName])
		require.Nil(t, update.Upsert, "missing transactions must not be created")
	}
}

func TestReadBulkResult_TalliesEveryOutcome(t *testing.T) {
	var out bytes.Buffer
	result, err := readBulkResult(strings.NewReader(`{"items":[
		{"update":{"_id":"a","status":200,"result":"updated"}},
		{"update":{"_id":"b","status":200,"result":"noop"}},
		{"update":{"_id":"c","status":404,"error":{"type":"document_missing_exception","reason":"[c]: document missing"}}},
		{"update":{"_id":"d","status":400,"error":{"type":"mapper_parsing_exception","reason":"bad"}}}
	]}`), &out)
	require.NoError(t, err)

	require.Equal(t, applyResult{updated: 1, unchanged: 1, missing: 1, failed: 1}, result)
	require.Contains(t, out.String(), "failed d: mapper_parsing_exception: bad")
}

func TestSearchBody_BoundsTheScrollOnlyWhenAsked(t *testing.T) {
	unbounded := (&backfiller{opts: options{}}).searchBody()
	require.Equal(t, map[string]interface{}{"match_all": map[string]interface{}{}}, unbounded["query"])

	lower := (&backfiller{opts: options{timestampFrom: 100}}).searchBody()
	require.Equal(t, map[string]interface{}{"range": map[string]interface{}{"timestamp": map[string]interface{}{"gte": int64(100)}}}, lower["query"])

	both := (&backfiller{opts: options{timestampFrom: 100, timestampTo: 200}}).searchBody()
	require.Equal(t, map[string]interface{}{"range": map[string]interface{}{"timestamp": map[string]interface{}{"gte": int64(100), "lte": int64(200)}}}, both["query"])
}

// fakeES is the slice of Elasticsearch the tool talks to, recording every request so a test
// asserts afterwards, on the test goroutine, what was sent and in which order. The product
// header is what the client checks on the first response before trusting a server.
type fakeES struct {
	mu            sync.Mutex
	aliases       []string
	fieldType     string // "" means nothing added is mapped on the target; else scAddresses' type, every other added property mapped as wanted
	logs          map[string]logDocument
	counts        []int64
	failBulk      bool
	failCount     bool
	failClear     bool
	partialSearch string
	partialScroll string
	requests      []string // "METHOD path?query"
	bulkBody      bytes.Buffer
	scrollNext    []byte
	scrollClear   []byte
}

// fieldMappings answers a field mapping read: scAddresses with the fake's type, every other added
// property with the type the indexer wants for it
func (f *fakeES) fieldMappings(fields []string) string {
	entries := make([]string, 0, len(fields))
	for _, field := range fields {
		fieldType := f.fieldType
		if field != fieldName {
			fieldType, _ = templates.TransactionsAddedProperties[field].(templates.Object)["type"].(string)
		}
		leaf := field[strings.LastIndex(field, ".")+1:]
		entries = append(entries, `"`+field+`":{"full_name":"`+field+`","mapping":{"`+leaf+`":{"type":"`+fieldType+`"}}}`)
	}
	return strings.Join(entries, ",")
}

func (f *fakeES) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Elastic-Product", "Elasticsearch")
		w.Header().Set("Content-Type", "application/json")

		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests = append(f.requests, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)

		switch {
		case r.URL.Path == "/":
			_, _ = io.WriteString(w, `{"version":{"number":"8.4.0"},"tagline":"You Know, for Search"}`)
		case r.URL.Path == "/_alias/"+transactionsAlias:
			indices := map[string]interface{}{}
			for _, name := range f.aliases {
				indices[name] = map[string]interface{}{"aliases": map[string]interface{}{transactionsAlias: map[string]interface{}{}}}
			}
			_ = json.NewEncoder(w).Encode(indices)
		case strings.Contains(r.URL.Path, "/_mapping/field/"):
			if f.fieldType == "" {
				_, _ = io.WriteString(w, `{"transactions-000001":{"mappings":{}}}`)
				return
			}
			fields := strings.Split(r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:], ",")
			_, _ = io.WriteString(w, `{"transactions-000001":{"mappings":{`+f.fieldMappings(fields)+`}}}`)
		case strings.HasSuffix(r.URL.Path, "/_mapping") && r.Method == http.MethodPut:
			f.fieldType = "keyword"
			_, _ = io.WriteString(w, `{"acknowledged":true}`)
		case r.URL.Path == "/"+logsIndex+"/_search" && f.partialSearch != "":
			_, _ = io.WriteString(w, f.partialSearch)
		case r.URL.Path == "/"+logsIndex+"/_search":
			hits := make([]map[string]interface{}, 0, len(f.logs))
			for hash, doc := range f.logs {
				hits = append(hits, map[string]interface{}{"_id": hash, "_source": doc})
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"_scroll_id": "cursor-1", "hits": map[string]interface{}{"hits": hits}})
		case r.URL.Path == "/_search/scroll" && r.Method == http.MethodDelete && f.failClear:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"type":"search_context_missing_exception"}}`)
		case r.URL.Path == "/_search/scroll" && r.Method == http.MethodDelete:
			f.scrollClear, _ = io.ReadAll(r.Body)
			_, _ = io.WriteString(w, `{"succeeded":true}`)
		case r.URL.Path == "/_search/scroll" && f.partialScroll != "":
			_, _ = io.WriteString(w, f.partialScroll)
		case r.URL.Path == "/_search/scroll":
			f.scrollNext, _ = io.ReadAll(r.Body)
			_, _ = io.WriteString(w, `{"_scroll_id":"cursor-2","hits":{"hits":[]}}`)
		case r.URL.Path == "/_bulk" && f.failBulk:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":{"type":"cluster_block_exception"}}`)
		case r.URL.Path == "/_bulk":
			raw, _ := io.ReadAll(r.Body)
			f.bulkBody.Write(raw)
			var items []map[string]interface{}
			for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
				if bytes.HasPrefix(line, []byte(`{"update"`)) {
					items = append(items, map[string]interface{}{"update": map[string]interface{}{"status": 200, "result": "updated"}})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"items": items})
		case r.URL.Path == "/"+transactionsAlias+"/_count" && f.failCount:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"type":"search_phase_execution_exception"}}`)
		case r.URL.Path == "/"+transactionsAlias+"/_count":
			if len(f.counts) == 0 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"error":{"type":"fake_out_of_counts","reason":"the test queued fewer counts than the tool asked for"}}`)
				return
			}
			count := f.counts[0]
			f.counts = f.counts[1:]
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"count": count})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"type":"resource_not_found_exception"}}`)
		}
	})
}

// sentBulkBody and scrollBodies read what the handler wrote, under the same mutex.
func (f *fakeES) sentBulkBody() string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.bulkBody.String()
}

func (f *fakeES) scrollBodies() (next, clear []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.scrollNext, f.scrollClear
}

// paths returns the recorded requests without their query strings, in order.
func (f *fakeES) paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	paths := make([]string, 0, len(f.requests))
	for _, request := range f.requests {
		// "METHOD path?query" -> "path"
		withoutMethod := request[strings.Index(request, " ")+1:]
		paths = append(paths, strings.SplitN(withoutMethod, "?", 2)[0])
	}

	return paths
}

func (f *fakeES) countPath(path string) int {
	n := 0
	for _, p := range f.paths() {
		if p == path {
			n++
		}
	}

	return n
}

func (f *fakeES) request(prefix string) string {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, request := range f.requests {
		if strings.HasPrefix(request, prefix) {
			return request
		}
	}

	return ""
}

type fakeCluster struct {
	*fakeES
	server *httptest.Server
	client *elasticsearch.Client
	admin  indexer.DatabaseClientHandler
}

func startFake(t *testing.T, fake *fakeES) *fakeCluster {
	t.Helper()

	server := httptest.NewServer(fake.handler())
	t.Cleanup(server.Close)

	client, err := elasticsearch.NewClient(elasticsearch.Config{Addresses: []string{server.URL}})
	require.NoError(t, err)
	admin, err := indexer.NewElasticClient(elasticsearch.Config{Addresses: []string{server.URL}})
	require.NoError(t, err)

	return &fakeCluster{fakeES: fake, server: server, client: client, admin: admin}
}

func (c *fakeCluster) backfiller(t *testing.T, opts options, out io.Writer) *backfiller {
	t.Helper()

	derive, err := indexerDerivation()
	require.NoError(t, err)

	if opts.batchSize == 0 {
		opts.batchSize = 10
	}
	if opts.scrollKeepAlive == 0 {
		opts.scrollKeepAlive = time.Minute
	}

	return newBackfiller(c.client, c.client, c.admin, derive, opts, out)
}

// TestBackfill_WritesWhatTheIndexerDerives is the whole tool against a fake cluster: the
// mapping is put before anything is written, the logs come in, the indexer's derivation
// runs, and exactly one update per transaction with contracts reaches the target, addressed
// to the concrete index behind the alias.
func TestBackfill_WritesWhatTheIndexerDerives(t *testing.T) {
	invoked, inner, wallet := bech32(t, contractBytes(1)), bech32(t, contractBytes(2)), bech32(t, walletBytes(3))
	cluster := startFake(t, &fakeES{aliases: []string{"transactions-000001"}, logs: map[string]logDocument{
		hashOf("swap"):  {Address: invoked, Events: eventsOf(inner)},
		hashOf("plain"): {Address: wallet},
	}})

	var out bytes.Buffer
	b := cluster.backfiller(t, options{}, &out)
	require.NoError(t, b.backfill(context.Background()))

	derive, err := indexerDerivation()
	require.NoError(t, err)
	want, err := bulkBody("transactions-000001", derive(cluster.logs))
	require.NoError(t, err)
	require.Equal(t, string(want), cluster.sentBulkBody(), "the bulk body must be exactly the derived updates")

	paths := cluster.paths()
	require.Equal(t, 1, cluster.countPath("/_bulk"))
	mappingAt, bulkAt := indexOf(paths, "/transactions-000001/_mapping"), indexOf(paths, "/_bulk")
	require.True(t, mappingAt >= 0 && mappingAt < bulkAt, "the mapping must be put before the first write; requests: %v", paths)

	search := cluster.request("POST /logs/_search")
	require.Contains(t, search, "scroll=60000ms", "the first page must open a scroll with the keepalive")
	require.Contains(t, search, "allow_partial_search_results=false")
	require.Contains(t, search, "size=10", "the page size must follow the batch size")
	require.Contains(t, search, "_source=address%2Cevents.address")
	next, clear := cluster.scrollBodies()
	require.JSONEq(t, `{"scroll_id":"cursor-1","scroll":"60000ms"}`, string(next),
		"the follow-up must carry the cursor and the keepalive in the body, in the unit Elasticsearch accepts")
	require.JSONEq(t, `{"scroll_id":["cursor-2"]}`, string(clear), "the last cursor must be cleared through the body")
	require.Contains(t, out.String(), "logs read: 2, with contracts: 1")
	require.Contains(t, out.String(), "updated: 1, already set: 0, no such transaction: 0, failed: 0")
}

func indexOf(paths []string, path string) int {
	for i, p := range paths {
		if p == path {
			return i
		}
	}

	return -1
}

// TestBackfill_LeavesAnUpToDateMappingAlone is the other side of the mapping guard: a target
// the new node already started against gets no mapping write, which is also what keeps the
// tool usable with a user that lacks the manage privilege on such a target.
func TestBackfill_LeavesAnUpToDateMappingAlone(t *testing.T) {
	cluster := startFake(t, &fakeES{aliases: []string{"transactions-000001"}, fieldType: "keyword", logs: map[string]logDocument{}})

	require.NoError(t, cluster.backfiller(t, options{}, io.Discard).backfill(context.Background()))
	require.Equal(t, 0, cluster.countPath("/transactions-000001/_mapping"), "requests: %v", cluster.paths())
}

// TestBackfill_RefusesATargetMappedWithAnotherType covers the state no run can repair: the
// field already mapped as text. Writing into it would make every node built with the field
// refuse to start, so the run must stop before the first bulk, and so must a dry run.
func TestBackfill_RefusesATargetMappedWithAnotherType(t *testing.T) {
	invoked := bech32(t, contractBytes(1))
	for _, dryRun := range []bool{false, true} {
		cluster := startFake(t, &fakeES{aliases: []string{"transactions-000001"}, fieldType: "text", logs: map[string]logDocument{
			hashOf("swap"): {Address: invoked},
		}})

		err := cluster.backfiller(t, options{dryRun: dryRun}, io.Discard).backfill(context.Background())
		require.ErrorContains(t, err, `maps scAddresses as "text"`, "dryRun=%v", dryRun)
		require.Equal(t, 0, cluster.countPath("/_bulk"), "dryRun=%v: nothing may be written", dryRun)
	}
}

func TestBackfill_DryRunWritesNothingAndReportsTheMapping(t *testing.T) {
	invoked := bech32(t, contractBytes(1))
	cluster := startFake(t, &fakeES{aliases: []string{"transactions-000001"}, logs: map[string]logDocument{
		hashOf("swap"): {Address: invoked},
	}})

	var out bytes.Buffer
	require.NoError(t, cluster.backfiller(t, options{dryRun: true}, &out).backfill(context.Background()))

	require.Equal(t, 0, cluster.countPath("/_bulk"), "a dry run must not touch the documents")
	require.Equal(t, 0, cluster.countPath("/transactions-000001/_mapping"), "a dry run must not touch the mapping either")
	require.Contains(t, out.String(), "mapping: contract.parameter.permissions.signers.algorithm, "+
		"contract.parameter.permissions.signers.algorithmName, contract.parameter.permissions.signers.keyId, "+
		"contract.parameter.permissions.signers.publicKey, receipts.signers.address, receipts.signers.algorithm, "+
		"receipts.signers.algorithmName, receipts.signers.keyId, scAddresses, signatures.address, "+
		"signatures.algorithm, signatures.algorithmName, signatures.keyId, signatures.publicKey, signatures.signature "+
		"not mapped on transactions-000001 yet; a real run maps them before writing")
	require.Contains(t, out.String(), "with contracts: 1 (dry run, nothing written)")
}

// TestBackfill_RefusesAnAliasSpanningSeveralIndices covers the rollover case: a bulk update
// addressed to such an alias fails per item, so the run must stop before the first batch
// and name the indices.
func TestBackfill_RefusesAnAliasSpanningSeveralIndices(t *testing.T) {
	cluster := startFake(t, &fakeES{aliases: []string{"transactions-000002", "transactions-000001"}})

	err := cluster.backfiller(t, options{}, io.Discard).backfill(context.Background())

	require.ErrorContains(t, err, "exactly one index")
	require.ErrorContains(t, err, "transactions-000001, transactions-000002")
	require.Equal(t, 0, cluster.countPath("/_bulk"))
}

func TestBackfill_SurfacesABulkFailure(t *testing.T) {
	invoked := bech32(t, contractBytes(1))
	cluster := startFake(t, &fakeES{failBulk: true, aliases: []string{"transactions-000001"}, logs: map[string]logDocument{
		hashOf("swap"): {Address: invoked},
	}})

	require.ErrorContains(t, cluster.backfiller(t, options{}, io.Discard).backfill(context.Background()), "bulk update")
}

// TestBackfill_ReportsAFailedScrollCleanup keeps the clean-up non-fatal but visible: a
// cursor the source refuses to release stays open until the keepalive expires, and the
// operator should read that in the output rather than nothing.
func TestBackfill_ReportsAFailedScrollCleanup(t *testing.T) {
	cluster := startFake(t, &fakeES{failClear: true, aliases: []string{"transactions-000001"}, fieldType: "keyword", logs: map[string]logDocument{}})

	var out bytes.Buffer
	require.NoError(t, cluster.backfiller(t, options{}, &out).backfill(context.Background()))
	require.Contains(t, out.String(), "clear scroll: ")
	require.Contains(t, out.String(), "the source frees the cursor when the keepalive expires")
}

func TestPause_StopsWhenTheRunIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	started := time.Now()
	require.ErrorIs(t, pause(ctx, time.Hour), context.Canceled)
	require.Less(t, time.Since(started), time.Second, "a cancelled run must not sit out the pause")
	require.NoError(t, pause(context.Background(), 0))
}

// TestReport_CountsWhatIsLeftDirectly pins the three counts and, above all, that "without
// it" is its own query rather than a difference: the two totals are over one population,
// but a transaction whose log names no contract sits in the first and never in the second.
func TestReport_CountsWhatIsLeftDirectly(t *testing.T) {
	cluster := startFake(t, &fakeES{counts: []int64{480483, 479460, 1023}})

	var out bytes.Buffer
	require.NoError(t, report(context.Background(), cluster.client, &out))
	require.Contains(t, out.String(), "smart contract transactions with logs: 480483, of which carrying scAddresses: 479460, without it: 1023")
	require.Equal(t, 3, cluster.countPath("/transactions/_count"), "the remainder must be counted, not computed")
}

func TestReport_SurfacesACountFailure(t *testing.T) {
	cluster := startFake(t, &fakeES{failCount: true})

	require.ErrorContains(t, report(context.Background(), cluster.client, io.Discard), "count")
}

func TestParseFlags_ReadsEveryOption(t *testing.T) {
	opts, err := parseFlags([]string{"-source-url", "http://src:9200", "-target-url", "http://dst:9200", "-batch-size", "25",
		"-pause", "2s", "-scroll-keepalive", "3m", "-timestamp-from", "5", "-timestamp-to", "9", "-dry-run"})
	require.NoError(t, err)

	require.Equal(t, options{sourceURL: "http://src:9200", targetURL: "http://dst:9200", batchSize: 25, pause: 2 * time.Second,
		scrollKeepAlive: 3 * time.Minute, timestampFrom: 5, timestampTo: 9, dryRun: true}, opts)

	_, err = parseFlags([]string{"-no-such-flag"})
	require.Error(t, err)
}

// TestRun_RefusesToStartOnBadOptions covers the validation that runs before any client is
// built: the clusters, the values that would read nothing or fail late, and a URL that
// smuggles a password past the environment.
func TestRun_RefusesToStartOnBadOptions(t *testing.T) {
	valid := options{sourceURL: "http://src:9200", targetURL: "http://dst:9200", batchSize: 10, scrollKeepAlive: time.Minute}

	for name, broken := range map[string]func(o *options){
		"-target-url is required":                     func(o *options) { o.targetURL = "" },
		"-source-url is required unless -verify-only": func(o *options) { o.sourceURL = "" },
		"-batch-size must be positive":                func(o *options) { o.batchSize = 0 },
		"-scroll-keepalive must be positive":          func(o *options) { o.scrollKeepAlive = 0 },
		"-target-url carries credentials":             func(o *options) { o.targetURL = "http://user:secret@dst:9200" },
		"-source-url carries credentials":             func(o *options) { o.sourceURL = "http://user:secret@src:9200" },
	} {
		opts := valid
		broken(&opts)
		require.ErrorContains(t, run(opts), name)
	}
}

// TestRun_EndToEnd drives main's run against the fake cluster in both modes that need no
// real chain: a dry run over the logs, and a verify-only report.
func TestRun_EndToEnd(t *testing.T) {
	invoked := bech32(t, contractBytes(1))
	cluster := startFake(t, &fakeES{aliases: []string{"transactions-000001"}, counts: []int64{3, 2, 1, 3, 2, 1}, logs: map[string]logDocument{
		hashOf("swap"): {Address: invoked},
	}})

	require.NoError(t, run(options{sourceURL: cluster.server.URL, targetURL: cluster.server.URL, batchSize: 10, scrollKeepAlive: time.Minute, dryRun: true}))
	require.Equal(t, 0, cluster.countPath("/_bulk"))

	require.NoError(t, run(options{targetURL: cluster.server.URL, batchSize: 10, scrollKeepAlive: time.Minute, verifyOnly: true}))
	require.Equal(t, 6, cluster.countPath("/transactions/_count"), "both modes end with the report")
}

func TestBackfill_RejectsPartialPages(t *testing.T) {
	for _, stage := range []string{"search", "scroll"} {
		for _, failure := range []struct{ name, body string }{
			{"timeout", `"timed_out":true`},
			{"shard-failure", `"_shards":{"total":2,"successful":1,"failed":1}`},
		} {
			for _, hits := range []struct{ name, body string }{
				{"empty", `[]`},
				{"nonempty", fmt.Sprintf(`[{"_id":"61","_source":{"address":%q}}]`, bech32(t, contractBytes(1)))},
			} {
				t.Run(stage+"/"+failure.name+"/"+hits.name, func(t *testing.T) {
					response := fmt.Sprintf(`{"_scroll_id":"failed-cursor",%s,"hits":{"hits":%s}}`, failure.body, hits.body)
					fake := &fakeES{aliases: []string{"transactions-000001"}, fieldType: "keyword", logs: map[string]logDocument{hashOf("plain"): {}}}
					if stage == "search" {
						fake.partialSearch = response
					} else {
						fake.partialScroll = response
					}
					cluster := startFake(t, fake)
					var out bytes.Buffer
					ctx, cancel := context.WithTimeout(context.Background(), time.Second)
					defer cancel()
					err := cluster.backfiller(t, options{}, &out).backfill(ctx)
					require.ErrorContains(t, err, "incomplete")
					require.Zero(t, cluster.countPath("/_bulk"))
					_, clear := cluster.scrollBodies()
					require.JSONEq(t, `{"scroll_id":["failed-cursor"]}`, string(clear))
					require.NotContains(t, out.String(), "logs read:")
				})
			}
		}
	}
}

// Run with BACKFILL_TEST_ES_URL pointing at a disposable Elasticsearch instance.
// The test creates and deletes its own uniquely named index.
func TestBulkUpdate_PreservesAddressesIntegration(t *testing.T) {
	endpoint := os.Getenv("BACKFILL_TEST_ES_URL")
	if endpoint == "" {
		t.Skip("set BACKFILL_TEST_ES_URL to run against Elasticsearch")
	}
	client, err := elasticsearch.NewClient(elasticsearch.Config{Addresses: []string{endpoint}})
	require.NoError(t, err)
	index := fmt.Sprintf("backfill-test-%d", time.Now().UnixNano())
	check := func(t *testing.T, res *esapi.Response, err error) {
		t.Helper()
		require.NoError(t, err)
		defer res.Body.Close()
		raw, readErr := io.ReadAll(res.Body)
		require.NoError(t, readErr)
		require.False(t, res.IsError(), "%s", raw)
	}
	created, err := client.Indices.Create(index)
	check(t, created, err)
	t.Cleanup(func() {
		deleted, deleteErr := client.Indices.Delete([]string{index})
		check(t, deleted, deleteErr)
	})
	for _, tc := range []struct {
		name, initial string
		want          []string
		updated       int
	}{
		{"missing-field", `{}`, []string{"a", "b"}, 1},
		{"null-field", `{"scAddresses":null}`, []string{"a", "b"}, 1},
		{"empty-field", `{"scAddresses":[]}`, []string{"a", "b"}, 1},
		{"existing-superset", `{"scAddresses":["a","b","c"]}`, []string{"a", "b", "c"}, 0},
		{"overlap", `{"scAddresses":["b","c"]}`, []string{"a", "b", "c"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			indexed, err := client.Index(index, strings.NewReader(tc.initial), client.Index.WithDocumentID(tc.name))
			check(t, indexed, err)
			b := &backfiller{target: client, out: io.Discard}
			result, err := b.apply(context.Background(), index, map[string][]string{tc.name: {"b", "a", "b"}})
			require.NoError(t, err)
			require.Equal(t, tc.updated, result.updated)
			require.Equal(t, 1-tc.updated, result.unchanged)
			res, err := client.Get(index, tc.name)
			require.NoError(t, err)
			defer res.Body.Close()
			var doc struct {
				Source struct {
					Addresses []string `json:"scAddresses"`
				} `json:"_source"`
			}
			require.NoError(t, json.NewDecoder(res.Body).Decode(&doc))
			require.Equal(t, tc.want, doc.Source.Addresses)
			result, err = b.apply(context.Background(), index, map[string][]string{tc.name: {"a", "b"}})
			require.NoError(t, err)
			require.Equal(t, applyResult{unchanged: 1}, result)
		})
	}
	result, err := (&backfiller{target: client, out: io.Discard}).apply(context.Background(), index, map[string][]string{"absent": {"a"}})
	require.NoError(t, err)
	require.Equal(t, applyResult{missing: 1}, result)
}
