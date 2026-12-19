//go:build integration

package repository_test

import (
	"context"
	"math/rand"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/pgvector/pgvector-go"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/eliminyro/memory-system/internal/models"
	"github.com/eliminyro/memory-system/internal/repository"
)

// seedTypedDoc is seedDoc but with an explicit category/doc_type, for episodic
// (journal) vs curated (learning) comparisons in the exemption tests below.
func seedTypedDoc(t *testing.T, db *gorm.DB, tenantID uuid.UUID, category, docType, slug string, emb []float32) uuid.UUID {
	t.Helper()
	doc := &models.Document{
		ID:       uuid.New(),
		TenantID: tenantID,
		Category: category,
		Slug:     slug,
		Title:    slug,
		DocType:  docType,
	}
	require.NoError(t, db.Create(doc).Error)
	require.NoError(t, db.Create(&models.Section{
		DocumentID: doc.ID, Ordinal: 0, Content: slug, Embedding: pgvector.NewVector(emb),
	}).Error)
	return doc.ID
}

// TestLint_ExcludesEpisodic: journal docs never surface in the stale finding,
// the cleanup-scan candidate pairs or the near_duplicate finding, while the
// curated counterpart of each still does.
func TestLint_ExcludesEpisodic(t *testing.T) {
	excluded := []string{models.DocTypeJournal, models.DocTypeHandoff}
	pathOf := func(t *testing.T, db *gorm.DB, id uuid.UUID) string {
		var d models.Document
		require.NoError(t, db.First(&d, id).Error)
		return d.Path()
	}
	isPair := func(p repository.NearDuplicatePair, a, b uuid.UUID) bool {
		return (p.DocAID == a && p.DocBID == b) || (p.DocAID == b && p.DocBID == a)
	}
	cases := []struct {
		name         string
		seed         int64
		run          func(t *testing.T, db *gorm.DB, tenantID uuid.UUID, rng *rand.Rand) (sawEpisodic, sawCurated bool)
		wantEpisodic string
		wantCurated  string
	}{
		{"CheckStale", 21, func(t *testing.T, db *gorm.DB, tenantID uuid.UUID, rng *rand.Rand) (bool, bool) {
			journalID := seedTypedDoc(t, db, tenantID, "journal", models.DocTypeJournal, "je-"+uuid.NewString(), randUnit(rng))
			learningID := seedTypedDoc(t, db, tenantID, "learnings", models.DocTypeLearning, "le-"+uuid.NewString(), randUnit(rng))
			require.NoError(t, db.Exec(
				`UPDATE documents SET updated_at = NOW() - INTERVAL '400 days' WHERE id IN (?, ?)`, journalID, learningID,
			).Error)
			findings, err := repository.NewLintRepository(db).CheckStale(context.Background(), tenantID, repository.DefaultLintThresholds(), excluded)
			require.NoError(t, err)
			journalPath, learningPath := pathOf(t, db, journalID), pathOf(t, db, learningID)
			var sawJ, sawL bool
			for _, f := range findings {
				sawJ = sawJ || f.DocumentPath == journalPath
				sawL = sawL || f.DocumentPath == learningPath
			}
			return sawJ, sawL
		}, "episodic (journal) doc must be excluded from the stale finding", "curated doc of the same age must still be flagged stale"},
		{"FindNearDuplicatePairs", 22, func(t *testing.T, db *gorm.DB, tenantID uuid.UUID, rng *rand.Rand) (bool, bool) {
			jBase := randUnit(rng)
			jA := seedTypedDoc(t, db, tenantID, "journal", models.DocTypeJournal, "ja-"+uuid.NewString(), jBase)
			jB := seedTypedDoc(t, db, tenantID, "journal", models.DocTypeJournal, "jb-"+uuid.NewString(), nearDup(jBase, rng, 0.001))
			lBase := randUnit(rng)
			lA := seedDoc(t, db, tenantID, "la-"+uuid.NewString(), lBase)
			lB := seedDoc(t, db, tenantID, "lb-"+uuid.NewString(), nearDup(lBase, rng, 0.001))
			pairs, err := repository.NewLintRepository(db).FindNearDuplicatePairs(context.Background(), tenantID, models.ScanThreshold, excluded)
			require.NoError(t, err)
			var sawJ, sawL bool
			for _, p := range pairs {
				sawJ = sawJ || isPair(p, jA, jB)
				sawL = sawL || isPair(p, lA, lB)
			}
			return sawJ, sawL
		}, "episodic (journal) near-duplicate pair must never be enqueued", "curated near-duplicate pair must still be found"},
		{"CheckNearDuplicates", 23, func(t *testing.T, db *gorm.DB, tenantID uuid.UUID, rng *rand.Rand) (bool, bool) {
			jBase := randUnit(rng)
			jA := seedTypedDoc(t, db, tenantID, "journal", models.DocTypeJournal, "cja-"+uuid.NewString(), jBase)
			jB := seedTypedDoc(t, db, tenantID, "journal", models.DocTypeJournal, "cjb-"+uuid.NewString(), nearDup(jBase, rng, 0.001))
			rBase := randUnit(rng)
			rA := seedTypedDoc(t, db, tenantID, "learnings", models.DocTypeReference, "cra-"+uuid.NewString(), rBase)
			rB := seedTypedDoc(t, db, tenantID, "learnings", models.DocTypeReference, "crb-"+uuid.NewString(), nearDup(rBase, rng, 0.001))
			jaPath, jbPath := pathOf(t, db, jA), pathOf(t, db, jB)
			raPath, rbPath := pathOf(t, db, rA), pathOf(t, db, rB)
			th := repository.DefaultLintThresholds()
			th.DuplicateSimilarity = 0.90
			findings, err := repository.NewLintRepository(db).CheckNearDuplicates(context.Background(), tenantID, th, excluded)
			require.NoError(t, err)
			var sawJ, sawR bool
			for _, f := range findings {
				sawJ = sawJ || f.DocumentPath == jaPath || f.DocumentPath == jbPath ||
					strings.Contains(f.Message, jaPath) || strings.Contains(f.Message, jbPath)
				sawR = sawR || f.DocumentPath == raPath || f.DocumentPath == rbPath ||
					strings.Contains(f.Message, raPath) || strings.Contains(f.Message, rbPath)
			}
			return sawJ, sawR
		}, "episodic (journal) doc must never appear in a near_duplicate finding", "curated near-duplicate pair must still be reported"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := openLintPG(t)
			tenantID := seedTenant(t, db)
			t.Cleanup(func() { cleanupTenant(db, tenantID) })
			sawEpisodic, sawCurated := c.run(t, db, tenantID, rand.New(rand.NewSource(c.seed)))
			require.False(t, sawEpisodic, c.wantEpisodic)
			require.True(t, sawCurated, c.wantCurated)
		})
	}
}
