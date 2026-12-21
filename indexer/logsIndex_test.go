package indexer

import (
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
		{"a refused create does not stop start-up",
			logsCluster{headStatus: missing, deleteStatus: missing, putStatus: bad}, []string{headLogs, deleteTemplate, putLogs}},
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

// TestLogsIndex_MapsEveryField holds the mapping to the structs it describes, and each field
// to the type dynamic mapping gives it on a cluster that predates the explicit mapping.
func TestLogsIndex_MapsEveryField(t *testing.T) {
	t.Parallel()

	mappings := templates.LogsIndex["mappings"].(templates.Object)
	require.Equal(t, false, mappings["dynamic"])

	properties := mappings["properties"].(templates.Object)
	events := properties["events"].(templates.Object)
	require.Equal(t, "object", events["type"], "a nested document is rejected above 10000 events")

	requireFieldsMapped(t, reflect.TypeOf(data.Logs{}), properties)
	requireFieldsMapped(t, reflect.TypeOf(data.Event{}), events["properties"].(templates.Object))
}

func requireFieldsMapped(t *testing.T, typ reflect.Type, properties templates.Object) {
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
		if name == "events" {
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

func TestNewElasticProcessor_CreatesTheLogsIndex(t *testing.T) {
	t.Parallel()

	createErr := errors.New("create refused")

	for _, useKibana := range []bool{false, true} {
		calls := 0
		args := createMockElasticProcessorArgs()
		args.UseKibana = useKibana
		args.EnabledIndexes = map[string]struct{}{logsIndex: {}}
		args.DBClient = &imock.DatabaseWriterStub{
			CheckAndCreateAliasedIndexCalled: func(alias string, index string, _ templates.Object) error {
				calls++
				require.Equal(t, "logs", alias)
				require.Equal(t, "logs-000001", index)
				return createErr
			},
		}

		_, err := NewElasticProcessor(args)
		require.ErrorIs(t, err, createErr)
		require.Equal(t, 1, calls)

		args.EnabledIndexes = map[string]struct{}{blockIndex: {}}
		_, err = NewElasticProcessor(args)
		require.NoError(t, err)
		require.Equal(t, 1, calls, "a node that does not index logs leaves the index alone")
	}
}
