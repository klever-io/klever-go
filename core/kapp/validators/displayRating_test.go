package validators

import (
	"testing"

	logger "github.com/klever-io/klever-go-logger"
	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/data/state"
	"github.com/stretchr/testify/require"
)

// DisplayRating runs on every committed block, so it must not load the validators for a log line
// that is not written. It changes the package's log level, so it cannot run in parallel.
func TestValidatorsKApp_DisplayRatingLoadsNothingUnlessTraceIsOn(t *testing.T) {
	v := setupValidatorsKApp(t)
	loads := 0
	require.NoError(t, v.SetAccountsCacher(&mock.AccountsCacherStub{
		LoadKAppCalled: func([]byte) (state.KAppAccountHandler, error) {
			loads++
			return nil, common.ErrNilTrie
		},
	}))

	previous := log.GetLevel()
	defer log.SetLevel(previous)

	log.SetLevel(logger.LogDebug)
	v.DisplayRating(getValidators(3))
	require.Zero(t, loads)

	log.SetLevel(logger.LogTrace)
	v.DisplayRating(getValidators(3))
	require.Equal(t, 1, loads)
}
