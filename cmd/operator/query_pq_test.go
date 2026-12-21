package main

import (
	stdjson "encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	nodeConfig "github.com/klever-io/klever-go/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeNode answers /node/enable-epochs with enableEpochs and /node/status with status
func fakeNode(t *testing.T, enableEpochs any, status string) *httptest.Server {
	t.Helper()
	body, err := stdjson.Marshal(map[string]any{"data": map[string]any{"config": enableEpochs}})
	require.NoError(t, err)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/node/enable-epochs":
			_, _ = w.Write(body)
		case "/node/status":
			_, _ = w.Write([]byte(status))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The operator shows a transaction's permission signers under the fork as the node reports it: at
// the block's epoch, or at the node's current epoch for one not in a block yet (KLC-3131). When the
// node can't tell, the operator takes the chain as before the fork.
func TestPQSignersAt(t *testing.T) {
	prevNodeAPI := nodeAPI
	t.Cleanup(func() { nodeAPI = prevNodeAPI })

	// the config as the node's encoding/json marshals it
	scheduled := nodeConfig.EnableEpochsConfig{EnableEpochs: nodeConfig.EnableEpochs{PQSignaturesV1: 5}}
	before, at := uint32(4), uint32(5)

	nodeAPI = fakeNode(t, scheduled, `{"data":{"metrics":{"klv_epoch_number":4}}}`).URL
	assert.False(t, pqSignersAt(&before), "a block before the activation epoch")
	assert.True(t, pqSignersAt(&at), "a block at the activation epoch")
	assert.False(t, pqSignersAt(nil), "a transaction not in a block takes the node's current epoch")

	nodeAPI = fakeNode(t, scheduled, `{"data":{"metrics":{"klv_epoch_number":6}}}`).URL
	assert.True(t, pqSignersAt(nil), "a node past the activation epoch")

	nodeAPI = fakeNode(t, scheduled, `{"data":{"metrics":{}}}`).URL
	assert.False(t, pqSignersAt(nil), "a node that reports no epoch")

	nodeAPI = fakeNode(t, map[string]any{"EnableEpochs": map[string]any{"ClaimKFI": 0}}, "").URL
	assert.False(t, pqSignersAt(&at), "a node built before the fork doesn't schedule it")

	unreachable := fakeNode(t, scheduled, "")
	nodeAPI = unreachable.URL
	unreachable.Close()
	assert.False(t, pqSignersAt(&at), "a node that can't answer")
}
