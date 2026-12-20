package validator_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/network/api/validator"
	"github.com/stretchr/testify/assert"
)

type facadeStub struct {
	statisticsErr error
	peersErr      error
}

func (f *facadeStub) ValidatorStatisticsAPI() (map[string]*state.ValidatorApiResponse, error) {
	return nil, f.statisticsErr
}

func (f *facadeStub) PeersAPI() ([]state.PeerAccountHandler, error) {
	return nil, f.peersErr
}

func (f *facadeStub) IsInterfaceNil() bool {
	return f == nil
}

func TestValidatorRoutes_FacadeErrorShouldReturnBadRequest(t *testing.T) {
	t.Parallel()

	gin.SetMode(gin.TestMode)

	tests := []struct {
		name    string
		facade  *facadeStub
		handler gin.HandlerFunc
		errMsg  string
	}{
		{"statistics", &facadeStub{statisticsErr: errors.New("statistics failed")}, validator.Statistics, "statistics failed"},
		{"peers", &facadeStub{peersErr: errors.New("peers failed")}, validator.Peers, "peers failed"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			resp := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(resp)
			c.Request, _ = http.NewRequest(http.MethodGet, "/validator/"+tt.name, nil)
			c.Set("facade", tt.facade)

			tt.handler(c)

			assert.Equal(t, http.StatusBadRequest, resp.Code)
			assert.JSONEq(t, `{"data":null,"error":"`+tt.errMsg+`","code":"bad_request"}`, resp.Body.String())
		})
	}
}
