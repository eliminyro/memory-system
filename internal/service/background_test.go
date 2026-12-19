package service

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// With every worker busy and the queue full, extra tasks must be dropped and
// counted, not spawn goroutines or block the request that submitted them.
func TestBackground_FullQueueDropsAndCounts(t *testing.T) {
	s := &MemoryService{bg: newBackgroundRunner(1, 2)}
	release := make(chan struct{})
	started := make(chan struct{})
	var ran atomic.Int32
	block := func(context.Context) {
		ran.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
	}

	s.background(context.Background(), block)
	<-started // the single worker is now busy
	s.background(context.Background(), block)
	s.background(context.Background(), block) // queue (2) is full
	s.background(context.Background(), block)
	s.background(context.Background(), block)

	require.EqualValues(t, 2, s.DroppedBackgroundTasks())

	close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	require.NoError(t, s.Shutdown(ctx))
	require.EqualValues(t, 3, ran.Load(), "the running task and the two queued ones all finish")
}

// Shutdown must wait for queued work (flagging dependents is a correctness
// signal), and a task submitted afterwards must be dropped, not panic on a
// closed channel.
func TestBackground_ShutdownDrainsThenRefuses(t *testing.T) {
	s := &MemoryService{bg: newBackgroundRunner(2, 16)}
	var done atomic.Int32
	for i := 0; i < 8; i++ {
		s.background(context.Background(), func(context.Context) {
			time.Sleep(10 * time.Millisecond)
			done.Add(1)
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	require.NoError(t, s.Shutdown(ctx))
	require.EqualValues(t, 8, done.Load(), "all queued tasks finish before Shutdown returns")

	s.background(context.Background(), func(context.Context) { done.Add(1) })
	require.EqualValues(t, 1, s.DroppedBackgroundTasks())
	require.EqualValues(t, 8, done.Load())
}

// A task that never returns must not hold shutdown past its deadline.
func TestBackground_ShutdownHonoursDeadline(t *testing.T) {
	s := &MemoryService{bg: newBackgroundRunner(1, 1)}
	release := make(chan struct{})
	defer close(release)
	s.background(context.Background(), func(context.Context) { <-release })

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, s.Shutdown(ctx), context.DeadlineExceeded)
}

// A panicking task must not kill its worker: the next task still runs.
func TestBackground_PanicKeepsWorkerAlive(t *testing.T) {
	s := &MemoryService{bg: newBackgroundRunner(1, 4)}
	var ok atomic.Bool
	s.background(context.Background(), func(context.Context) { panic("boom") })
	s.background(context.Background(), func(context.Context) { ok.Store(true) })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	require.NoError(t, s.Shutdown(ctx))
	require.True(t, ok.Load())
}
