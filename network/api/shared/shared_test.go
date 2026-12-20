package shared_test

import (
	stdErrors "errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/klever-io/klever-go/network/api/shared"
	"github.com/stretchr/testify/assert"
)

func TestValidationErrorMessage(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "validation error: boom", shared.ValidationErrorMessage(stdErrors.New("boom")))
}

func TestRespondWithRequestError(t *testing.T) {
	t.Parallel()

	gin.SetMode(gin.TestMode)
	resp := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(resp)

	shared.RespondWithRequestError(c, stdErrors.New("boom"))

	assert.Equal(t, http.StatusBadRequest, resp.Code)
	assert.JSONEq(t, `{"data":null,"error":"validation error: boom","code":"bad_request"}`, resp.Body.String())
}
