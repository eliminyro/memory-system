package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/eliminyro/memory-system/internal/panicguard"
	"github.com/eliminyro/memory-system/internal/periodic"
)

// shutdownStep is one stage of the ordered shutdown. run must honour ctx.
type shutdownStep struct {
	name string
	run  func(ctx context.Context) error
}

// runShutdown runs the steps in order under one shared deadline. A failing step
// is logged and the later ones still run, so a stuck worker cannot keep the
// database pool open or the process alive.
func runShutdown(ctx context.Context, logger *slog.Logger, steps []shutdownStep) {
	for _, st := range steps {
		if err := st.run(ctx); err != nil {
			logger.Warn("shutdown step failed", "step", st.name, "error", err)
		}
	}
}

// capped limits a step to d (or the parent's earlier deadline).
func capped(d time.Duration, run func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		c, cancel := context.WithTimeout(ctx, d)
		defer cancel()
		return run(c)
	}
}

// ownBudget gives a step its own d budget even when the overall deadline has
// passed, for work that must finish before the next step (the worker's requeue
// before the pool closes).
func ownBudget(d time.Duration, run func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), d)
		defer cancel()
		return run(c)
	}
}

// waitAll runs each waiter in turn and returns the first error.
func waitAll(ctx context.Context, waiters ...func(context.Context) error) error {
	var first error
	for _, w := range waiters {
		if err := w(ctx); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// waitChan adapts a done channel to a waiter.
func waitChan(done <-chan struct{}) func(context.Context) error {
	return func(ctx context.Context) error {
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// adminSeedEmails returns the emails to seed as admins at boot. A MEMORY_RESET
// boot seeds none, so the reset leaves no admin and bootstrap stays armed.
func adminSeedEmails(reset bool, emails []string) []string {
	if reset {
		return nil
	}
	return emails
}

// deadKeySweepLoop purges dead API keys now and then every interval(); a change
// signal re-reads the interval and restarts the wait if it differs. A panic in
// one sweep is logged and the loop continues.
func deadKeySweepLoop(ctx context.Context, logger *slog.Logger, purge func(context.Context) (int64, error), interval func() time.Duration, changed <-chan struct{}) {
	periodic.Run(ctx, interval, changed, func() {
		defer panicguard.Recover(logger, "dead-key sweep")
		if n, err := purge(ctx); err != nil {
			if ctx.Err() == nil {
				logger.Warn("dead-key sweep failed", "error", err)
			}
		} else if n > 0 {
			logger.Info("dead-key sweep purged keys", "count", n)
		}
	})
}

// hoursInterval turns the live cleanup_interval_hours into a duration, with 24h
// for a non-positive value.
func hoursInterval(hours func() int) func() time.Duration {
	return func() time.Duration {
		d := time.Duration(hours()) * time.Hour
		if d <= 0 {
			d = 24 * time.Hour
		}
		return d
	}
}
