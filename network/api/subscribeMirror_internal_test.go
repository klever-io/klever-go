package api

import (
	"context"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/klever-io/klever-go/indexer"
	"github.com/klever-io/klever-go/network/api/mock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRegisterRoutes_WSConnectionLogsReachesTheHub pins that the facade's WSConnectionLogs
// value becomes the hub's MirrorLogs: the hub is the installed indexer checker, and it only
// reports MirrorsLogs when it has a mirror URL and the flag was carried through.
func TestRegisterRoutes_WSConnectionLogsReachesTheHub(t *testing.T) {
	originalChecker := indexer.GetLogsSubscriberChecker()
	originalQueue := indexer.UseEventQueue
	t.Cleanup(func() {
		indexer.SetLogsSubscriberChecker(originalChecker)
		indexer.UseEventQueue = originalQueue
	})

	for _, tc := range []struct {
		name string
		logs bool
	}{{"flag on", true}, {"flag off", false}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			facade := &mock.Facade{WSConnectionURLValue: "http://mirror.example", WSConnectionLogsValue: tc.logs}
			RegisterRoutes(ctx, gin.New(), subscribeRoutesConfig(true, false), facade)

			checker := indexer.GetLogsSubscriberChecker()
			require.NotNil(t, checker)
			assert.Equal(t, tc.logs, checker.MirrorsLogs())

			// The hub's goroutine closes the gate (deleteAll) as it shuts down; wait for
			// that so it cannot touch the global after this test returns.
			cancel()
			require.Eventually(t, func() bool {
				return !indexer.GetLogsSubscriberChecker().HasLogsSubscriberOrMirror() &&
					indexer.GetLogsSubscriberChecker() != checker
			}, 2*time.Second, time.Millisecond)
		})
	}
}
