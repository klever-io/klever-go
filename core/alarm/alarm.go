package alarm

import (
	"context"
	"time"
)

type eventType int

const (
	add eventType = iota
	cancel
	reset
)

const timeoutNoAlarm = time.Second * 100000
const toleranceExpiry = time.Millisecond * 10

type alarmEvent struct {
	alarmID string
	event   eventType
	alarm   *alarmItem
}

type alarmItem struct {
	initialDuration   time.Duration
	remainingDuration time.Duration
	callback          func(string)
}

type alarmScheduler struct {
	cancelFunc context.CancelFunc
	// closed ends the wait of a caller once the process loop has stopped or is about to
	closed <-chan struct{}
	// scheduledAlarms is only used by the process loop. A caller must not read it to decide what to
	// send: an alarm that was just added may not be in it yet
	scheduledAlarms map[string]*alarmItem
	event           chan alarmEvent
}

// NewAlarmScheduler creates a new alarm scheduler instance and starts it's process loop
func NewAlarmScheduler() *alarmScheduler {
	ctx, cancelFunc := context.WithCancel(context.Background())
	as := &alarmScheduler{
		cancelFunc:      cancelFunc,
		closed:          ctx.Done(),
		scheduledAlarms: make(map[string]*alarmItem),
		event:           make(chan alarmEvent),
	}

	go as.startProcessLoop(ctx)

	return as
}

// Add adds a new alarm to the alarm scheduler
func (as *alarmScheduler) Add(callback func(alarmID string), duration time.Duration, alarmID string) {
	alarm := &alarmItem{
		initialDuration:   duration,
		remainingDuration: duration,
		callback:          callback,
	}

	as.send(alarmEvent{
		alarmID: alarmID,
		alarm:   alarm,
		event:   add,
	})
}

// Cancel cancels a scheduled alarm. It does nothing if the alarm is not scheduled
func (as *alarmScheduler) Cancel(alarmID string) {
	as.send(alarmEvent{
		alarmID: alarmID,
		event:   cancel,
	})
}

// send hands an event to the process loop, which handles the events in order. After Close it returns
// without waiting for the loop
func (as *alarmScheduler) send(evt alarmEvent) {
	select {
	case as.event <- evt:
	case <-as.closed:
	}
}

func (as *alarmScheduler) startProcessLoop(ctx context.Context) {
	waitTime := timeoutNoAlarm
	var startTime time.Time

	for {
		startTime = time.Now()

		select {
		case <-ctx.Done():
			return
		case evt := <-as.event:
			elapsedTime := time.Since(startTime)
			waitTime = as.handleEvent(evt, elapsedTime)

		case <-time.After(waitTime):
			waitTime = as.updateAlarms(waitTime)
		}
	}
}

func (as *alarmScheduler) handleEvent(evt alarmEvent, elapsedSinceLastUpdate time.Duration) time.Duration {
	var waitTime time.Duration
	switch evt.event {
	case add:
		waitTime = as.handleAdd(elapsedSinceLastUpdate, evt.alarm, evt.alarmID)
	case cancel:
		waitTime = as.handleCancel(elapsedSinceLastUpdate, evt.alarmID)
	case reset:
		waitTime = as.handleReset(elapsedSinceLastUpdate, evt.alarmID)
	default:
		waitTime = as.updateAlarms(elapsedSinceLastUpdate)
	}

	return waitTime
}

func (as *alarmScheduler) handleAdd(
	elapsedSinceLastUpdate time.Duration,
	alarm *alarmItem,
	alarmID string,
) time.Duration {
	waitTime := as.updateAlarms(elapsedSinceLastUpdate)

	as.scheduledAlarms[alarmID] = alarm

	if waitTime > alarm.remainingDuration {
		waitTime = alarm.remainingDuration
	}

	return waitTime
}

func (as *alarmScheduler) handleCancel(elapsedSinceLastUpdate time.Duration, alarmID string) time.Duration {
	delete(as.scheduledAlarms, alarmID)

	return as.updateAlarms(elapsedSinceLastUpdate)
}

// handleReset starts the alarm again with its initial duration, if it is still scheduled
func (as *alarmScheduler) handleReset(elapsedSinceLastUpdate time.Duration, alarmID string) time.Duration {
	alarm, ok := as.scheduledAlarms[alarmID]
	if !ok {
		return as.updateAlarms(elapsedSinceLastUpdate)
	}

	// taken out first, so that the time elapsed before the reset doesn't count for this alarm
	delete(as.scheduledAlarms, alarmID)
	alarm.remainingDuration = alarm.initialDuration

	return as.handleAdd(elapsedSinceLastUpdate, alarm, alarmID)
}

// updateAlarms updates the remaining duration for all alarms and returns the remaining minimum duration
func (as *alarmScheduler) updateAlarms(elapsed time.Duration) time.Duration {
	minDuration := timeoutNoAlarm

	for alarmID, alarm := range as.scheduledAlarms {
		if alarm.remainingDuration <= elapsed+toleranceExpiry {
			go alarm.callback(alarmID)
			delete(as.scheduledAlarms, alarmID)
		} else {
			alarm.remainingDuration -= elapsed
			if minDuration > alarm.remainingDuration {
				minDuration = alarm.remainingDuration
			}
		}
	}

	return minDuration
}

// Close closes the alarm scheduler stopping the process loop
func (as *alarmScheduler) Close() {
	as.cancelFunc()
}

// Reset starts the alarm with the given id again with its initial duration. It does nothing if the
// alarm is not scheduled
func (as *alarmScheduler) Reset(alarmID string) {
	as.send(alarmEvent{
		alarmID: alarmID,
		event:   reset,
	})
}

// IsInterfaceNil returns true if interface is nil
func (as *alarmScheduler) IsInterfaceNil() bool {
	return as == nil
}
