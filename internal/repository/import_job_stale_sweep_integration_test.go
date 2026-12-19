//go:build integration

package repository_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	apperr "github.com/eliminyro/memory-system/internal/errors"
	"github.com/eliminyro/memory-system/internal/models"
	"github.com/eliminyro/memory-system/internal/repository"
)

// TestImportJobRepository_SweepOnlyStale proves the F3 age guard: a fresh running
// job (updated_at ~ now — a live peer replica's just-claimed job) is NOT swept,
// while a genuinely orphaned running job (updated_at older than the stale
// threshold) is flipped to failed. Under multi-replica scale-up / rolling deploy a
// newly-started replica's startup sweep must never blanket-fail a peer's in-flight
// import.
func TestImportJobRepository_SweepOnlyStale(t *testing.T) {
	db := openImportJobPG(t)
	repo := repository.NewImportJobRepository(db)
	ctx := context.Background()
	tenant := uuid.New()

	// A live peer's freshly-claimed job: running with updated_at = now.
	fresh := &models.ImportJob{TenantID: tenant, Status: models.ImportJobStatusRunning, Archive: []byte("fresh")}
	require.NoError(t, repo.Create(ctx, fresh))
	require.NoError(t, db.Exec(
		"UPDATE import_jobs SET updated_at = ? WHERE id = ?", time.Now(), fresh.ID,
	).Error)

	// A genuinely orphaned job: running with updated_at well past the stale threshold.
	stale := &models.ImportJob{TenantID: tenant, Status: models.ImportJobStatusRunning, Archive: []byte("stale")}
	require.NoError(t, repo.Create(ctx, stale))
	require.NoError(t, db.Exec(
		"UPDATE import_jobs SET updated_at = ? WHERE id = ?", time.Now().Add(-2*time.Hour), stale.ID,
	).Error)

	// Only the stale row is reclaimed.
	n, err := repo.SweepRunningToFailed(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, n, "only the stale running job may be swept")

	gotFresh, err := repo.GetByID(ctx, fresh.ID, tenant)
	require.NoError(t, err)
	require.Equal(t, models.ImportJobStatusRunning, gotFresh.Status, "a live peer's fresh job must stay running")
	require.Empty(t, gotFresh.Error)

	gotStale, err := repo.GetByID(ctx, stale.ID, tenant)
	require.NoError(t, err)
	require.Equal(t, models.ImportJobStatusFailed, gotStale.Status, "the orphaned job must be failed")
	require.NotEmpty(t, gotStale.Error)
}

// TestImportJobRepository_SweepSparesHeartbeatingJob is the long-import case: a
// job claimed hours ago whose worker still beats must survive a peer's sweep,
// while one whose heartbeat went silent is failed even if updated_at is recent.
func TestImportJobRepository_SweepSparesHeartbeatingJob(t *testing.T) {
	db := openImportJobPG(t)
	repo := repository.NewImportJobRepository(db)
	ctx := context.Background()
	tenant := uuid.New()

	beating := &models.ImportJob{TenantID: tenant, Status: models.ImportJobStatusRunning, Archive: []byte("a")}
	silent := &models.ImportJob{TenantID: tenant, Status: models.ImportJobStatusRunning, Archive: []byte("b")}
	require.NoError(t, repo.Create(ctx, beating))
	require.NoError(t, repo.Create(ctx, silent))
	require.NoError(t, db.Exec(
		"UPDATE import_jobs SET updated_at = ?, heartbeat_at = ? WHERE id = ?",
		time.Now().Add(-5*time.Hour), time.Now(), beating.ID).Error)
	require.NoError(t, db.Exec(
		"UPDATE import_jobs SET updated_at = ?, heartbeat_at = ? WHERE id = ?",
		time.Now(), time.Now().Add(-10*time.Minute), silent.ID).Error)

	n, err := repo.SweepRunningToFailed(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, n, "only the silent job may be swept")

	got, err := repo.GetByID(ctx, beating.ID, tenant)
	require.NoError(t, err)
	require.Equal(t, models.ImportJobStatusRunning, got.Status)
	got, err = repo.GetByID(ctx, silent.ID, tenant)
	require.NoError(t, err)
	require.Equal(t, models.ImportJobStatusFailed, got.Status)
}

// TestImportJobRepository_HeartbeatAndRequeue covers the two writes a worker makes
// on a claimed job: Heartbeat moves heartbeat_at, and Requeue returns the job to
// queued with cleared counters (a shutdown mid-import). Both reject a job that is
// no longer running.
func TestImportJobRepository_HeartbeatAndRequeue(t *testing.T) {
	db := openImportJobPG(t)
	repo := repository.NewImportJobRepository(db)
	ctx := context.Background()
	tenant := uuid.New()

	job := &models.ImportJob{TenantID: tenant, Status: models.ImportJobStatusQueued, Archive: []byte("a")}
	require.NoError(t, repo.Create(ctx, job))
	claimed, err := repo.ClaimNext(ctx)
	require.NoError(t, err)
	require.Equal(t, job.ID, claimed.ID)

	var hb *time.Time
	require.NoError(t, db.Raw("SELECT heartbeat_at FROM import_jobs WHERE id = ?", job.ID).Scan(&hb).Error)
	require.NotNil(t, hb, "claiming must start the heartbeat")

	require.NoError(t, db.Exec("UPDATE import_jobs SET heartbeat_at = ? WHERE id = ?", time.Now().Add(-time.Hour), job.ID).Error)
	require.NoError(t, repo.Heartbeat(ctx, job.ID))
	require.NoError(t, db.Raw("SELECT heartbeat_at FROM import_jobs WHERE id = ?", job.ID).Scan(&hb).Error)
	require.WithinDuration(t, time.Now(), *hb, time.Minute)

	require.NoError(t, repo.UpdateProgress(ctx, job.ID, 5, 2, 1, 0))
	require.NoError(t, repo.Requeue(ctx, job.ID))
	got, err := repo.GetByID(ctx, job.ID, tenant)
	require.NoError(t, err)
	require.Equal(t, models.ImportJobStatusQueued, got.Status)
	require.Zero(t, got.Total+got.Imported+got.Skipped+got.Failed)

	require.ErrorIs(t, repo.Heartbeat(ctx, job.ID), apperr.ErrNotFound, "a queued job has no heartbeat to refresh")
	require.ErrorIs(t, repo.Requeue(ctx, job.ID), apperr.ErrNotFound)
}

// A row with no heartbeat comes from a binary that predates heartbeats (rolling
// deploy). It keeps the one-hour updated_at rule, so a 30-minute-old one survives.
func TestImportJobRepository_SweepLegacyRowKeepsHourRule(t *testing.T) {
	db := openImportJobPG(t)
	repo := repository.NewImportJobRepository(db)
	ctx := context.Background()
	tenant := uuid.New()

	job := &models.ImportJob{TenantID: tenant, Status: models.ImportJobStatusRunning, Archive: []byte("a")}
	require.NoError(t, repo.Create(ctx, job))
	require.NoError(t, db.Exec("UPDATE import_jobs SET updated_at = now() - interval '30 minutes', heartbeat_at = NULL WHERE id = ?", job.ID).Error)

	_, err := repo.SweepRunningToFailed(ctx)
	require.NoError(t, err)
	got, err := repo.GetByID(ctx, job.ID, tenant)
	require.NoError(t, err)
	require.Equal(t, models.ImportJobStatusRunning, got.Status)
}
