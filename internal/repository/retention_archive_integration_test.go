//go:build integration

package repository_test

import (
	"context"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/eliminyro/memory-system/internal/models"
	"github.com/eliminyro/memory-system/internal/repository"
)

// flagDoc flags every section of a doc `days` ago, making it an archive candidate
// once the grace window has passed.
func flagDoc(t *testing.T, db *gorm.DB, docID uuid.UUID, days int) {
	t.Helper()
	require.NoError(t, db.Exec(
		`UPDATE sections SET flagged_at = NOW() - make_interval(days => ?), flag_reason = 'test' WHERE document_id = ?`,
		days, docID).Error)
}

func archivedAt(t *testing.T, db *gorm.DB, id uuid.UUID) bool {
	t.Helper()
	var n int64
	require.NoError(t, db.Model(&models.Document{}).Where("id = ? AND archived_at IS NOT NULL", id).Count(&n).Error)
	return n > 0
}

// failOnDocWrite installs a trigger that raises for one document id on the given
// event (UPDATE or DELETE), simulating a permanently failing doc.
func failOnDocWrite(t *testing.T, db *gorm.DB, event string, docID uuid.UUID) {
	t.Helper()
	name := "fail_doc_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	require.NoError(t, db.Exec(fmt.Sprintf(
		`CREATE FUNCTION %[1]s() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'injected failure'; END $$ LANGUAGE plpgsql`, name)).Error)
	t.Cleanup(func() {
		db.Exec(fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON documents", name))
		db.Exec(fmt.Sprintf("DROP FUNCTION IF EXISTS %s()", name))
	})
	require.NoError(t, db.Exec(fmt.Sprintf(
		`CREATE TRIGGER %[1]s BEFORE %[2]s ON documents FOR EACH ROW WHEN (OLD.id = '%[3]s') EXECUTE FUNCTION %[1]s()`,
		name, event, docID)).Error)
}

// A doc pinned or re-verified between candidate selection and archive must not be
// archived: archiveOne locks the row and re-runs the eligibility predicate.
func TestArchiveOne_RechecksEligibilityUnderLock(t *testing.T) {
	db := openLintPG(t)
	rng := rand.New(rand.NewSource(21))
	tenantID := seedTenant(t, db)
	t.Cleanup(func() { cleanupTenant(db, tenantID) })
	t.Cleanup(func() { db.Exec(`DELETE FROM deletion_events WHERE tenant_id = ?`, tenantID) })
	ctx := context.Background()
	repo := repository.NewRetentionRepository(db)
	cutoffs := map[string]int{models.DocTypeLearning: 30}

	pinned := seedRetDoc(t, db, tenantID, "pinned-after", models.DocTypeLearning, rng)
	reverified := seedRetDoc(t, db, tenantID, "reverified-after", models.DocTypeLearning, rng)
	still := seedRetDoc(t, db, tenantID, "still-eligible", models.DocTypeLearning, rng)
	for _, id := range []uuid.UUID{pinned, reverified, still} {
		flagDoc(t, db, id, 60)
	}

	candidates, err := repo.ArchiveCandidates(ctx, tenantID, cutoffs)
	require.NoError(t, err)
	require.Len(t, candidates, 3)

	require.NoError(t, db.Exec(`UPDATE documents SET pinned = true WHERE id = ?`, pinned).Error)
	require.NoError(t, db.Exec(`UPDATE sections SET flagged_at = NULL WHERE document_id = ?`, reverified).Error)

	for _, c := range candidates {
		ok, err := repository.ArchiveOne(repo, ctx, tenantID, c, cutoffs[c.DocType])
		require.NoError(t, err)
		require.Equal(t, c.ID == still, ok, "only the doc that is still eligible is archived (%s)", c.Path)
	}
	require.False(t, archivedAt(t, db, pinned), "a doc pinned after selection must not be archived")
	require.False(t, archivedAt(t, db, reverified), "a doc re-verified after selection must not be archived")
	require.True(t, archivedAt(t, db, still))
}

