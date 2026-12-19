package repository

import (
	"fmt"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/eliminyro/memory-system/internal/authz"
)

// purgeDocuments hard-deletes a tenant's documents (all of them when docID is nil,
// otherwise just that one) together with everything that references them without an
// FK cascade: document-scoped authz tuples (the document->tenant edge and guest
// grants), cleanup_queue pairs and sections. Edges cascade via their FK. It returns
// the number of documents deleted. Document delete and tenant delete both use it so
// the two cascades cannot drift.
func purgeDocuments(tx *gorm.DB, tenantID uuid.UUID, docID *uuid.UUID) (int64, error) {
	cond := "tenant_id = ?"
	args := []any{tenantID}
	if docID != nil {
		cond += " AND id = ?"
		args = append(args, *docID)
	}
	ids := "SELECT id FROM documents WHERE " + cond

	// Tuples and queue rows are matched through documents that must still exist, so they go first.
	if err := tx.Exec(
		`DELETE FROM relation_tuples WHERE object_type = ? AND object_id IN (SELECT id::text FROM documents WHERE `+cond+`)`,
		append([]any{authz.TypeDocument}, args...)...).Error; err != nil {
		return 0, fmt.Errorf("delete document tuples: %w", err)
	}
	if err := tx.Exec(
		`DELETE FROM cleanup_queue WHERE doc_a_id IN (`+ids+`) OR doc_b_id IN (`+ids+`)`,
		append(append([]any{}, args...), args...)...).Error; err != nil {
		return 0, fmt.Errorf("delete document cleanup queue: %w", err)
	}
	if err := tx.Exec(`DELETE FROM sections WHERE document_id IN (`+ids+`)`, args...).Error; err != nil {
		return 0, fmt.Errorf("delete document sections: %w", err)
	}
	res := tx.Exec(`DELETE FROM documents WHERE `+cond, args...)
	if res.Error != nil {
		return 0, fmt.Errorf("delete documents: %w", res.Error)
	}
	return res.RowsAffected, nil
}
