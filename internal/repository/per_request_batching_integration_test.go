//go:build integration

package repository_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/eliminyro/memory-system/internal/models"
	"github.com/eliminyro/memory-system/internal/repository"
)

// countQueries counts every statement gorm sends through db until the test ends,
// so a regression to per-row queries fails the test.
func countQueries(t *testing.T, db *gorm.DB) func() int64 {
	t.Helper()
	var n atomic.Int64
	name := "qc:" + uuid.NewString()
	inc := func(*gorm.DB) { n.Add(1) }
	cb := db.Callback()
	require.NoError(t, cb.Query().Register(name, inc))
	require.NoError(t, cb.Create().Register(name, inc))
	require.NoError(t, cb.Update().Register(name, inc))
	require.NoError(t, cb.Raw().Register(name, inc))
	require.NoError(t, cb.Row().Register(name, inc))
	t.Cleanup(func() {
		_ = cb.Query().Remove(name)
		_ = cb.Create().Remove(name)
		_ = cb.Update().Remove(name)
		_ = cb.Raw().Remove(name)
		_ = cb.Row().Remove(name)
	})
	return n.Load
}

func TestUpsertBatch_KeepsUpsertRulesInTwoStatements(t *testing.T) {
	db := openLintPG(t)
	tenantID := seedTenant(t, db)
	t.Cleanup(func() {
		db.Exec("DELETE FROM cleanup_queue WHERE tenant_id = ?", tenantID)
		cleanupTenant(db, tenantID)
	})
	emb := make([]float32, dupTestDim)
	emb[0] = 1
	var d [6]uuid.UUID
	for i := range d {
		d[i] = seedDoc(t, db, tenantID, "batch-"+uuid.NewString(), emb)
	}
	repo := repository.NewCleanupQueueRepository(db)
	ctx := context.Background()

	// d2/d3 already pending at a lower similarity; d4/d5 dismissed earlier.
	_, err := repo.Upsert(ctx, &models.CleanupQueue{TenantID: tenantID, DocAID: d[2], DocBID: d[3], Similarity: 0.90})
	require.NoError(t, err)
	_, err = repo.Upsert(ctx, &models.CleanupQueue{TenantID: tenantID, DocAID: d[4], DocBID: d[5], Similarity: 0.95})
	require.NoError(t, err)
	pending, err := repo.ListPending(ctx, tenantID, 10)
	require.NoError(t, err)
	for _, p := range pending {
		if p.DocAID == repoLo(d[4], d[5]) {
			require.NoError(t, repo.Resolve(ctx, tenantID, p.ID, models.CleanupResolutionFalsePositive, "no", nil))
		}
	}

	queries := countQueries(t, db)
	inserted, _, err := repo.UpsertBatch(ctx, []*models.CleanupQueue{
		{TenantID: tenantID, DocAID: d[1], DocBID: d[0], Similarity: 0.99}, // new, reversed order
		{TenantID: tenantID, DocAID: d[2], DocBID: d[3], Similarity: 0.97}, // pending, higher similarity
		{TenantID: tenantID, DocAID: d[4], DocBID: d[5], Similarity: 0.99}, // dismissed
	})
	require.NoError(t, err)
	require.Equal(t, 1, inserted)
	require.EqualValues(t, 2, queries(), "update + insert, regardless of pair count")

	pending, err = repo.ListPending(ctx, tenantID, 10)
	require.NoError(t, err)
	require.Len(t, pending, 2)
	for _, p := range pending {
		if p.DocAID == repoLo(d[2], d[3]) {
			require.InDelta(t, 0.97, p.Similarity, 1e-9)
		}
	}
}

func repoLo(a, b uuid.UUID) uuid.UUID {
	lo, _ := repository.NormalizePair(a, b)
	return lo
}

func TestRetentionCandidates_OneQueryForAllDocTypes(t *testing.T) {
	db := openLintPG(t)
	tenantID := seedTenant(t, db)
	t.Cleanup(func() { cleanupTenant(db, tenantID) })
	repo := repository.NewRetentionRepository(db)

	queries := countQueries(t, db)
	_, err := repo.Candidates(context.Background(), tenantID, map[string]int{
		models.DocTypeLearning: 50, models.DocTypeReference: 300, models.DocTypeHandoff: 7,
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, queries())

	before := queries()
	_, err = repo.ArchiveCandidates(context.Background(), tenantID, map[string]int{
		models.DocTypeLearning: 50, models.DocTypeReference: 300,
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, queries()-before)
}

func TestContinuesFromChain_OneQueryNewestFirst(t *testing.T) {
	db := openLintPG(t)
	tenantID := seedTenant(t, db)
	t.Cleanup(func() { cleanupTenant(db, tenantID) })
	emb := make([]float32, dupTestDim)
	var d [5]uuid.UUID
	for i := range d {
		d[i] = seedDoc(t, db, tenantID, "chain-"+uuid.NewString(), emb)
	}
	link := func(from, to uuid.UUID) {
		require.NoError(t, db.Create(&models.Edge{
			TenantID: tenantID, SourceDocumentID: from, TargetDocumentID: to, EdgeType: models.EdgeContinuesFrom,
		}).Error)
	}
	for i := 0; i < 4; i++ {
		link(d[i], d[i+1])
	}
	link(d[4], d[1]) // cycle back into the chain
	repo := repository.NewEdgeRepository(db)
	ctx := context.Background()

	queries := countQueries(t, db)
	refs, err := repo.ContinuesFromChain(ctx, d[0], 10, []uuid.UUID{tenantID})
	require.NoError(t, err)
	require.EqualValues(t, 1, queries())
	require.Len(t, refs, 4, "the cycle ends the chain instead of looping")
	for i, r := range refs {
		require.Equal(t, d[i+1], r.ID)
		require.NotEmpty(t, r.Path)
	}

	refs, err = repo.ContinuesFromChain(ctx, d[0], 2, []uuid.UUID{tenantID})
	require.NoError(t, err)
	require.Len(t, refs, 2)

	refs, err = repo.ContinuesFromChain(ctx, d[0], 10, []uuid.UUID{uuid.New()})
	require.NoError(t, err)
	require.Empty(t, refs, "targets outside the read scope end the chain")
}

func TestMetricAppendBatch_FewStatements(t *testing.T) {
	db := openLintPG(t)
	tenantID := seedTenant(t, db)
	t.Cleanup(func() {
		db.Exec("DELETE FROM metric_events WHERE tenant_id = ?", tenantID)
		cleanupTenant(db, tenantID)
	})
	repo := repository.NewMetricEventRepository(db)
	evs := make([]*models.MetricEvent, 250)
	for i := range evs {
		evs[i] = &models.MetricEvent{EventType: models.MetricEventCleanup, TenantID: tenantID, DocType: models.DocTypeLearning}
	}

	queries := countQueries(t, db)
	require.NoError(t, repo.AppendBatch(context.Background(), evs))
	require.EqualValues(t, 2, queries(), "250 rows in batches of 200")

	var n int64
	require.NoError(t, db.Model(&models.MetricEvent{}).Where("tenant_id = ?", tenantID).Count(&n).Error)
	require.EqualValues(t, 250, n)
}
