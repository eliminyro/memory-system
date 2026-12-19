package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	apperr "github.com/eliminyro/memory-system/internal/errors"
	"github.com/eliminyro/memory-system/internal/models"
)

func (q *fakeQueue) snapshot() (finishes []finishCall, requeues []uuid.UUID, heartbeats int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]finishCall(nil), q.finishes...), append([]uuid.UUID(nil), q.requeues...), q.heartbeats
}

// A shutdown during an import must hand the job back to the queue. Before, the
// aborted import was written as failed (or left running), so every deploy lost
// in-flight imports.
func TestImportWorker_ShutdownMidImportRequeues(t *testing.T) {
	q := &fakeQueue{}
	job := newTestJob(buildZip(t, map[string]string{"a.md": "x"}))
	q.pending = []*models.ImportJob{job}

	started := make(chan struct{})
	imp := func(ctx context.Context, _ uuid.UUID, _ DocSource) (ImportResult, error) {
		close(started)
		<-ctx.Done()
		return ImportResult{}, ctx.Err()
	}
	w := NewImportWorker(q, imp, 1, time.Hour, nil)
	ctx, cancel := context.WithCancel(context.Background())
	w.Start(ctx)

	<-started
	cancel()
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer waitCancel()
	require.NoError(t, w.Wait(waitCtx), "Wait must return once the in-flight job is handed back")

	finishes, requeues, _ := q.snapshot()
	require.Empty(t, finishes, "an interrupted job must not get a terminal status")
	require.Equal(t, []uuid.UUID{job.ID}, requeues)
}

// An idle worker must pick up a newly queued job on Wake, not on the next poll.
// The poll here is an hour, so only the wake path can make this pass.
func TestImportWorker_WakeStartsIdleWorker(t *testing.T) {
	q := &fakeQueue{}
	imp := func(context.Context, uuid.UUID, DocSource) (ImportResult, error) {
		return ImportResult{Imported: 1}, nil
	}
	w := NewImportWorker(q, imp, 1, time.Hour, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)

	q.mu.Lock()
	q.pending = []*models.ImportJob{newTestJob(buildZip(t, map[string]string{"a.md": "x"}))}
	q.mu.Unlock()
	w.Wake()

	require.Eventually(t, func() bool {
		f, _, _ := q.snapshot()
		return len(f) == 1 && f[0].status == models.ImportJobStatusSucceeded
	}, 2*time.Second, 5*time.Millisecond)
}

// A running job must keep beating so the stale sweep never fails a live import,
// however long it runs.
func TestImportWorker_HeartbeatWhileRunning(t *testing.T) {
	q := &fakeQueue{}
	imp := func(context.Context, uuid.UUID, DocSource) (ImportResult, error) {
		time.Sleep(120 * time.Millisecond)
		return ImportResult{Imported: 1}, nil
	}
	w := NewImportWorker(q, imp, 1, time.Hour, nil)
	w.heartbeat = 10 * time.Millisecond

	w.process(context.Background(), newTestJob(buildZip(t, map[string]string{"a.md": "x"})))

	_, _, beats := q.snapshot()
	require.GreaterOrEqual(t, beats, 3)
	time.Sleep(50 * time.Millisecond)
	_, _, after := q.snapshot()
	require.Equal(t, beats, after, "heartbeat must stop once the job is done")
}

// A heartbeat that reports the job is no longer running (swept as failed) must
// cancel the import run, and the worker then writes nothing for the job.
func TestImportWorker_HeartbeatLossCancelsRun(t *testing.T) {
	q := &fakeQueue{heartbeatErr: fmt.Errorf("%w: gone", apperr.ErrNotFound)}
	imp := func(ctx context.Context, _ uuid.UUID, _ DocSource) (ImportResult, error) {
		select {
		case <-ctx.Done():
			return ImportResult{}, ctx.Err()
		case <-time.After(5 * time.Second):
			return ImportResult{Imported: 1}, nil
		}
	}
	w := NewImportWorker(q, imp, 1, time.Hour, nil)
	w.heartbeat = 10 * time.Millisecond

	start := time.Now()
	w.process(context.Background(), newTestJob(buildZip(t, map[string]string{"a.md": "x"})))
	require.Less(t, time.Since(start), 2*time.Second, "the run must be cancelled, not left to finish")

	finishes, requeues, beats := q.snapshot()
	require.Empty(t, finishes)
	require.Empty(t, requeues, "a swept job is not requeued")
	require.Equal(t, 1, beats)
}

// An import that returned without error is done even if shutdown cancelled ctx
// just after: requeueing it would re-import every document for nothing.
func TestImportWorker_FinishedRunIsFinishedDespiteCancel(t *testing.T) {
	q := &fakeQueue{}
	ctx, cancel := context.WithCancel(context.Background())
	imp := func(context.Context, uuid.UUID, DocSource) (ImportResult, error) {
		cancel()
		return ImportResult{Imported: 1}, nil
	}
	w := NewImportWorker(q, imp, 1, time.Hour, nil)

	w.process(ctx, newTestJob(buildZip(t, map[string]string{"a.md": "x"})))

	finishes, requeues, _ := q.snapshot()
	require.Len(t, finishes, 1)
	require.Equal(t, models.ImportJobStatusSucceeded, finishes[0].status)
	require.Empty(t, requeues)
}

// ImportDocuments must stop at a cancelled context with an error; otherwise every
// remaining document is counted Failed and a nil error would claim a full run.
func TestImportDocuments_StopsOnCancelledContext(t *testing.T) {
	s := &MemoryService{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	attempted := 0
	src := func(fn func(path string, content []byte) error) error {
		for _, p := range []string{"learnings/go/a.md", "learnings/go/b.md"} {
			attempted++
			if err := fn(p, []byte("x")); err != nil {
				return err
			}
		}
		return nil
	}
	_, err := s.ImportDocuments(ctx, uuid.New(), src)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, attempted)
}
