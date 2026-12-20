package block_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/data/api"
	dataBlock "github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/network/api/block"
	apiErrors "github.com/klever-io/klever-go/network/api/errors"
	"github.com/klever-io/klever-go/network/api/middleware"
	"github.com/klever-io/klever-go/network/api/mock"
	"github.com/klever-io/klever-go/network/api/shared"
	"github.com/klever-io/klever-go/network/api/wrapper"
	"github.com/stretchr/testify/assert"
)

type blockResponseData struct {
	Block dataBlock.Block `json:"block"`
}

type blockResponse struct {
	Data  blockResponseData `json:"data"`
	Error string            `json:"error"`
	Code  string            `json:"code"`
}

func TestGetBlockByNonce_NilContextShouldError(t *testing.T) {
	t.Parallel()
	ws := startNodeServer(nil)

	req, _ := http.NewRequest("GET", "/block/by-nonce/5", nil)
	resp := httptest.NewRecorder()
	ws.ServeHTTP(resp, req)
	response := shared.GenericAPIResponse{}
	loadResponse(resp.Body, &response)

	assert.Equal(t, shared.ReturnCodeInternalError, response.Code)
	assert.True(t, strings.Contains(response.Error, apiErrors.ErrNilAppContext.Error()))
}

func TestGetBlockByNonce_WrongFacadeShouldErr(t *testing.T) {
	t.Parallel()

	ws := startNodeServerWrongFacade()

	req, _ := http.NewRequest("GET", "/block/by-nonce/2", nil)
	resp := httptest.NewRecorder()
	ws.ServeHTTP(resp, req)

	response := blockResponse{}
	loadResponse(resp.Body, &response)
	assert.Equal(t, http.StatusInternalServerError, resp.Code)
	assert.True(t, strings.Contains(response.Error, apiErrors.ErrInvalidAppContext.Error()))
}

func TestGetBlockByNonce_EmptyNonceUrlParameterShouldErr(t *testing.T) {
	t.Parallel()

	facade := mock.Facade{
		GetBlockByNonceCalled: func(_ uint64, _ bool) (*api.Block, error) {
			return &api.Block{}, nil
		},
	}

	ws := startNodeServer(&facade)

	req, _ := http.NewRequest("GET", "/block/by-nonce", nil)
	resp := httptest.NewRecorder()
	ws.ServeHTTP(resp, req)

	response := blockResponse{}
	loadResponse(resp.Body, &response)
	assert.Equal(t, http.StatusNotFound, resp.Code)
}

func TestGetBlockByNonce_InvalidNonceShouldErr(t *testing.T) {
	t.Parallel()

	facade := mock.Facade{
		GetBlockByNonceCalled: func(_ uint64, _ bool) (*api.Block, error) {
			return &api.Block{}, nil
		},
	}

	ws := startNodeServer(&facade)

	req, _ := http.NewRequest("GET", "/block/by-nonce/invalid", nil)
	resp := httptest.NewRecorder()
	ws.ServeHTTP(resp, req)

	response := blockResponse{}
	loadResponse(resp.Body, &response)
	assert.Equal(t, http.StatusBadRequest, resp.Code)

	assert.True(t, strings.Contains(response.Error, apiErrors.ErrInvalidBlockNonce.Error()))
}

func TestGetBlockByNonce_FacadeErrorShouldErr(t *testing.T) {
	t.Parallel()

	expectedErr := errors.New("local err")
	facade := mock.Facade{
		GetBlockByNonceCalled: func(_ uint64, _ bool) (*api.Block, error) {
			return nil, expectedErr
		},
	}

	ws := startNodeServer(&facade)

	req, _ := http.NewRequest("GET", "/block/by-nonce/37", nil)
	resp := httptest.NewRecorder()
	ws.ServeHTTP(resp, req)

	response := blockResponse{}
	loadResponse(resp.Body, &response)
	assert.Equal(t, http.StatusInternalServerError, resp.Code)

	assert.True(t, strings.Contains(response.Error, expectedErr.Error()))
}

