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

type EdgeRepository struct {
	db *gorm.DB
}

func NewEdgeRepository(db *gorm.DB) *EdgeRepository {
	return &EdgeRepository{db: db}
}

// EdgeListItem is one row of ListByDocument: the edge plus the OTHER endpoint's
// identity and archived flag. Direction is relative to the queried document.
type EdgeListItem struct {
	EdgeID                uuid.UUID `json:"edge_id"`
	EdgeType              string    `json:"edge_type"`
	Direction             string    `json:"direction"`
	OtherDocumentID       uuid.UUID `json:"other_document_id"`
	OtherDocumentPath     string    `json:"other_document_path"`
	OtherDocumentTitle    string    `json:"other_document_title"`
	OtherDocumentArchived bool      `json:"other_document_archived"`
	ActorSubject          string    `json:"actor_subject"`
	CreatedAt             time.Time `json:"created_at"`
}

// Create inserts an edge. On a unique-triple conflict it returns the EXISTING
// edge with created=false, so the caller runs no second side effect (idempotent).
func (r *EdgeRepository) Create(ctx context.Context, e *models.Edge) (*models.Edge, bool, error) {
	res := r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "source_document_id"}, {Name: "target_document_id"}, {Name: "edge_type"}},
		DoNothing: true,
	}).Create(e)
	if res.Error != nil {
		return nil, false, fmt.Errorf("create edge: %w", res.Error)
	}
	if res.RowsAffected == 1 {
		return e, true, nil
	}
	existing, err := r.getByTriple(ctx, e.SourceDocumentID, e.TargetDocumentID, e.EdgeType)
	if err != nil {
		return nil, false, err
	}
	return existing, false, nil
}

func (r *EdgeRepository) getByTriple(ctx context.Context, source, target uuid.UUID, edgeType string) (*models.Edge, error) {
	var e models.Edge
	if err := r.db.WithContext(ctx).
		Where("source_document_id = ? AND target_document_id = ? AND edge_type = ?", source, target, edgeType).
		First(&e).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("%w: edge %s->%s (%s)", apperr.ErrNotFound, source, target, edgeType)
		}
		return nil, err
	}
	return &e, nil
}

func (r *EdgeRepository) GetByID(ctx context.Context, id uuid.UUID) (*models.Edge, error) {
	var e models.Edge
	if err := r.db.WithContext(ctx).First(&e, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("%w: edge %s", apperr.ErrNotFound, id)
		}
		return nil, err
	}
	return &e, nil
}

// Delete removes one edge by id, returning rows-affected so the caller maps
// 0 -> ErrNotFound. Deleting a supersedes edge does NOT un-archive its target.
func (r *EdgeRepository) Delete(ctx context.Context, id uuid.UUID) (int64, error) {
	res := r.db.WithContext(ctx).Delete(&models.Edge{}, id)
	return res.RowsAffected, res.Error
}

// ListByDocument returns docID's edges (both directions) with the other endpoint's
// identity, but only when that endpoint's tenant is in readTenants — an out-of-scope
// sibling is omitted, not leaked. No archived_at filter: in-scope archived endpoints show.
func (r *EdgeRepository) ListByDocument(ctx context.Context, docID uuid.UUID, readTenants []uuid.UUID) ([]EdgeListItem, error) {
	const sql = `
		SELECT e.id AS edge_id, e.edge_type, 'outgoing' AS direction,
		       e.target_document_id AS other_document_id,
		       d.category || '/' || COALESCE(d.subcategory || '/', '') || d.slug AS other_document_path,
		       COALESCE(d.title, '') AS other_document_title,
		       (d.archived_at IS NOT NULL) AS other_document_archived,
		       e.actor_subject, e.created_at
		FROM document_edges e
		LEFT JOIN documents d ON d.id = e.target_document_id
		WHERE e.source_document_id = ?
		  AND (d.id IS NULL OR d.tenant_id IN ?)
		UNION ALL
		SELECT e.id AS edge_id, e.edge_type, 'incoming' AS direction,
		       e.source_document_id AS other_document_id,
		       d.category || '/' || COALESCE(d.subcategory || '/', '') || d.slug AS other_document_path,
		       COALESCE(d.title, '') AS other_document_title,
		       (d.archived_at IS NOT NULL) AS other_document_archived,
		       e.actor_subject, e.created_at
		FROM document_edges e
		LEFT JOIN documents d ON d.id = e.source_document_id
		WHERE e.target_document_id = ?
		  AND (d.id IS NULL OR d.tenant_id IN ?)
		ORDER BY created_at DESC
	`
	var items []EdgeListItem
	if err := r.db.WithContext(ctx).Raw(sql, docID, readTenants, docID, readTenants).Scan(&items).Error; err != nil {
		return nil, fmt.Errorf("list edges by document: %w", err)
	}
	return items, nil
}

