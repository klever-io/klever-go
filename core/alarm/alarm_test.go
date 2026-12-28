package alarm_test

import (
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/alarm"
	"github.com/klever-io/klever-go/tools/atomic"
	"github.com/stretchr/testify/require"
)

const testAlarm = "alarm1"

// The tests that wait for an alarm run in a synctest bubble. Its clock moves only when every goroutine
// is waiting, so a busy machine can't make an alarm fire too early or too late.

func TestNewAlarmScheduler(t *testing.T) {
	t.Parallel()

	alarmScheduler := alarm.NewAlarmScheduler()
	require.NotNil(t, alarmScheduler)
}

func TestAlarmScheduler_Add(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var calledString atomic.String
		var nbCalls atomic.Counter

		cb := func(alarmID string) {
			calledString.Set(alarmID)
			nbCalls.Increment()
		}

		alarmID := testAlarm
		alarmExpiry := time.Millisecond * 50
		alarmScheduler := alarm.NewAlarmScheduler()
		defer alarmScheduler.Close()

		alarmScheduler.Add(cb, alarmExpiry, alarmID)
		time.Sleep(alarmExpiry * 3)

		require.Equal(t, alarmID, calledString.Get())
		require.Equal(t, int64(1), nbCalls.Get())
	})
}

func TestAlarmScheduler_AddMultipleAlarmsExpireCorrectOrder(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var calledString atomic.String
		var nbCalls atomic.Counter

		cb := func(alarmID string) {
			str := calledString.Get()
			calledString.Set(str + alarmID)
			nbCalls.Increment()
		}

		alarmScheduler := alarm.NewAlarmScheduler()
		defer alarmScheduler.Close()

		nbAlarms := 10
		deltaAlarmExpiry := time.Millisecond * 50
		alarmIDs := make([]string, nbAlarms)
		expectedStr := ""

		for i := 0; i < nbAlarms; i++ {
			alarmIDs[i] = "alarm" + strconv.Itoa(i)
			alarmScheduler.Add(cb, deltaAlarmExpiry*time.Duration(i+1), alarmIDs[i])
			expectedStr += alarmIDs[i]
		}

		time.Sleep(deltaAlarmExpiry * time.Duration(nbAlarms+2))

		require.Equal(t, expectedStr, calledString.Get())
		require.Equal(t, int64(nbAlarms), nbCalls.Get())
	})
}

func TestAlarmScheduler_CancelBeforeExpiry(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var calledString atomic.String
		var nbCalls atomic.Counter

		cb := func(alarmID string) {
			calledString.Set(alarmID)
			nbCalls.Increment()
		}

		alarmID := testAlarm
		alarmExpiry := time.Millisecond * 50
		alarmScheduler := alarm.NewAlarmScheduler()
		defer alarmScheduler.Close()

		alarmScheduler.Add(cb, alarmExpiry, alarmID)
		time.Sleep(alarmExpiry / 2)
		alarmScheduler.Cancel(alarmID)
		time.Sleep(alarmExpiry * 3)

		require.Equal(t, "", calledString.Get())
		require.Equal(t, int64(0), nbCalls.Get())
	})
}

func TestAlarmScheduler_CancelTwice(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var calledString atomic.String
		var nbCalls atomic.Counter

		cb := func(alarmID string) {
			calledString.Set(alarmID)
			nbCalls.Increment()
		}

		alarmID := testAlarm
		alarmExpiry := time.Millisecond * 50
		alarmScheduler := alarm.NewAlarmScheduler()
		defer alarmScheduler.Close()

		alarmScheduler.Add(cb, alarmExpiry, alarmID)
		time.Sleep(alarmExpiry / 2)
		alarmScheduler.Cancel(alarmID)
		alarmScheduler.Cancel(alarmID)
		time.Sleep(alarmExpiry * 3)

		require.Equal(t, "", calledString.Get())
		require.Equal(t, int64(0), nbCalls.Get())
	})
}

func TestAlarmScheduler_CancelAfterCanceledFinished(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var calledString atomic.String
		var nbCalls atomic.Counter

		cb := func(alarmID string) {
			calledString.Set(alarmID)
			nbCalls.Increment()
		}

		alarmID := testAlarm
		alarmExpiry := time.Millisecond * 50
		alarmScheduler := alarm.NewAlarmScheduler()
		defer alarmScheduler.Close()

		alarmScheduler.Add(cb, alarmExpiry, alarmID)
		time.Sleep(alarmExpiry / 3)
		alarmScheduler.Cancel(alarmID)
		time.Sleep(alarmExpiry / 3)
		alarmScheduler.Cancel(alarmID)
		time.Sleep(alarmExpiry * 3)

		require.Equal(t, "", calledString.Get())
		require.Equal(t, int64(0), nbCalls.Get())
	})
}

