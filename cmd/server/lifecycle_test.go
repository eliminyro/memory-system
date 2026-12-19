package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// The pool must close last and the config listener only after HTTP and the
// workers are done; a failing step must not skip the ones after it.
func TestRunShutdown_OrderedAndContinuesPastFailure(t *testing.T) {
	var order []string
	step := func(name string, err error) shutdownStep {
		return shutdownStep{name, func(context.Context) error { order = append(order, name); return err }}
	}
	runShutdown(context.Background(), quietLogger(), []shutdownStep{
		step("http", nil),
		step("workers", errors.New("worker did not stop")),
		step("listener", nil),
		step("database", nil),
	})
	require.Equal(t, []string{"http", "workers", "listener", "database"}, order)
}

// A worker that never exits must not hold shutdown past the shared deadline.
func TestWaitAll_HonoursDeadlineAndReportsFirstError(t *testing.T) {
	never := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	closed := make(chan struct{})
	close(closed)

	err := waitAll(ctx, waitChan(closed), waitChan(never), waitChan(never))
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

// A MEMORY_RESET boot must not seed admin emails: seeding would hand the admin
// role straight back and leave bootstrap un-armed.
func TestAdminSeedEmails_ResetSeedsNone(t *testing.T) {
	emails := []string{"a@example.com"}
	require.Empty(t, adminSeedEmails(true, emails))
	require.Equal(t, emails, adminSeedEmails(false, emails))
}

// A zero or negative interval would make the timer fire in a tight loop.
func TestHoursInterval_NonPositiveFallsBackToDay(t *testing.T) {
	require.Equal(t, 24*time.Hour, hoursInterval(func() int { return 0 })())
	require.Equal(t, 24*time.Hour, hoursInterval(func() int { return -3 })())
	require.Equal(t, 6*time.Hour, hoursInterval(func() int { return 6 })())
}

// One panicking sweep must not end the loop, and a changed interval must apply
// before the old (hour-long) wait runs out.
func TestDeadKeySweepLoop_SurvivesPanicAndFollowsInterval(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var calls atomic.Int32
	var ns atomic.Int64
	ns.Store(int64(time.Hour))
	changed := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		deadKeySweepLoop(ctx, quietLogger(), func(context.Context) (int64, error) {
			if calls.Add(1) == 1 {
				panic("boom")
			}
			return 0, nil
		}, func() time.Duration { return time.Duration(ns.Load()) }, changed)
	}()

	require.Eventually(t, func() bool { return calls.Load() == 1 }, time.Second, time.Millisecond)
	ns.Store(int64(20 * time.Millisecond))
	changed <- struct{}{}
	require.Eventually(t, func() bool { return calls.Load() >= 3 }, 2*time.Second, 5*time.Millisecond,
		"loop must keep sweeping after the panic, on the new interval")

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("loop did not stop on cancel")
	}
}

// The pool closes only after the import worker's requeue finished, even when the
// overall deadline is already spent; a capped HTTP step must not eat that budget.
func TestShutdown_WorkerGetsOwnBudgetBeforePoolCloses(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	var requeued, closedAfterRequeue atomic.Bool
	runShutdown(ctx, quietLogger(), []shutdownStep{
		{"http", capped(10*time.Millisecond, func(c context.Context) error { <-c.Done(); return c.Err() })},
		{"overall deadline passes", func(c context.Context) error { <-c.Done(); return c.Err() }},
		{"import worker", ownBudget(time.Second, func(c context.Context) error {
			select {
			case <-time.After(60 * time.Millisecond):
				requeued.Store(true)
				return nil
			case <-c.Done():
				return c.Err()
			}
		})},
		{"database", func(context.Context) error { closedAfterRequeue.Store(requeued.Load()); return nil }},
	})
	require.True(t, closedAfterRequeue.Load(), "pool closed before the worker finished its requeue")
}

// The HTTP drain is capped by its own sub-deadline, leaving the total for later steps.
func TestCapped_UsesSubDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	start := time.Now()
	err := capped(30*time.Millisecond, func(c context.Context) error { <-c.Done(); return c.Err() })(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(start), time.Second)
}
