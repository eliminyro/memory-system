//go:build integration

package database_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/eliminyro/memory-system/internal/database"
	"github.com/eliminyro/memory-system/internal/models"
)

func seedQueueTenantDoc(t *testing.T, db *gorm.DB, tenantID uuid.UUID) uuid.UUID {
	t.Helper()
	doc := &models.Document{ID: uuid.New(), TenantID: tenantID, Category: "learnings", Slug: "q-" + uuid.NewString(), Title: "q", DocType: "learning"}
	require.NoError(t, db.Create(doc).Error)
	return doc.ID
}

func queueRowCount(t *testing.T, db *gorm.DB, tenantID uuid.UUID) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Model(&models.CleanupQueue{}).Where("tenant_id = ?", tenantID).Count(&n).Error)
	return n
}

// Deleting a document removes every queue row naming it (either side, resolved or
// pending) in the same statement, and leaves rows between surviving documents alone.
func TestDocumentDeleteRemovesCleanupQueueRows(t *testing.T) {
	db := openSwapPG(t)
	tn := &models.Tenant{ID: uuid.New(), Name: "queue-trigger-" + uuid.NewString()}
	require.NoError(t, db.Create(tn).Error)
	t.Cleanup(func() {
		db.Exec(`DELETE FROM cleanup_queue WHERE tenant_id = ?`, tn.ID)
		db.Exec(`DELETE FROM documents WHERE tenant_id = ?`, tn.ID)
		db.Exec(`DELETE FROM tenants WHERE id = ?`, tn.ID)
	})

	gone, keep1, keep2 := seedQueueTenantDoc(t, db, tn.ID), seedQueueTenantDoc(t, db, tn.ID), seedQueueTenantDoc(t, db, tn.ID)
	require.NoError(t, db.Exec(`INSERT INTO cleanup_queue (tenant_id, doc_a_id, doc_b_id, similarity) VALUES (?, ?, ?, 0.9), (?, ?, ?, 0.9), (?, ?, ?, 0.9)`,
		tn.ID, gone, keep1, tn.ID, keep1, gone, tn.ID, keep1, keep2).Error)
	require.NoError(t, db.Exec(`INSERT INTO cleanup_queue (tenant_id, doc_a_id, doc_b_id, similarity, resolved_at, resolution) VALUES (?, ?, ?, 0.9, NOW(), 'ignored')`,
		tn.ID, gone, keep2).Error)
	require.Equal(t, int64(4), queueRowCount(t, db, tn.ID))

	require.NoError(t, db.Exec(`DELETE FROM documents WHERE id = ?`, gone).Error)

	require.Equal(t, int64(1), queueRowCount(t, db, tn.ID))
	var left models.CleanupQueue
	require.NoError(t, db.Where("tenant_id = ?", tn.ID).First(&left).Error)
	require.Equal(t, keep1, left.DocAID)
	require.Equal(t, keep2, left.DocBID)
}

// Migrate clears rows whose document vanished before the trigger existed and
// keeps rows whose documents are both present.
func TestMigrateRemovesOrphanCleanupQueueRows(t *testing.T) {
	db := openSwapPG(t)
	tn := &models.Tenant{ID: uuid.New(), Name: "queue-orphan-" + uuid.NewString()}
	require.NoError(t, db.Create(tn).Error)
	t.Cleanup(func() {
		db.Exec(`DELETE FROM cleanup_queue WHERE tenant_id = ?`, tn.ID)
		db.Exec(`DELETE FROM documents WHERE tenant_id = ?`, tn.ID)
		db.Exec(`DELETE FROM tenants WHERE id = ?`, tn.ID)
	})

	a, b := seedQueueTenantDoc(t, db, tn.ID), seedQueueTenantDoc(t, db, tn.ID)
	require.NoError(t, db.Create(&models.CleanupQueue{TenantID: tn.ID, DocAID: a, DocBID: b, Similarity: 0.9}).Error)
	require.NoError(t, db.Create(&models.CleanupQueue{TenantID: tn.ID, DocAID: a, DocBID: uuid.New(), Similarity: 0.9}).Error)
	require.NoError(t, db.Create(&models.CleanupQueue{TenantID: tn.ID, DocAID: uuid.New(), DocBID: uuid.New(), Similarity: 0.9}).Error)
	require.Equal(t, int64(3), queueRowCount(t, db, tn.ID))

	td := database.TenantColumnDefaults{DuplicateGuard: true, CleanupScanEnabled: true}
	require.NoError(t, database.Migrate(db, "fake", "fake", swapDim, td, database.BaselineGlobalConfigDefaults()))

	require.Equal(t, int64(1), queueRowCount(t, db, tn.ID))
	var left models.CleanupQueue
	require.NoError(t, db.Where("tenant_id = ?", tn.ID).First(&left).Error)
	require.Equal(t, a, left.DocAID)
	require.Equal(t, b, left.DocBID)
}
