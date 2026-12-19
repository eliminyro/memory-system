//go:build integration

package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/auth"
	"github.com/eliminyro/memory-system/internal/authz"
	"github.com/eliminyro/memory-system/internal/authzseed"
	"github.com/eliminyro/memory-system/internal/models"
	"github.com/eliminyro/memory-system/internal/pgnotify"
	"github.com/eliminyro/memory-system/internal/repository"
	"github.com/eliminyro/memory-system/internal/service"
)

// Inserting a queued job must NOTIFY import_jobs_queued so an idle worker runs it
// at once. The fallback poll is an hour, so only the trigger can make this pass.
func TestImportWorker_WakesOnQueuedInsert(t *testing.T) {
	db := openServicePG(t)
	store := authz.NewPostgresStore(db)
	svc := newAdminTestSvc(db, store)

	adminSubj := "admin-" + uuid.NewString()
	require.NoError(t, store.Write(context.Background(), authzseed.SystemAdmin(adminSubj)))
	adminCtx := auth.WithSubject(context.Background(), auth.Subject{Type: auth.SubjectTypeUser, ID: adminSubj})
	target, err := svc.CreateTenant(adminCtx, "wake-target-"+uuid.NewString(), "")
	require.NoError(t, err)

	jobs := repository.NewImportJobRepository(db)
	worker := service.NewImportWorker(jobs, svc.ImportDocuments, 1, time.Hour, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sqlDB, err := db.DB()
	require.NoError(t, err)
	listener := pgnotify.New(sqlDB, nil)
	listener.Register(models.ImportJobsNotifyChannel, func(context.Context) error { worker.Wake(); return nil })
	require.NoError(t, listener.Start(ctx))
	defer listener.Stop()
	worker.Start(ctx)

	// Let the worker's first drain finish and go idle before queueing.
	time.Sleep(300 * time.Millisecond)

	job := &models.ImportJob{TenantID: target.ID, Status: models.ImportJobStatusQueued,
		Archive: zipBytes(t, map[string]string{"learnings/go/wake-" + uuid.NewString() + ".md": "# T\n\nbody"})}
	require.NoError(t, jobs.Create(context.Background(), job))

	require.Eventually(t, func() bool {
		got, err := jobs.GetByID(context.Background(), job.ID, target.ID)
		return err == nil && got.Status == models.ImportJobStatusSucceeded
	}, 10*time.Second, 50*time.Millisecond, "the insert trigger must wake the idle worker")

	cancel()
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer waitCancel()
	require.NoError(t, worker.Wait(waitCtx))
}
