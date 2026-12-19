//go:build integration

package staleness_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/database"
	"github.com/eliminyro/memory-system/internal/models"
	"github.com/eliminyro/memory-system/internal/staleness"
)

// Two concurrent patches to different fields of the same doc_type row both survive:
// Patch serializes the read-merge-write, where the old unlocked flow let the second
// writer overwrite the first with a stale merge.
func TestPolicyStorePatch_ConcurrentPatchesBothSurvive(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; Postgres integration test skipped")
	}
	db, err := database.Connect(dsn)
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db, "fake", "fake", 768, database.TenantColumnDefaults{}, database.BaselineGlobalConfigDefaults()))
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})

	const docType = models.DocTypeHandoff
	var orig []models.DocTypePolicy
	require.NoError(t, db.Where("doc_type = ?", docType).Find(&orig).Error)
	require.NoError(t, db.Exec("DELETE FROM doc_type_policies WHERE doc_type = ?", docType).Error)
	t.Cleanup(func() {
		db.Exec("DELETE FROM doc_type_policies WHERE doc_type = ?", docType)
		for _, r := range orig {
			db.Create(&r)
		}
	})

	store := staleness.NewPolicyStore(db)
	ctx := context.Background()
	days, yes := 7, true

	inFirst := make(chan struct{})
	done := make(chan error, 2)
	go func() {
		done <- store.Patch(ctx, func(rows []models.DocTypePolicy) (models.DocTypePolicy, error) {
			close(inFirst)
			time.Sleep(300 * time.Millisecond)
			return models.DocTypePolicy{DocType: docType, ExpirationAgeDays: &days}, nil
		})
	}()
	<-inFirst
	go func() {
		done <- store.Patch(ctx, func(rows []models.DocTypePolicy) (models.DocTypePolicy, error) {
			row := models.DocTypePolicy{DocType: docType}
			for _, r := range rows {
				if r.DocType == docType {
					row = r
				}
			}
			row.DuplicateGuard = &yes
			return row, nil
		})
	}()
	require.NoError(t, <-done)
	require.NoError(t, <-done)

	var got models.DocTypePolicy
	require.NoError(t, db.First(&got, "doc_type = ?", docType).Error)
	require.NotNil(t, got.ExpirationAgeDays, "first patch lost")
	require.Equal(t, 7, *got.ExpirationAgeDays)
	require.NotNil(t, got.DuplicateGuard, "second patch lost")
	require.True(t, *got.DuplicateGuard)
}
