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

// The operator shows a transaction's permission signers under the fork as the node reports it: at
// the block's epoch, or at the node's current epoch for one not in a block yet (KLC-3131)
func TestPQSignersAt(t *testing.T) {
	prevNodeAPI := nodeAPI
	t.Cleanup(func() { nodeAPI = prevNodeAPI })

	// the body the node's /node/enable-epochs sends: the config as encoding/json marshals it
	config, err := stdjson.Marshal(map[string]any{"data": map[string]any{
		"config": nodeConfig.EnableEpochsConfig{EnableEpochs: nodeConfig.EnableEpochs{PQSignaturesV1: 5}},
	}})
	require.NoError(t, err)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/node/enable-epochs":
			_, _ = w.Write(config)
		case "/node/status":
			_, _ = w.Write([]byte(`{"data":{"metrics":{"klv_epoch_number":4}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	nodeAPI = srv.URL

	before, at := uint32(4), uint32(5)
	assert.False(t, pqSignersAt(&before), "a block before the activation epoch")
	assert.True(t, pqSignersAt(&at), "a block at the activation epoch")
	assert.False(t, pqSignersAt(nil), "a transaction not in a block takes the node's current epoch")

	silent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/node/enable-epochs" {
			_, _ = w.Write(config)
			return
		}
		_, _ = w.Write([]byte(`{"data":{"metrics":{}}}`))
	}))
	t.Cleanup(silent.Close)
	nodeAPI = silent.URL
	assert.True(t, pqSignersAt(nil), "a node that reports no epoch leaves each signer as the transaction names it")

	nodeAPI = srv.URL
	srv.Close()
	assert.True(t, pqSignersAt(&before), "a node that can't answer leaves each signer as the transaction names it")
}
