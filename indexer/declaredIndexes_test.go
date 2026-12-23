package indexer

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	logger "github.com/klever-io/klever-go-logger"
	"github.com/klever-io/klever-go/indexer/data"
	imock "github.com/klever-io/klever-go/indexer/mock"
	"github.com/klever-io/klever-go/indexer/templates"
	"github.com/stretchr/testify/require"
)

const (
	headLogs       = "HEAD /logs"
	getTemplate    = "GET /_template/logs"
	deleteTemplate = "DELETE /_template/logs"
	putLogs        = "PUT /logs-000001"
	putAlias       = "PUT /logs-000001/_aliases/logs"
)

// logsCluster answers the requests CheckAndCreateAliasedIndex sends.
type logsCluster struct {
	headStatus   int
	template     string // the stored index_patterns, none when empty
	getStatus    int    // refuses to show the template when set
	deleteStatus int
	putStatus    int
	putResponse  string
	putCutOff    bool // closes the connection before the whole response is sent
	seen         []string
	body         map[string]interface{}
	readErr      error
}

func (c *logsCluster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Elastic-Product", "Elasticsearch")
	w.Header().Set("Content-Type", "application/json")

	request := r.Method + " " + r.URL.Path
	c.seen = append(c.seen, request)

	switch request {
	case headLogs:
		w.WriteHeader(c.headStatus)
	case getTemplate:
		if c.getStatus != 0 {
			w.WriteHeader(c.getStatus)
			return
		}
		if c.template == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"logs":{"index_patterns":`+c.template+`}}`)
	case deleteTemplate:
		w.WriteHeader(c.deleteStatus)
	case putLogs:
		var raw []byte
		if raw, c.readErr = io.ReadAll(r.Body); c.readErr == nil {
			c.readErr = json.Unmarshal(raw, &c.body)
		}
		if c.putCutOff {
			w.Header().Set("Content-Length", strconv.Itoa(len(c.putResponse)+1))
		}
		w.WriteHeader(c.putStatus)
		_, _ = io.WriteString(w, c.putResponse)
	case putAlias:
		w.WriteHeader(http.StatusOK)
	default:
		w.WriteHeader(http.StatusTeapot)
	}
}

func TestCheckAndCreateAliasedIndex(t *testing.T) {
	t.Parallel()

	// Cleanups run after the parallel subtests; the body of the test finishes before them.
	t.Cleanup(func() {
		require.NotContains(t, templates.LogsIndex, "aliases", "the shared body must not be modified")
	})

	const (
		ok, missing, bad, forbidden = http.StatusOK, http.StatusNotFound, http.StatusBadRequest, http.StatusForbidden

		ours   = `["logs-*"]`
		exists = `{"error":{"type":"resource_already_exists_exception"}}`
		badMap = `{"error":{"type":"mapper_parsing_exception"}}`
		quoted = `{"error":{"type":"illegal_argument_exception","reason":"not a resource_already_exists_exception"}}`
	)

	tests := []struct {
		name    string
		cluster logsCluster
		want    []string
	}{
		{"an existing index or alias is left alone",
			logsCluster{headStatus: ok}, []string{headLogs, getTemplate}},
		{"the stored template is removed from an existing cluster",
			logsCluster{headStatus: ok, template: ours, deleteStatus: ok}, []string{headLogs, getTemplate, deleteTemplate}},
		{"a new cluster gets the index",
			logsCluster{headStatus: missing, putStatus: ok}, []string{headLogs, getTemplate, putLogs}},
		{"the stored template is removed before the create",
			logsCluster{headStatus: missing, template: ours, deleteStatus: ok, putStatus: ok},
			[]string{headLogs, getTemplate, deleteTemplate, putLogs}},
		{"another application's template is left alone",
			logsCluster{headStatus: missing, template: `["logs-*","audit-*"]`, putStatus: ok},
			[]string{headLogs, getTemplate, putLogs}},
		{"a template that cannot be removed does not stop the create",
			logsCluster{headStatus: missing, template: ours, deleteStatus: forbidden, putStatus: ok},
			[]string{headLogs, getTemplate, deleteTemplate, putLogs}},
		{"an index that lost its alias gets it back",
			logsCluster{headStatus: missing, putStatus: bad, putResponse: exists},
			[]string{headLogs, getTemplate, putLogs, putAlias}},
		{"a create refused for another reason does not touch the alias",
			logsCluster{headStatus: missing, putStatus: bad, putResponse: badMap},
			[]string{headLogs, getTemplate, putLogs}},
		{"a create refused with text that only mentions the type does not touch the alias",
			logsCluster{headStatus: missing, putStatus: bad, putResponse: quoted},
			[]string{headLogs, getTemplate, putLogs}},
		{"a create refused without JSON does not touch the alias",
			logsCluster{headStatus: missing, putStatus: bad, putResponse: "resource_already_exists_exception"},
			[]string{headLogs, getTemplate, putLogs}},
		{"a create refused with a response that is cut off does not stop the start-up",
			logsCluster{headStatus: missing, putStatus: forbidden, putResponse: `{"error":`, putCutOff: true},
			[]string{headLogs, getTemplate, putLogs}},
		{"a hidden template does not stop the create",
			logsCluster{headStatus: missing, getStatus: forbidden, putStatus: ok},
			[]string{headLogs, getTemplate, putLogs}},
		{"an unclear existence check writes nothing",
			logsCluster{headStatus: forbidden}, []string{headLogs}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cluster := tt.cluster
			server := httptest.NewServer(&cluster)
			err := newMappingClient(t, server.URL).CheckAndCreateAliasedIndex(logsIndex, "logs-000001", templates.LogsIndex)
			server.Close()

			require.NoError(t, err)
			require.NoError(t, cluster.readErr)
			require.Equal(t, tt.want, cluster.seen)
			if cluster.body != nil {
				require.Equal(t, map[string]interface{}{"logs": map[string]interface{}{}}, cluster.body["aliases"])
				require.Contains(t, cluster.body, "mappings")
				require.Contains(t, cluster.body, "settings")
			}
		})
	}

	t.Run("an unreachable cluster is an error", func(t *testing.T) {
		t.Parallel()

		// not the port of a closed server: a parallel case can start its server on it
		require.Error(t, newMappingClient(t, "http://127.0.0.1:0").CheckAndCreateAliasedIndex(logsIndex, "logs-000001", templates.LogsIndex))
	})
}

// warningCounter counts the warnings and errors logged about creating an aliased index.
type warningCounter struct {
	count atomic.Int32
}

func (c *warningCounter) Write(p []byte) (int, error) { return len(p), nil }

func (c *warningCounter) Output(line logger.LogLineHandler) []byte {
	if line.GetMessage() == "elasticClient.CheckAndCreateAliasedIndex" && line.GetLogLevel() >= int32(logger.LogWarning) {
		c.count.Add(1)
	}
	return nil
}

func (c *warningCounter) IsInterfaceNil() bool { return c == nil }

// TestCheckAndCreateAliasedIndex_WarnsWhenItMatters is not parallel: the log observer is process-wide.
func TestCheckAndCreateAliasedIndex_WarnsWhenItMatters(t *testing.T) {
	tests := map[string]struct {
		cluster logsCluster
		want    int32
	}{
		"hidden template, existing index": {logsCluster{headStatus: http.StatusOK, getStatus: http.StatusForbidden}, 0},
		"not logged in, existing index":   {logsCluster{headStatus: http.StatusOK, getStatus: http.StatusUnauthorized}, 0},
		"hidden template, new index":      {logsCluster{headStatus: http.StatusNotFound, getStatus: http.StatusForbidden, putStatus: http.StatusOK}, 1},
		"template read fails otherwise":   {logsCluster{headStatus: http.StatusOK, getStatus: http.StatusInternalServerError}, 1},
		"template cannot be deleted":      {logsCluster{headStatus: http.StatusOK, template: `["logs-*"]`, deleteStatus: http.StatusForbidden}, 1},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			cluster := tt.cluster
			server := httptest.NewServer(&cluster)
			defer server.Close()

			warnings := &warningCounter{}
			require.NoError(t, logger.AddLogObserver(warnings, warnings))
			defer func() { require.NoError(t, logger.RemoveLogObserver(warnings)) }()

			require.NoError(t, newMappingClient(t, server.URL).CheckAndCreateAliasedIndex(logsIndex, "logs-000001", templates.LogsIndex))
			require.Equal(t, tt.want, warnings.count.Load())
		})
	}
}

// TestDeclaredIndexes_MapEveryField holds each mapping to the structs it describes, and each
// field to the type dynamic mapping gives it on a cluster that predates the explicit mapping.
func TestDeclaredIndexes_MapEveryField(t *testing.T) {
	t.Parallel()

	logs := templates.LogsIndex["mappings"].(templates.Object)
	require.Equal(t, false, logs["dynamic"])
	requireDocumentMapped(t, logs, "events", data.Logs{}, data.Event{})

	scDeploys := templates.SCDeploysIndex["mappings"].(templates.Object)
	require.NotContains(t, scDeploys, "dynamic", "readers search a name field the node does not write")
	requireDocumentMapped(t, scDeploys, "upgrades", data.ScDeployInfo{}, data.Upgrade{})
}

func requireDocumentMapped(t *testing.T, mappings templates.Object, list string, document interface{}, element interface{}) {
	t.Helper()

	properties := mappings["properties"].(templates.Object)
	elements := properties[list].(templates.Object)
	require.Equal(t, "object", elements["type"], "a document is rejected above 10000 nested elements")

	requireFieldsMapped(t, reflect.TypeOf(document), properties, list)
	requireFieldsMapped(t, reflect.TypeOf(element), elements["properties"].(templates.Object), "")
}

func requireFieldsMapped(t *testing.T, typ reflect.Type, properties templates.Object, list string) {
	t.Helper()

	dynamicString := templates.Object{"type": "text", "fields": templates.Object{
		"keyword": templates.Object{"type": "keyword", "ignore_above": 256},
	}}

	mapped := 0
	for i := 0; i < typ.NumField(); i++ {
		name := strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]
		if name == "-" {
			continue
		}
		mapped++
		require.Contains(t, properties, name, "%s.%s is not mapped", typ.Name(), typ.Field(i).Name)
		if name == list {
			continue
		}

		fieldType := typ.Field(i).Type
		if fieldType.Kind() == reflect.Slice {
			fieldType = fieldType.Elem()
		}
		want := templates.Object{"type": "long"}
		switch fieldType.Kind() {
		case reflect.String:
			want = dynamicString
		case reflect.Bool:
			want = templates.Object{"type": "boolean"}
		}
		require.Equal(t, want, properties[name], "%s.%s", typ.Name(), typ.Field(i).Name)
	}
	require.Len(t, properties, mapped, "%s: the mapping names a field the struct does not have", typ.Name())
}

func TestNewElasticProcessor_CreatesTheDeclaredIndexes(t *testing.T) {
	t.Parallel()

	bodies := map[string]templates.Object{logsIndex: templates.LogsIndex, scDeploysIndex: templates.SCDeploysIndex}
	createErr := errors.New("cluster unreachable")

	for _, useKibana := range []bool{false, true} {
		var created []string
		var result error
		args := createMockElasticProcessorArgs()
		args.UseKibana = useKibana
		args.DBClient = &imock.DatabaseWriterStub{
			CheckAndCreateAliasedIndexCalled: func(alias string, index string, body templates.Object) error {
				created = append(created, alias)
				require.Equal(t, alias+"-000001", index)
				require.Equal(t, bodies[alias], body)
				return result
			},
		}

		args.EnabledIndexes = map[string]struct{}{logsIndex: {}, scDeploysIndex: {}}
		_, err := NewElasticProcessor(args)
		require.NoError(t, err)
		require.Equal(t, []string{logsIndex, scDeploysIndex}, created)

		created = nil
		args.EnabledIndexes = map[string]struct{}{scDeploysIndex: {}}
		_, err = NewElasticProcessor(args)
		require.NoError(t, err)
		require.Equal(t, []string{scDeploysIndex}, created, "an index the node does not write is left alone")

		result = createErr
		_, err = NewElasticProcessor(args)
		require.ErrorIs(t, err, createErr)
	}
}

func TestGetElasticTemplates_LeavesOutTheDeclaredIndexes(t *testing.T) {
	t.Parallel()

	for _, indexTemplates := range []map[string]*bytes.Buffer{getTemplatesKibana(), getTemplatesNoKibana()} {
		require.NotContains(t, indexTemplates, logsIndex)
		require.NotContains(t, indexTemplates, scDeploysIndex)
	}
}
