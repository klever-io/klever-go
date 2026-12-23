package block

import (
	"errors"
	"fmt"
	"testing"

	logger "github.com/klever-io/klever-go-logger"
	"github.com/klever-io/klever-go/core/process"
	"github.com/stretchr/testify/require"
)

func TestRevertLogLevel(t *testing.T) {
	t.Parallel()

	require.Equal(t, logger.LogWarning, revertLogLevel(process.ErrTimeIsOut))
	require.Equal(t, logger.LogWarning, revertLogLevel(fmt.Errorf("wrapped: %w", process.ErrTimeIsOut)))
	require.Equal(t, logger.LogError, revertLogLevel(errors.New("invalid block")))
}
