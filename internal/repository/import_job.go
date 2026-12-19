package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	apperr "github.com/eliminyro/memory-system/internal/errors"
	"github.com/eliminyro/memory-system/internal/models"
)

// staleHeartbeatThreshold is how long a running job may go without a heartbeat
// before the sweep treats its worker as dead. The worker beats every 30s, so a
// live job on any replica stays well inside it however long the import runs.
const staleHeartbeatThreshold = 5 * time.Minute

// staleNoHeartbeatThreshold applies to rows with no heartbeat (claimed by a binary
// from before heartbeats, during a rolling deploy): judged on updated_at as before.
const staleNoHeartbeatThreshold = time.Hour

// ImportJobRepository persists the async document-import queue (design D7). Rows
// carry the uploaded archive as bytea plus progress counters a worker updates as
// it drains the queue.
type ImportJobRepository struct {
	db *gorm.DB
}

func NewImportJobRepository(db *gorm.DB) *ImportJobRepository {
	return &ImportJobRepository{db: db}
}

// Create inserts a job (typically status=queued) with its archive bytes.
func (r *ImportJobRepository) Create(ctx context.Context, job *models.ImportJob) error {
	if err := r.db.WithContext(ctx).Create(job).Error; err != nil {
		return fmt.Errorf("create import job: %w", err)
	}
	return nil
}

// ClaimNext atomically claims the oldest queued job and flips it to running,
// using SELECT ... FOR UPDATE SKIP LOCKED so multiple worker replicas cooperate
// without ever double-processing a row (design: Risks — multi-replica worker).
// Returns (nil, nil) when the queue holds no claimable job.
func (r *ImportJobRepository) ClaimNext(ctx context.Context) (*models.ImportJob, error) {
	var job models.ImportJob
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Lock one queued row, skipping rows a peer replica already holds.
		if err := tx.
			Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
			Where("status = ?", models.ImportJobStatusQueued).
			Order("created_at ASC").
			First(&job).Error; err != nil {
			return err
		}
		// Flip to running inside the same tx so the claim and the transition are
		// one unit — a peer never sees it as queued again.
		if err := tx.Model(&models.ImportJob{}).
			Where("id = ?", job.ID).
			Updates(map[string]any{"status": models.ImportJobStatusRunning, "heartbeat_at": gorm.Expr("now()")}).Error; err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("claim import job: %w", err)
	}
	job.Status = models.ImportJobStatusRunning
	return &job, nil
}