// One doc whose archive fails must not stop the rest of the tenant's candidates.
func TestArchiveExpiredStale_ContinuesPastFailingDoc(t *testing.T) {
	db := openLintPG(t)
	rng := rand.New(rand.NewSource(22))
	tenantID := seedTenant(t, db)
	t.Cleanup(func() { cleanupTenant(db, tenantID) })
	t.Cleanup(func() { db.Exec(`DELETE FROM deletion_events WHERE tenant_id = ?`, tenantID) })
	ctx := context.Background()

	bad := seedRetDoc(t, db, tenantID, "a-bad", models.DocTypeLearning, rng)
	good := seedRetDoc(t, db, tenantID, "b-good", models.DocTypeLearning, rng)
	// Order is by created_at ASC: make the failing doc first.
	require.NoError(t, db.Exec(`UPDATE documents SET created_at = NOW() - interval '2 days' WHERE id = ?`, bad).Error)
	for _, id := range []uuid.UUID{bad, good} {
		flagDoc(t, db, id, 60)
	}
	failOnDocWrite(t, db, "UPDATE", bad)

	archived, err := repository.NewRetentionRepository(db).ArchiveExpiredStale(ctx, tenantID, map[string]int{models.DocTypeLearning: 30})
	require.NoError(t, err)
	require.Len(t, archived, 1)
	require.Equal(t, good, archived[0].ID)
	require.False(t, archivedAt(t, db, bad))
	require.True(t, archivedAt(t, db, good))
}

// One doc whose eviction fails must not stop the rest of the tenant's candidates.
func TestDeleteExpiredCold_ContinuesPastFailingDoc(t *testing.T) {
	db := openLintPG(t)
	rng := rand.New(rand.NewSource(23))
	tenantID := seedTenant(t, db)
	t.Cleanup(func() { cleanupTenant(db, tenantID) })
	t.Cleanup(func() { db.Exec(`DELETE FROM deletion_events WHERE tenant_id = ?`, tenantID) })
	ctx := context.Background()

	bad := seedRetDoc(t, db, tenantID, "a-bad", models.DocTypeLearning, rng)
	good := seedRetDoc(t, db, tenantID, "b-good", models.DocTypeLearning, rng)
	coldenDoc(t, db, bad, 200) // older, so it sorts first
	coldenDoc(t, db, good, 100)
	failOnDocWrite(t, db, "DELETE", bad)

	deleted, err := repository.NewRetentionRepository(db).DeleteExpiredCold(ctx, tenantID, map[string]int{models.DocTypeLearning: 50})
	require.NoError(t, err)
	require.Len(t, deleted, 1)
	require.Equal(t, good, deleted[0].ID)
	require.True(t, docExists(t, db, bad))
	require.False(t, docExists(t, db, good))
}

// When every candidate fails the sweep returns an error, so a systemic failure is
// not silent, while still returning the (empty) partial result.
func TestRetentionSweeps_AllCandidatesFailingReturnsError(t *testing.T) {
	db := openLintPG(t)
	rng := rand.New(rand.NewSource(24))
	tenantID := seedTenant(t, db)
	t.Cleanup(func() { cleanupTenant(db, tenantID) })
	t.Cleanup(func() { db.Exec(`DELETE FROM deletion_events WHERE tenant_id = ?`, tenantID) })
	ctx := context.Background()
	repo := repository.NewRetentionRepository(db)

	cold := seedRetDoc(t, db, tenantID, "cold-fail", models.DocTypeLearning, rng)
	coldenDoc(t, db, cold, 100)
	failOnDocWrite(t, db, "DELETE", cold)
	deleted, err := repo.DeleteExpiredCold(ctx, tenantID, map[string]int{models.DocTypeLearning: 50})
	require.Error(t, err)
	require.Contains(t, err.Error(), "cold-fail")
	require.Empty(t, deleted)

	stale := seedRetDoc(t, db, tenantID, "stale-fail", models.DocTypeReference, rng)
	flagDoc(t, db, stale, 60)
	failOnDocWrite(t, db, "UPDATE", stale)
	archived, err := repo.ArchiveExpiredStale(ctx, tenantID, map[string]int{models.DocTypeReference: 30})
	require.Error(t, err)
	require.Contains(t, err.Error(), "stale-fail")
	require.Empty(t, archived)
}