// ListIncomingByType returns the source document IDs of edges of edgeType pointing
// AT targetID, scoped to sources whose tenant is in readTenants (mirrors
// ListByDocument's scoping so an out-of-scope dependent is omitted, not leaked).
func (r *EdgeRepository) ListIncomingByType(ctx context.Context, targetID uuid.UUID, edgeType string, readTenants []uuid.UUID) ([]uuid.UUID, error) {
	const sql = `
		SELECT e.source_document_id
		FROM document_edges e
		JOIN documents d ON d.id = e.source_document_id
		WHERE e.target_document_id = ?
		  AND e.edge_type = ?
		  AND d.tenant_id IN ?
	`
	var ids []uuid.UUID
	if err := r.db.WithContext(ctx).Raw(sql, targetID, edgeType, readTenants).Scan(&ids).Error; err != nil {
		return nil, fmt.Errorf("list incoming edges by type: %w", err)
	}
	return ids, nil
}

// OutgoingEdgeItem is one outgoing edge of SourceDocumentID, shaped like the
// outgoing rows of ListByDocument.
type OutgoingEdgeItem struct {
	SourceDocumentID uuid.UUID
	EdgeListItem
}

// ListOutgoingByType returns, for every docID in one query, its outgoing edges of
// edgeType whose target is gone or in readTenants (same scoping as ListByDocument).
func (r *EdgeRepository) ListOutgoingByType(ctx context.Context, docIDs []uuid.UUID, edgeType string, readTenants []uuid.UUID) (map[uuid.UUID][]EdgeListItem, error) {
	out := make(map[uuid.UUID][]EdgeListItem, len(docIDs))
	if len(docIDs) == 0 {
		return out, nil
	}
	const sql = `
		SELECT e.source_document_id,
		       e.id AS edge_id, e.edge_type, 'outgoing' AS direction,
		       e.target_document_id AS other_document_id,
		       d.category || '/' || COALESCE(d.subcategory || '/', '') || d.slug AS other_document_path,
		       COALESCE(d.title, '') AS other_document_title,
		       (d.archived_at IS NOT NULL) AS other_document_archived,
		       e.actor_subject, e.created_at
		FROM document_edges e
		LEFT JOIN documents d ON d.id = e.target_document_id
		WHERE e.source_document_id IN ?
		  AND e.edge_type = ?
		  AND (d.id IS NULL OR d.tenant_id IN ?)
		ORDER BY e.created_at DESC
	`
	var rows []OutgoingEdgeItem
	if err := r.db.WithContext(ctx).Raw(sql, docIDs, edgeType, readTenants).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("list outgoing edges by type: %w", err)
	}
	for _, row := range rows {
		out[row.SourceDocumentID] = append(out[row.SourceDocumentID], row.EdgeListItem)
	}
	return out, nil
}

// ChainRef is one prior document in a continues_from chain.
type ChainRef struct {
	ID       uuid.UUID
	Path     string
	Title    string
	Archived bool
}

// ContinuesFromChain follows the newest outgoing continues_from edge from startID
// in one recursive query, up to maxRefs steps, stopping at a cycle or when the
// next target is outside readTenants.
func (r *EdgeRepository) ContinuesFromChain(ctx context.Context, startID uuid.UUID, maxRefs int, readTenants []uuid.UUID) ([]ChainRef, error) {
	if maxRefs <= 0 {
		return nil, nil
	}
	const sql = `
		WITH RECURSIVE chain(step, doc_id, seen) AS (
			SELECT 0, ?::uuid, ARRAY[?::uuid]
			UNION ALL
			SELECT c.step + 1, nxt.target_document_id, c.seen || nxt.target_document_id
			FROM chain c
			CROSS JOIN LATERAL (
				SELECT e.target_document_id
				FROM document_edges e
				LEFT JOIN documents d ON d.id = e.target_document_id
				WHERE e.source_document_id = c.doc_id
				  AND e.edge_type = ?
				  AND (d.id IS NULL OR d.tenant_id IN ?)
				ORDER BY e.created_at DESC, e.id
				LIMIT 1
			) nxt
			WHERE c.step < ? AND NOT (nxt.target_document_id = ANY(c.seen))
		)
		SELECT c.doc_id AS id,
		       d.category || '/' || COALESCE(d.subcategory || '/', '') || d.slug AS path,
		       COALESCE(d.title, '') AS title,
		       (d.archived_at IS NOT NULL) AS archived
		FROM chain c
		LEFT JOIN documents d ON d.id = c.doc_id
		WHERE c.step > 0
		ORDER BY c.step
	`
	var refs []ChainRef
	if err := r.db.WithContext(ctx).Raw(sql, startID, startID, models.EdgeContinuesFrom, readTenants, maxRefs).Scan(&refs).Error; err != nil {
		return nil, fmt.Errorf("continues_from chain: %w", err)
	}
	return refs, nil
}
