//go:build integration

package repository_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/eliminyro/memory-system/internal/models"
	"github.com/eliminyro/memory-system/internal/repository"
)

// assertBlocksOnDocLock holds a FOR UPDATE lock on docID in an open transaction,
// starts flag, and checks it waits for the lock instead of updating sections first.
func assertBlocksOnDocLock(t *testing.T, db *gorm.DB, docID uuid.UUID, flag func() error) {
	t.Helper()
	tx := db.Begin()
	require.NoError(t, tx.Error)
	released := false
	defer func() {
		if !released {
			tx.Rollback()
		}
	}()
	_, err := repository.NewDocumentRepository(tx).LockByID(context.Background(), docID)
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() { done <- flag() }()

	select {
	case err := <-done:
		t.Fatalf("flag finished while the document row was locked (err=%v): it must lock documents first", err)
	case <-time.After(500 * time.Millisecond):
	}

	require.NoError(t, tx.Commit().Error)
	released = true
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("flag did not finish after the document lock was released")
	}
}

func TestFlagSectionsByDoc_LocksDocumentsFirst(t *testing.T) {
	db := openLintPG(t)
	sections := repository.NewSectionRepository(db)
	ten := seedTenant(t, db)
	t.Cleanup(func() { cleanupTenant(db, ten) })
	docID := seedDoc(t, db, ten, "flag-doc-"+uuid.NewString(), edgeEmb())

	assertBlocksOnDocLock(t, db, docID, func() error {
		return sections.FlagSectionsByDoc(context.Background(), []uuid.UUID{docID}, "dep changed", time.Now())
	})

	var n int64
	require.NoError(t, db.Model(&models.Section{}).Where("document_id = ? AND flagged_at IS NOT NULL", docID).Count(&n).Error)
	require.EqualValues(t, 1, n)
}

func TestFlagChangedPaths_LocksDocumentsFirst(t *testing.T) {
	db := openLintPG(t)
	sections := repository.NewSectionRepository(db)
	ten := seedTenant(t, db)
	t.Cleanup(func() { cleanupTenant(db, ten) })
	docID := seedDoc(t, db, ten, "flag-path-"+uuid.NewString(), edgeEmb())
	require.NoError(t, db.Model(&models.Section{}).Where("document_id = ?", docID).
		Update("verify_hints", gorm.Expr(`'["internal/foo/bar.go:Baz"]'::jsonb`)).Error)

	var affected int64
	assertBlocksOnDocLock(t, db, docID, func() error {
		var err error
		affected, err = sections.FlagChangedPaths(context.Background(), ten, []string{"internal/foo/"}, "path changed", time.Now())
		return err
	})
	require.EqualValues(t, 1, affected)
}