// UpdateProgress writes the counters of an in-flight job (e.g. seeding total at
// the start of processing) without changing its status. The write is guarded by
// WHERE status = running so it only mutates a job that is still running: if a
// peer replica's startup sweep already reclaimed the row (running->failed), the
// update is a no-op and ErrNotFound is returned, letting the caller tell "job no
// longer running" from success (design D9).
func (r *ImportJobRepository) UpdateProgress(ctx context.Context, id uuid.UUID, total, imported, skipped, failed int) error {
	res := r.db.WithContext(ctx).
		Model(&models.ImportJob{}).
		Where("id = ? AND status = ?", id, models.ImportJobStatusRunning).
		Updates(map[string]any{
			"total":    total,
			"imported": imported,
			"skipped":  skipped,
			"failed":   failed,
		})
	if res.Error != nil {
		return fmt.Errorf("update import job progress: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("%w: import job %s", apperr.ErrNotFound, id)
	}
	return nil
}

// Finish writes the terminal status (succeeded|failed), final counters, and the
// error string (empty on success). The write is guarded by WHERE status = running
// so a terminal row is never overwritten: once a startup sweep marks an orphaned
// job failed, a slower worker's Finish(succeeded) matches no row, is a no-op, and
// returns ErrNotFound. This makes the terminal state deterministic (failed wins),
// matching the interrupted->failed->retry semantics (design D9).
func (r *ImportJobRepository) Finish(ctx context.Context, id uuid.UUID, status, errMsg string, total, imported, skipped, failed int) error {
	res := r.db.WithContext(ctx).
		Model(&models.ImportJob{}).
		Where("id = ? AND status = ?", id, models.ImportJobStatusRunning).
		Updates(map[string]any{
			"status":   status,
			"error":    errMsg,
			"total":    total,
			"imported": imported,
			"skipped":  skipped,
			"failed":   failed,
		})
	if res.Error != nil {
		return fmt.Errorf("finish import job: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("%w: import job %s", apperr.ErrNotFound, id)
	}
	return nil
}

// Heartbeat marks a running job as alive. ErrNotFound when the job is no longer
// running (swept, finished or requeued), which tells the worker to stop beating.
func (r *ImportJobRepository) Heartbeat(ctx context.Context, id uuid.UUID) error {
	res := r.db.WithContext(ctx).
		Model(&models.ImportJob{}).
		Where("id = ? AND status = ?", id, models.ImportJobStatusRunning).
		Update("heartbeat_at", gorm.Expr("now()"))
	if res.Error != nil {
		return fmt.Errorf("heartbeat import job: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("%w: import job %s", apperr.ErrNotFound, id)
	}
	return nil
}

// Requeue puts a running job back in the queue with its counters cleared, so a
// worker shut down mid-import hands the job to the next worker instead of failing it.
func (r *ImportJobRepository) Requeue(ctx context.Context, id uuid.UUID) error {
	res := r.db.WithContext(ctx).
		Model(&models.ImportJob{}).
		Where("id = ? AND status = ?", id, models.ImportJobStatusRunning).
		Updates(map[string]any{
			"status":       models.ImportJobStatusQueued,
			"heartbeat_at": nil,
			"error":        "",
			"total":        0,
			"imported":     0,
			"skipped":      0,
			"failed":       0,
		})
	if res.Error != nil {
		return fmt.Errorf("requeue import job: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("%w: import job %s", apperr.ErrNotFound, id)
	}
	return nil
}

// SweepRunningToFailed fails running jobs whose heartbeat is older than
// staleHeartbeatThreshold (their worker died), or, for a row that never beat,
// whose updated_at is older than staleNoHeartbeatThreshold. Cutoffs use the
// database clock. A job a live replica runs keeps beating and is left alone.
func (r *ImportJobRepository) SweepRunningToFailed(ctx context.Context) (int64, error) {
	res := r.db.WithContext(ctx).
		Model(&models.ImportJob{}).
		Where(`status = ? AND (
			(heartbeat_at IS NOT NULL AND heartbeat_at < now() - make_interval(secs => ?))
			OR (heartbeat_at IS NULL AND updated_at < now() - make_interval(secs => ?)))`,
			models.ImportJobStatusRunning, staleHeartbeatThreshold.Seconds(), staleNoHeartbeatThreshold.Seconds()).
		Updates(map[string]any{
			"status": models.ImportJobStatusFailed,
			"error":  "interrupted: the worker running this job stopped",
		})
	if res.Error != nil {
		return 0, fmt.Errorf("sweep running import jobs: %w", res.Error)
	}
	return res.RowsAffected, nil
}

// GetByID returns a job scoped to its owning tenant. ErrNotFound when the id is
// unknown or belongs to a different tenant — a job is visible only to its owner.
func (r *ImportJobRepository) GetByID(ctx context.Context, id, tenantID uuid.UUID) (*models.ImportJob, error) {
	var job models.ImportJob
	if err := r.db.WithContext(ctx).
		Where("id = ? AND tenant_id = ?", id, tenantID).
		First(&job).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("%w: import job %s", apperr.ErrNotFound, id)
		}
		return nil, fmt.Errorf("get import job: %w", err)
	}
	return &job, nil
}

// GetStatusByID returns a job WITHOUT its Archive blob — for the status/poll
// path, which never needs the (up to ~32MiB) archive. ClaimNext/GetByID keep
// loading the full row for the worker. Same tenant scoping and not-found
// mapping as GetByID: a job is visible only to its owning tenant.
func (r *ImportJobRepository) GetStatusByID(ctx context.Context, id, tenantID uuid.UUID) (*models.ImportJob, error) {
	var job models.ImportJob
	if err := r.db.WithContext(ctx).
		Omit("Archive").
		Where("id = ? AND tenant_id = ?", id, tenantID).
		First(&job).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("%w: import job %s", apperr.ErrNotFound, id)
		}
		return nil, fmt.Errorf("get import job: %w", err)
	}
	return &job, nil
}
