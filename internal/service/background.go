package service

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eliminyro/memory-system/internal/panicguard"
)

const (
	bgWorkers     = 4
	bgQueueSize   = 256
	bgTaskTimeout = 5 * time.Second
)

// backgroundRunner is a fixed worker pool behind a bounded queue for best-effort
// request side effects. A full queue drops and counts the task, never growing.
type backgroundRunner struct {
	mu      sync.RWMutex // guards closed against a send racing close(ch)
	closed  bool
	ch      chan func()
	wg      sync.WaitGroup
	dropped atomic.Int64
	workers int
	started bool // workers start on the first submit, so idle services own no goroutines
}

func newBackgroundRunner(workers, queue int) *backgroundRunner {
	return &backgroundRunner{ch: make(chan func(), queue), workers: workers}
}

// startLocked launches the workers; the caller holds mu (write).
func (b *backgroundRunner) startLocked() {
	b.started = true
	b.wg.Add(b.workers)
	for i := 0; i < b.workers; i++ {
		go func() {
			defer b.wg.Done()
			for f := range b.ch {
				b.run(f)
			}
		}()
	}
}

func (b *backgroundRunner) run(f func()) {
	defer panicguard.Recover(nil, "background task")
	f()
}

// submit queues f; false (and a counted drop) when the queue is full or stopped.
func (b *backgroundRunner) submit(f func()) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.closed {
		if !b.started {
			b.startLocked()
		}
		select {
		case b.ch <- f:
			return true
		default:
		}
	}
	if n := b.dropped.Add(1); n == 1 || n%100 == 0 {
		slog.Default().Warn("background queue full or stopped: dropping best-effort task", "dropped_total", n)
	}
	return false
}

// stop refuses new tasks, lets queued ones finish, and waits for the workers or
// ctx, whichever comes first.
func (b *backgroundRunner) stop(ctx context.Context) error {
	b.mu.Lock()
	if !b.closed {
		b.closed = true
		close(b.ch)
	}
	b.mu.Unlock()
	done := make(chan struct{})
	go func() {
		b.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// background runs fn off the request path on a detached, deadline-bounded
// context; a service built without NewMemoryService runs it inline.
func (s *MemoryService) background(ctx context.Context, fn func(ctx context.Context)) {
	detached := context.WithoutCancel(ctx)
	task := func() {
		c, cancel := context.WithTimeout(detached, bgTaskTimeout)
		defer cancel()
		fn(c)
	}
	if s.bg == nil {
		defer panicguard.Recover(nil, "background task")
		task()
		return
	}
	s.bg.submit(task)
}

// DroppedBackgroundTasks counts best-effort tasks dropped on a full or stopped queue.
func (s *MemoryService) DroppedBackgroundTasks() int64 {
	if s.bg == nil {
		return 0
	}
	return s.bg.dropped.Load()
}

// Shutdown drains queued background tasks until ctx ends. Call it after the HTTP
// server has stopped.
func (s *MemoryService) Shutdown(ctx context.Context) error {
	if s.bg == nil {
		return nil
	}
	return s.bg.stop(ctx)
}