func TestGetBlockByNonce_ShouldWork(t *testing.T) {
	t.Parallel()

	expectedBlock := dataBlock.Block{
		Header: &dataBlock.BlockHeader{
			Nonce: 37,
			Slot:  39,
		},
	}
	facade := mock.Facade{
		GetBlockByNonceCalled: func(_ uint64, _ bool) (*api.Block, error) {
			return &api.Block{Block: &expectedBlock}, nil
		},
	}

	ws := startNodeServer(&facade)

	req, _ := http.NewRequest("GET", "/block/by-nonce/37", nil)
	resp := httptest.NewRecorder()
	ws.ServeHTTP(resp, req)

	response := blockResponse{}
	loadResponse(resp.Body, &response)
	assert.Equal(t, http.StatusOK, resp.Code)

	assert.Equal(t, expectedBlock.Clone(), response.Data.Block.Clone())
}

// ---- by hash

func TestGetBlockByHash_NilContextShouldError(t *testing.T) {
	t.Parallel()
	ws := startNodeServer(nil)

	req, _ := http.NewRequest("GET", "/block/by-hash/5", nil)
	resp := httptest.NewRecorder()
	ws.ServeHTTP(resp, req)
	response := shared.GenericAPIResponse{}
	loadResponse(resp.Body, &response)

	assert.Equal(t, shared.ReturnCodeInternalError, response.Code)
	assert.True(t, strings.Contains(response.Error, apiErrors.ErrNilAppContext.Error()))
}

func TestGetBlockByHash_WrongFacadeShouldErr(t *testing.T) {
	t.Parallel()

	ws := startNodeServerWrongFacade()

	req, _ := http.NewRequest("GET", "/block/by-hash/2", nil)
	resp := httptest.NewRecorder()
	ws.ServeHTTP(resp, req)

	response := blockResponse{}
	loadResponse(resp.Body, &response)
	assert.Equal(t, http.StatusInternalServerError, resp.Code)
	assert.True(t, strings.Contains(response.Error, apiErrors.ErrInvalidAppContext.Error()))
}

func TestGetBlockByHash_NoHashUrlParameterShouldErr(t *testing.T) {
	t.Parallel()

	facade := mock.Facade{
		GetBlockByNonceCalled: func(_ uint64, _ bool) (*api.Block, error) {
			return &api.Block{}, nil
		},
	}

	ws := startNodeServer(&facade)

	req, _ := http.NewRequest("GET", "/block/by-hash", nil)
	resp := httptest.NewRecorder()
	ws.ServeHTTP(resp, req)

	response := blockResponse{}
	loadResponse(resp.Body, &response)
	assert.Equal(t, http.StatusNotFound, resp.Code)
}

func TestGetBlockByHash_FacadeErrorShouldErr(t *testing.T) {
	t.Parallel()

	expectedErr := errors.New("local err")
	facade := mock.Facade{
		GetBlockByHashCalled: func(_ string, _ bool) (*api.Block, error) {
			return nil, expectedErr
		},
	}

	ws := startNodeServer(&facade)

	req, _ := http.NewRequest("GET", "/block/by-hash/hash", nil)
	resp := httptest.NewRecorder()
	ws.ServeHTTP(resp, req)

	response := blockResponse{}
	loadResponse(resp.Body, &response)
	assert.Equal(t, http.StatusInternalServerError, resp.Code)

	assert.True(t, strings.Contains(response.Error, expectedErr.Error()))
}

func TestGetBlockByHash_ShouldWork(t *testing.T) {
	t.Parallel()

	expectedBlock := dataBlock.Block{
		Header: &dataBlock.BlockHeader{
			Nonce: 37,
			Slot:  39,
		},
	}
	facade := mock.Facade{
		GetBlockByHashCalled: func(_ string, _ bool) (*api.Block, error) {
			return &api.Block{Block: &expectedBlock}, nil
		},
	}

	ws := startNodeServer(&facade)

	req, _ := http.NewRequest("GET", "/block/by-hash/hash", nil)
	resp := httptest.NewRecorder()
	ws.ServeHTTP(resp, req)

	response := blockResponse{}
	loadResponse(resp.Body, &response)
	assert.Equal(t, http.StatusOK, resp.Code)

	assert.Equal(t, expectedBlock.Clone(), response.Data.Block.Clone())
}

