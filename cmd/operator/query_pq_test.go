package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

// The operator shows a transaction's permission signers under the fork as the node reports it: at
// the block's epoch, or at the node's current epoch for one not in a block yet (KLC-3131)
func TestPQSignersAt(t *testing.T) {
	prevNodeAPI := nodeAPI
	t.Cleanup(func() { nodeAPI = prevNodeAPI })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/node/enable-epochs":
			_, _ = w.Write([]byte(`{"data":{"config":{"EnableEpochs":{"PQSignaturesV1":5}}}}`))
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

	srv.Close()
	assert.True(t, pqSignersAt(&before), "a node that can't answer leaves each signer as the transaction names it")
}
