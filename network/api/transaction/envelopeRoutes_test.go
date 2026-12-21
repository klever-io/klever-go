package transaction_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/klever-io/klever-go/data/transaction"
	indexerData "github.com/klever-io/klever-go/indexer/data"
	"github.com/klever-io/klever-go/network/api/mock"
	"github.com/klever-io/klever-go/network/api/shared"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// KLC-3131: a transaction signed through the signature envelope (field 9) reaches the facade with
// its envelope intact from every endpoint that takes a signed transaction. The envelope is the
// proto's JSON: algorithm is the numeric id, keyId and signature are base64.
func TestTransactionRoutes_KeepTheSignatureEnvelope(t *testing.T) {
	t.Parallel()

	keyID := bytes.Repeat([]byte{7}, 32)
	signature := bytes.Repeat([]byte{9}, 2420)
	envelope := `[{"algorithm":1,"keyId":"` + base64.StdEncoding.EncodeToString(keyID) +
		`","signature":"` + base64.StdEncoding.EncodeToString(signature) + `"}]`
	signedTx := `{"RawData":{"Nonce":3},"Signatures":` + envelope + `}`
	legacyTx := `{"RawData":{"Nonce":3},"Signature":["` + base64.StdEncoding.EncodeToString(signature[:64]) + `"]}`

	requireEnvelope := func(t *testing.T, tx *transaction.Transaction) {
		require.Len(t, tx.Signatures, 1)
		assert.Equal(t, transaction.SignatureAlgorithm_SigMLDSA44, tx.Signatures[0].Algorithm)
		assert.Equal(t, keyID, tx.Signatures[0].KeyId)
		assert.Equal(t, signature, tx.Signatures[0].Signature)
		assert.Empty(t, tx.Signature)
	}
	requireLegacy := func(t *testing.T, tx *transaction.Transaction) {
		require.Len(t, tx.Signature, 1)
		assert.Equal(t, signature[:64], tx.Signature[0])
		assert.Empty(t, tx.Signatures)
	}

	cases := []struct {
		name string
		path string
		body func(tx string) string
		run  func(t *testing.T, check func(*testing.T, *transaction.Transaction)) *mock.Facade
	}{
		{name: "broadcast", path: "/transaction/broadcast",
			body: func(tx string) string { return `{"tx":` + tx + `}` },
			run: func(t *testing.T, check func(*testing.T, *transaction.Transaction)) *mock.Facade {
				return &mock.Facade{SendTransactionHandler: func(tx *transaction.Transaction) (string, error) {
					check(t, tx)
					return "hash", nil
				}}
			}},
		{name: "bulk broadcast", path: "/transaction/broadcast",
			body: func(tx string) string { return `{"txs":[` + tx + `,` + tx + `]}` },
			run: func(t *testing.T, check func(*testing.T, *transaction.Transaction)) *mock.Facade {
				return &mock.Facade{SendBulkTransactionsHandler: func(txs []*transaction.Transaction) ([]string, error) {
					require.Len(t, txs, 2)
					for _, tx := range txs {
						check(t, tx)
					}
					return []string{"a", "b"}, nil
				}}
			}},
		{name: "estimate fee", path: "/transaction/estimate-fee",
			body: func(tx string) string { return tx },
			run: func(t *testing.T, check func(*testing.T, *transaction.Transaction)) *mock.Facade {
				return &mock.Facade{EstimateTransactionFeesHandler: func(tx *transaction.Transaction) (*transaction.FeesResponse, error) {
					check(t, tx)
					return &transaction.FeesResponse{CostResponse: &transaction.CostResponse{}}, nil
				}}
			}},
		{name: "decode", path: "/transaction/decode",
			body: func(tx string) string { return tx },
			run: func(t *testing.T, check func(*testing.T, *transaction.Transaction)) *mock.Facade {
				return &mock.Facade{DecodeTransactionHandler: func(tx *transaction.Transaction) (*indexerData.Transaction, error) {
					check(t, tx)
					return &indexerData.Transaction{}, nil
				}}
			}},
	}

	for _, tc := range cases {
		for _, kind := range []struct {
			name  string
			tx    string
			check func(*testing.T, *transaction.Transaction)
		}{{"field 9", signedTx, requireEnvelope}, {"legacy", legacyTx, requireLegacy}} {
			t.Run(tc.name+" "+kind.name, func(t *testing.T) {
				t.Parallel()
				ws := startNodeServer(tc.run(t, kind.check))
				req, _ := http.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body(kind.tx)))
				resp := httptest.NewRecorder()
				ws.ServeHTTP(resp, req)

				response := shared.GenericAPIResponse{}
				loadResponse(resp.Body, &response)
				require.Equal(t, http.StatusOK, resp.Code, response.Error)
			})
		}
	}
}

// KLC-3131: decode shows each envelope signer as a permission signer is named, a post-quantum one by
// algorithm and hex key id and an ed25519 one by address, with its hex signature
func TestDecodeTX_ShowsTheSignatureEnvelope(t *testing.T) {
	t.Parallel()

	decoded := &indexerData.Transaction{Signatures: []indexerData.TxSignature{
		{SignerAlgorithm: &indexerData.SignerAlgorithm{Algorithm: 1, AlgorithmName: "MLDSA44", KeyID: "0707"}, Signature: "0909"},
		{Address: "klv1signer", Signature: "0505"},
	}}
	ws := startNodeServer(&mock.Facade{DecodeTransactionHandler: func(*transaction.Transaction) (*indexerData.Transaction, error) {
		return decoded, nil
	}})
	req, _ := http.NewRequest(http.MethodPost, "/transaction/decode", strings.NewReader(`{"RawData":{}}`))
	resp := httptest.NewRecorder()
	ws.ServeHTTP(resp, req)
	require.Equal(t, http.StatusOK, resp.Code)

	var body struct {
		Data struct {
			Tx json.RawMessage `json:"tx"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &body))
	assert.Contains(t, string(body.Data.Tx),
		`"signatures":[{"address":"","algorithm":1,"algorithmName":"MLDSA44","keyId":"0707","signature":"0909"},`+
			`{"address":"klv1signer","signature":"0505"}]`)
}