func TestGetEpochStart(t *testing.T) {
	t.Parallel()

	expected := &api.EpochStartCheckpoint{Epoch: 7, Nonce: 70, Hash: "aa", PrevHash: "bb", Checkpoint: "7:aa:bb"}
	facade := mock.Facade{
		GetEpochStartCheckpointCalled: func(epoch uint32) (*api.EpochStartCheckpoint, error) {
			if epoch != 7 {
				return nil, errors.New("not found")
			}
			return expected, nil
		},
	}
	ws := startNodeServer(&facade)

	get := func(path string) (*httptest.ResponseRecorder, string, *api.EpochStartCheckpoint) {
		resp := httptest.NewRecorder()
		req, _ := http.NewRequest("GET", path, nil)
		ws.ServeHTTP(resp, req)

		response := struct {
			Data struct {
				EpochStart *api.EpochStartCheckpoint `json:"epochStart"`
			} `json:"data"`
			Error string `json:"error"`
		}{}
		loadResponse(resp.Body, &response)
		return resp, response.Error, response.Data.EpochStart
	}

	resp, _, checkpoint := get("/block/epoch-start/7")
	assert.Equal(t, http.StatusOK, resp.Code)
	assert.Equal(t, expected, checkpoint)

	resp, errMsg, _ := get("/block/epoch-start/4294967296")
	assert.Equal(t, http.StatusBadRequest, resp.Code)
	assert.Contains(t, errMsg, apiErrors.ErrInvalidEpoch.Error())

	resp, errMsg, _ = get("/block/epoch-start/8")
	assert.Equal(t, http.StatusInternalServerError, resp.Code)
	assert.Contains(t, errMsg, "not found")

	for _, path := range []string{"/block/by-nonce/5?withTxs=maybe", "/block/by-hash/aa?withTxs=maybe"} {
		resp, errMsg, _ = get(path)
		assert.Equal(t, http.StatusBadRequest, resp.Code, path)
		assert.Contains(t, errMsg, apiErrors.ErrInvalidQueryParameter.Error(), path)
	}

	resp = httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/block/epoch-start/7", nil)
	startNodeServer(nil).ServeHTTP(resp, req)
	assert.Equal(t, http.StatusInternalServerError, resp.Code, "no facade")
}

func startNodeServer(handler block.BlockService) *gin.Engine {
	ws := gin.New()
	ws.Use(cors.Default())
	blockRoutes := ws.Group("/block")
	if handler != nil {
		blockRoutes.Use(middleware.WithFacade(handler))
	}
	blockRoute, _ := wrapper.NewRouterWrapper("block", blockRoutes, getRoutesConfig())
	block.Routes(blockRoute)
	return ws
}

func getRoutesConfig() config.APIRoutesConfig {
	return config.APIRoutesConfig{
		APIPackages: map[string]config.APIPackageConfig{
			"block": {
				Routes: []config.RouteConfig{
					{Name: "/by-nonce/:nonce", Open: true},
					{Name: "/by-hash/:hash", Open: true},
					{Name: "/epoch-start/:epoch", Open: true},
				},
			},
		},
	}
}

func loadResponse(rsp io.Reader, destination interface{}) {
	jsonParser := json.NewDecoder(rsp)
	err := jsonParser.Decode(destination)
	logError(err)
}

func logError(err error) {
	if err != nil {
		fmt.Println(err)
	}
}

func startNodeServerWrongFacade() *gin.Engine {
	ws := gin.New()
	ws.Use(cors.Default())
	ws.Use(func(c *gin.Context) {
		c.Set("facade", mock.WrongFacade{})
	})
	ginBlockRoute := ws.Group("/block")
	blockRoute, _ := wrapper.NewRouterWrapper("block", ginBlockRoute, getRoutesConfig())
	block.Routes(blockRoute)
	return ws
}