func TestAlarmScheduler_CancelAfterAddImmediately(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var calledString atomic.String
		var nbCalls atomic.Counter

		cb := func(alarmID string) {
			calledString.Set(alarmID)
			nbCalls.Increment()
		}

		alarmID := testAlarm
		alarmExpiry := time.Millisecond * 50
		alarmScheduler := alarm.NewAlarmScheduler()
		defer alarmScheduler.Close()

		alarmScheduler.Add(cb, alarmExpiry, alarmID)
		alarmScheduler.Cancel(alarmID)
		time.Sleep(alarmExpiry * 3)

		require.Equal(t, "", calledString.Get())
		require.Equal(t, int64(0), nbCalls.Get())
	})
}

func TestAlarmScheduler_CancelAlarmFromMultipleScheduled(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var calledString atomic.String
		var nbCalls atomic.Counter

		cb := func(alarmID string) {
			str := calledString.Get()
			calledString.Set(str + alarmID)
			nbCalls.Increment()
		}

		alarmScheduler := alarm.NewAlarmScheduler()
		defer alarmScheduler.Close()

		nbAlarms := 10
		canceledAlarmIndex := 5
		deltaAlarmExpiry := time.Millisecond * 50
		alarmIDs := make([]string, nbAlarms)
		expectedStr := ""

		for i := 0; i < nbAlarms; i++ {
			alarmIDs[i] = "alarm" + strconv.Itoa(i)
			alarmScheduler.Add(cb, deltaAlarmExpiry*time.Duration(i+1), alarmIDs[i])
			if i != canceledAlarmIndex {
				expectedStr += alarmIDs[i]
			}
		}

		time.Sleep(deltaAlarmExpiry)
		alarmScheduler.Cancel(alarmIDs[canceledAlarmIndex])
		time.Sleep(deltaAlarmExpiry * time.Duration(nbAlarms+1))

		require.Equal(t, expectedStr, calledString.Get())
		require.Equal(t, int64(nbAlarms-1), nbCalls.Get())
	})
}

func TestAlarmScheduler_Close(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var calledString atomic.String
		var nbCalls atomic.Counter

		cb := func(alarmID string) {
			str := calledString.Get()
			calledString.Set(str + alarmID)
			nbCalls.Increment()
		}

		alarmScheduler := alarm.NewAlarmScheduler()

		nbAlarms := 10
		deltaAlarmExpiry := time.Millisecond * 50
		alarmIDs := make([]string, nbAlarms)
		expectedStr := ""

		for i := 0; i < nbAlarms; i++ {
			alarmIDs[i] = "alarm" + strconv.Itoa(i)
			alarmScheduler.Add(cb, deltaAlarmExpiry*time.Duration(i+1), alarmIDs[i])
			expectedStr += alarmIDs[i]
		}

		time.Sleep(deltaAlarmExpiry / 2)
		alarmScheduler.Close()
		time.Sleep(deltaAlarmExpiry * time.Duration(nbAlarms))

		require.Equal(t, "", calledString.Get())
		require.Equal(t, int64(0), nbCalls.Get())
	})
}

func TestAlarmScheduler_Reset(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var calledString atomic.String
		var nbCalls atomic.Counter

		cb := func(alarmID string) {
			calledString.Set(alarmID)
			nbCalls.Increment()
		}

		numResets := 5
		alarmID := testAlarm
		alarmExpiry := time.Millisecond * 50
		alarmScheduler := alarm.NewAlarmScheduler()
		defer alarmScheduler.Close()

		alarmScheduler.Add(cb, alarmExpiry, alarmID)
		for i := 0; i < numResets; i++ {
			time.Sleep(alarmExpiry / 2)
			alarmScheduler.Reset(alarmID)
		}
		alarmScheduler.Cancel(alarmID)

		require.Equal(t, "", calledString.Get())
		require.Equal(t, int64(0), nbCalls.Get())
	})
}

