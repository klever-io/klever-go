package indexer

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/klever-io/klever-go/indexer/data"
	imock "github.com/klever-io/klever-go/indexer/mock"
	"github.com/klever-io/klever-go/indexer/templates"
	"github.com/stretchr/testify/require"
)

const (
	headLogs       = "HEAD /logs"
	deleteTemplate = "DELETE /_template/logs"
	putLogs        = "PUT /logs-000001"
	putAlias       = "PUT /logs-000001/_aliases/logs"
)

// logsCluster answers the requests CheckAndCreateAliasedIndex sends.
type logsCluster struct {
	headStatus   int
	deleteStatus int
	putStatus    int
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
	case deleteTemplate:
		w.WriteHeader(c.deleteStatus)
	case putLogs:
		var raw []byte
		if raw, c.readErr = io.ReadAll(r.Body); c.readErr == nil {
			c.readErr = json.Unmarshal(raw, &c.body)
		}
		w.WriteHeader(c.putStatus)
	case putAlias:
		w.WriteHeader(http.StatusOK)
	default:
		w.WriteHeader(http.StatusTeapot)
	}
}

func TestCheckAndCreateAliasedIndex(t *testing.T) {
	t.Parallel()

	const ok, missing, bad = http.StatusOK, http.StatusNotFound, http.StatusBadRequest

	tests := []struct {
		name    string
		cluster logsCluster
		want    []string
	}{
		{"an existing index or alias is only read",
			logsCluster{headStatus: ok}, []string{headLogs}},
		{"a new cluster gets the index",
			logsCluster{headStatus: missing, deleteStatus: missing, putStatus: ok}, []string{headLogs, deleteTemplate, putLogs}},
		{"a stored template is removed first",
			logsCluster{headStatus: missing, deleteStatus: ok, putStatus: ok}, []string{headLogs, deleteTemplate, putLogs}},
		{"a template that cannot be removed does not stop the create",
			logsCluster{headStatus: missing, deleteStatus: http.StatusForbidden, putStatus: ok}, []string{headLogs, deleteTemplate, putLogs}},
		{"a refused create falls back to the alias, for an index that lost it",
			logsCluster{headStatus: missing, deleteStatus: missing, putStatus: bad}, []string{headLogs, deleteTemplate, putLogs, putAlias}},
		{"an unclear existence check writes nothing",
			logsCluster{headStatus: http.StatusForbidden}, []string{headLogs}},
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

		server := httptest.NewServer(http.NotFoundHandler())
		server.Close()

		require.Error(t, newMappingClient(t, server.URL).CheckAndCreateAliasedIndex(logsIndex, "logs-000001", templates.LogsIndex))
	})

	require.NotContains(t, templates.LogsIndex, "aliases", "the shared body must not be modified")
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
