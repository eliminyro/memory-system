package periodic

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A changed interval must replace the wait in progress: with an hour-long wait
// running, shrinking it to 20ms and signalling has to produce a run quickly.
func TestRun_IntervalChangeAppliesAtOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var ns atomic.Int64
	ns.Store(int64(time.Hour))
	var runs atomic.Int32
	changed := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(ctx, func() time.Duration { return time.Duration(ns.Load()) }, changed, func() { runs.Add(1) })
	}()

	require.Eventually(t, func() bool { return runs.Load() == 1 }, time.Second, time.Millisecond, "first run is immediate")
	ns.Store(int64(20 * time.Millisecond))
	changed <- struct{}{}
	require.Eventually(t, func() bool { return runs.Load() >= 3 }, 2*time.Second, 5*time.Millisecond,
		"runs must continue on the new 20ms interval")

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not return after ctx cancel")
	}
}

// A signal that leaves the interval unchanged must not restart the wait, or a
// config write to an unrelated field would postpone every scheduled run.
func TestRun_UnchangedIntervalKeepsTimer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var runs atomic.Int32
	changed := make(chan struct{}, 1)
	go Run(ctx, func() time.Duration { return 80 * time.Millisecond }, changed, func() { runs.Add(1) })

	require.Eventually(t, func() bool { return runs.Load() == 1 }, time.Second, time.Millisecond)
	for i := 0; i < 6; i++ {
		time.Sleep(20 * time.Millisecond)
		select {
		case changed <- struct{}{}:
		default:
		}
	}
	require.Eventually(t, func() bool { return runs.Load() >= 2 }, time.Second, 5*time.Millisecond,
		"repeated no-op signals must not starve the timer")
}