func TestAlarmScheduler_CancelRightAfterAddIsNeverLost(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var nbCalls atomic.Counter
		cb := func(_ string) {
			nbCalls.Increment()
		}

		alarmExpiry := time.Second
		alarmScheduler := alarm.NewAlarmScheduler()
		defer alarmScheduler.Close()

		for i := 0; i < 5000; i++ {
			alarmID := strconv.Itoa(i)
			alarmScheduler.Add(cb, alarmExpiry, alarmID)
			alarmScheduler.Cancel(alarmID)
		}
		time.Sleep(alarmExpiry * 3 / 2)

		require.Equal(t, int64(0), nbCalls.Get())
	})
}

func TestAlarmScheduler_CancelDuringResetIsNeverLost(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var nbCalls atomic.Counter
		cb := func(_ string) {
			nbCalls.Increment()
		}

		alarmExpiry := time.Second
		alarmScheduler := alarm.NewAlarmScheduler()
		defer alarmScheduler.Close()

		for i := 0; i < 5000; i++ {
			alarmID := strconv.Itoa(i)
			alarmScheduler.Add(cb, alarmExpiry, alarmID)

			// the cancel waits for the goroutine to start, so that it often lands during the reset
			resetStarted := make(chan struct{})
			resetDone := make(chan struct{})
			go func() {
				defer close(resetDone)
				close(resetStarted)
				alarmScheduler.Reset(alarmID)
			}()
			<-resetStarted
			alarmScheduler.Cancel(alarmID)
			<-resetDone
		}
		time.Sleep(alarmExpiry * 3 / 2)

		require.Equal(t, int64(0), nbCalls.Get())
	})
}

func TestAlarmScheduler_ExpiryTimeAfterCancelOrReset(t *testing.T) {
	t.Parallel()

	const otherAlarm = "alarm2"
	alarmExpiry := time.Second
	callTime := alarmExpiry / 4

	tests := map[string]struct {
		call     func(alarmScheduler core.TimersScheduler)
		expected time.Duration
	}{
		"reset starts the full duration again": {
			call:     func(as core.TimersScheduler) { as.Reset(testAlarm) },
			expected: callTime + alarmExpiry,
		},
		"reset after another request starts the full duration again": {
			call: func(as core.TimersScheduler) {
				as.Cancel(otherAlarm)
				as.Reset(testAlarm)
			},
			expected: callTime + alarmExpiry,
		},
		"reset of another alarm changes nothing": {
			call:     func(as core.TimersScheduler) { as.Reset(otherAlarm) },
			expected: alarmExpiry,
		},
		"cancel of another alarm changes nothing": {
			call:     func(as core.TimersScheduler) { as.Cancel(otherAlarm) },
			expected: alarmExpiry,
		},
		"reset of an unknown alarm changes nothing": {
			call:     func(as core.TimersScheduler) { as.Reset("unknown") },
			expected: alarmExpiry,
		},
		"cancel of an unknown alarm changes nothing": {
			call:     func(as core.TimersScheduler) { as.Cancel("unknown") },
			expected: alarmExpiry,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				alarmScheduler := alarm.NewAlarmScheduler()
				defer alarmScheduler.Close()

				startTime := time.Now()
				expired := make(chan time.Duration, 2)
				alarmScheduler.Add(func(_ string) { expired <- time.Since(startTime) }, alarmExpiry, testAlarm)
				alarmScheduler.Add(func(_ string) {}, alarmExpiry*3, otherAlarm)
				time.Sleep(callTime)
				tt.call(alarmScheduler)
				time.Sleep(alarmExpiry * 5)

				require.Len(t, expired, 1, "the alarm must fire exactly once")
				require.Equal(t, tt.expected, <-expired)
			})
		})
	}
}

func TestAlarmScheduler_CallsAfterCloseReturn(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		alarmScheduler := alarm.NewAlarmScheduler()
		alarmScheduler.Close()

		done := make(chan struct{})
		go func() {
			defer close(done)
			// more than one of each: the loop may still take one event while it stops
			for i := 0; i < 10; i++ {
				alarmScheduler.Add(func(_ string) {}, time.Hour, testAlarm)
				alarmScheduler.Reset(testAlarm)
				alarmScheduler.Cancel(testAlarm)
			}
		}()

		select {
		case <-done:
		case <-time.After(time.Second * 10):
			require.Fail(t, "a call after Close is blocked")
		}
	})
}
