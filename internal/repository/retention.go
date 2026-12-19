package repository

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/eliminyro/memory-system/internal/models"
)

// RetentionRepository evicts expired, unpinned documents, reusing the
// delete-document purge cascade (sections + embeddings + FTS + edges).
type RetentionRepository struct {
	db *gorm.DB
}

func NewRetentionRepository(db *gorm.DB) *RetentionRepository {
	return &RetentionRepository{db: db}
}

// RetentionCandidate identifies one document eligible for retention eviction.
type RetentionCandidate struct {
	ID      uuid.UUID
	DocType string
	Path    string
}

// RetentionDeletion records one evicted document; returned so a later phase can
// emit cleanup metrics and count evictions without re-querying.
type RetentionDeletion struct {
	ID      uuid.UUID
	DocType string
	Path    string
}

// BuildRetentionCutoffs derives the per-doc_type eviction window in days
// (expiration_age_days) from the effective policy set. A doc_type with expiration
// disabled (0) or not prunable is omitted, so it is never a candidate.
func BuildRetentionCutoffs(policies map[string]models.EffectivePolicy) map[string]int {
	out := make(map[string]int, len(policies))
	for dt, p := range policies {
		if p.ExpirationAgeDays > 0 && p.Prunable {
			out[dt] = p.ExpirationAgeDays
		}
	}
	return out
}

// BuildArchiveCutoffs derives the per-doc_type archive grace in days
// (expiration_age_days) for NON-prunable types from the effective policy set. A
// type with expiration disabled (0) or prunable is omitted, so it never archives.
func BuildArchiveCutoffs(policies map[string]models.EffectivePolicy) map[string]int {
	out := make(map[string]int, len(policies))
	for dt, p := range policies {
		if p.ExpirationAgeDays > 0 && !p.Prunable {
			out[dt] = p.ExpirationAgeDays
		}
	}
	return out
}

// cutoffValues renders cutoffs with a positive window as a VALUES list of
// (doc_type, days) plus its bind arguments; ok is false when none qualifies.
func cutoffValues(cutoffs map[string]int) (list string, args []any, ok bool) {
	var parts []string
	for docType, days := range cutoffs {
		if days <= 0 {
			continue
		}
		parts = append(parts, "(?::text, ?::int)")
		args = append(args, docType, days)
	}
	return strings.Join(parts, ", "), args, len(parts) > 0
}

// candidateSQL selects a tenant's documents created longer ago than the doc_type
// window — perishables expire from creation, with no grace and no access reprieve —
// excluding pinned and archived docs.
const candidateSQL = `
	SELECT d.id, d.doc_type, d.category, d.subcategory, d.slug
	FROM documents d
	JOIN (VALUES %s) AS c(doc_type, days) ON c.doc_type = d.doc_type
	WHERE d.tenant_id = ?
	  AND d.archived_at IS NULL
	  AND d.pinned = false
	  AND d.created_at < NOW() - make_interval(days => c.days)
	ORDER BY d.created_at ASC
`

// stillCandidateSQL repeats candidateSQL's predicate for one locked document.
const stillCandidateSQL = `
	SELECT count(*) FROM documents d
	WHERE d.id = ? AND d.tenant_id = ? AND d.archived_at IS NULL AND d.pinned = false
	  AND d.created_at < NOW() - make_interval(days => ?)
`

// Candidates returns the tenant's eviction candidates per the created_at predicate.
// cutoffs maps a doc_type to its expiration_age_days (see BuildRetentionCutoffs);
// a doc_type absent from the map is skipped, so expiration=0 types are never touched.
func (r *RetentionRepository) Candidates(ctx context.Context, tenantID uuid.UUID, cutoffs map[string]int) ([]RetentionCandidate, error) {
	type row struct {
		ID          uuid.UUID `gorm:"column:id"`
		DocType     string    `gorm:"column:doc_type"`
		Category    string    `gorm:"column:category"`
		Subcategory *string   `gorm:"column:subcategory"`
		Slug        string    `gorm:"column:slug"`
	}
	list, args, ok := cutoffValues(cutoffs)
	if !ok {
		return nil, nil
	}
	var rows []row
	if err := r.db.WithContext(ctx).Raw(fmt.Sprintf(candidateSQL, list), append(args, tenantID)...).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("retention candidates: %w", err)
	}
	out := make([]RetentionCandidate, 0, len(rows))
	for _, rw := range rows {
		out = append(out, RetentionCandidate{
			ID:      rw.ID,
			DocType: rw.DocType,
			Path:    models.BuildPath(rw.Category, rw.Subcategory, rw.Slug),
		})
	}
	return out, nil
}

// DeleteExpiredCold hard-deletes every candidate via the delete-document purge
// cascade, one transaction each (with its deletion_events audit row) so a failure
// keeps prior evictions. The returned slice feeds later metrics.
func (r *RetentionRepository) DeleteExpiredCold(ctx context.Context, tenantID uuid.UUID, cutoffs map[string]int) ([]RetentionDeletion, error) {
	candidates, err := r.Candidates(ctx, tenantID, cutoffs)
	if err != nil {
		return nil, err
	}
	deleted := make([]RetentionDeletion, 0, len(candidates))
	var failures []error
	for _, c := range candidates {
		evicted, err := r.evict(ctx, tenantID, c, cutoffs[c.DocType])
		if err != nil {
			if ctx.Err() != nil {
				return deleted, ctx.Err()
			}
			// One failing doc must not block the tenant's remaining candidates.
			slog.Warn("retention evict failed; continuing", "tenant_id", tenantID, "path", c.Path, "error", err)
			failures = append(failures, fmt.Errorf("evict %s: %w", c.Path, err))
			continue
		}
		if !evicted {
			continue
		}
		deleted = append(deleted, RetentionDeletion(c))
	}
	// Every candidate failing points at a systemic fault, so surface it.
	if len(failures) > 0 && len(failures) == len(candidates) {
		return deleted, errors.Join(failures...)
	}
	return deleted, nil
}

// evict purges one document and records its deletion in a single transaction,
// reusing the delete-document cascade (sections repo purges embeddings + FTS,
// the documents delete cascades edges via the FK). It returns false when the
// document no longer qualified.
func (r *RetentionRepository) evict(ctx context.Context, tenantID uuid.UUID, c RetentionCandidate, days int) (bool, error) {
	evicted := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Lock first, like every section writer, then re-check candidacy: the doc may
		// be gone, pinned, archived or touched since selection.
		if _, err := NewDocumentRepository(tx).LockByID(ctx, c.ID); err != nil {
			return fmt.Errorf("lock document: %w", err)
		}
		var still int64
		if err := tx.WithContext(ctx).Raw(stillCandidateSQL, c.ID, tenantID, days).Scan(&still).Error; err != nil {
			return fmt.Errorf("recheck candidate: %w", err)
		}
		if still == 0 {
			return nil
		}
		if err := NewSectionRepository(tx).DeleteByDocumentID(ctx, tenantID, c.ID); err != nil {
			return fmt.Errorf("delete sections: %w", err)
		}
		if err := NewDocumentRepository(tx).Delete(ctx, tenantID, c.ID); err != nil {
			return fmt.Errorf("delete document: %w", err)
		}
		event := &models.DeletionEvent{
			TenantID:     tenantID,
			DocumentPath: c.Path,
			DocType:      c.DocType,
			Reason:       models.DeletionReasonRetention,
		}
		if err := tx.WithContext(ctx).Create(event).Error; err != nil {
			return fmt.Errorf("record deletion event: %w", err)
		}
		evicted = true
		return nil
	})
	return evicted, err
}

// ArchiveResult records one archived document; returned so a later phase can count
// archivals without re-querying (the archived gauge surfaces the metric directly).
type ArchiveResult struct {
	ID      uuid.UUID
	DocType string
	Path    string
}

// archiveEligibleCond is the archive predicate over documents aliased d: unarchived,
// unpinned, with at least one section past flagged_at + grace and none fresh. It takes
// two grace-days expressions, spelled graceDays.
const archiveEligibleCond = `d.archived_at IS NULL
	  AND d.pinned = false
	  AND EXISTS (
		SELECT 1 FROM sections s
		WHERE s.document_id = d.id
		  AND s.flagged_at IS NOT NULL
		  AND s.flagged_at + make_interval(days => graceDays) <= NOW()
	  )
	  AND NOT EXISTS (
		SELECT 1 FROM sections s
		WHERE s.document_id = d.id
		  AND (s.flagged_at IS NULL OR s.flagged_at + make_interval(days => graceDays) > NOW())
	  )`

// archiveCandidateSQL selects a tenant's non-prunable docs with no fresh section
// left: every section is flagged and past flagged_at + grace (the EXISTS clause
// requires at least one such section, so a section-less doc is never a candidate).
var archiveCandidateSQL = `
	SELECT d.id, d.doc_type, d.category, d.subcategory, d.slug
	FROM documents d
	JOIN (VALUES %s) AS c(doc_type, days) ON c.doc_type = d.doc_type
	WHERE d.tenant_id = ?
	  AND ` + strings.ReplaceAll(archiveEligibleCond, "graceDays", "c.days") + `
	ORDER BY d.created_at ASC
`

// stillArchivableSQL re-runs the archive predicate for one locked document.
var stillArchivableSQL = `
	SELECT count(*) FROM documents d
	WHERE d.id = ? AND d.tenant_id = ?
	  AND ` + strings.ReplaceAll(archiveEligibleCond, "graceDays", "?") + `
`

// ArchiveCandidates returns the tenant's archive candidates per archiveCandidateSQL.
// cutoffs maps a non-prunable doc_type to its expiration_age_days grace (see
// BuildArchiveCutoffs); a doc_type absent from the map is skipped.
func (r *RetentionRepository) ArchiveCandidates(ctx context.Context, tenantID uuid.UUID, cutoffs map[string]int) ([]ArchiveResult, error) {
	type row struct {
		ID          uuid.UUID `gorm:"column:id"`
		DocType     string    `gorm:"column:doc_type"`
		Category    string    `gorm:"column:category"`
		Subcategory *string   `gorm:"column:subcategory"`
		Slug        string    `gorm:"column:slug"`
	}
	list, args, ok := cutoffValues(cutoffs)
	if !ok {
		return nil, nil
	}
	var rows []row
	if err := r.db.WithContext(ctx).Raw(fmt.Sprintf(archiveCandidateSQL, list), append(args, tenantID)...).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("archive candidates: %w", err)
	}
	out := make([]ArchiveResult, 0, len(rows))
	for _, rw := range rows {
		out = append(out, ArchiveResult{
			ID:      rw.ID,
			DocType: rw.DocType,
			Path:    models.BuildPath(rw.Category, rw.Subcategory, rw.Slug),
		})
	}
	return out, nil
}

// ArchiveExpiredStale archives every candidate via ArchiveByID, best-effort and
// idempotent, one transaction each so a failure keeps prior archivals. The returned
// slice counts docs this call actually archived.
func (r *RetentionRepository) ArchiveExpiredStale(ctx context.Context, tenantID uuid.UUID, cutoffs map[string]int) ([]ArchiveResult, error) {
	candidates, err := r.ArchiveCandidates(ctx, tenantID, cutoffs)
	if err != nil {
		return nil, err
	}
	archived := make([]ArchiveResult, 0, len(candidates))
	var failures []error
	for _, c := range candidates {
		ok, err := r.archiveOne(ctx, tenantID, c, cutoffs[c.DocType])
		if err != nil {
			if ctx.Err() != nil {
				return archived, ctx.Err()
			}
			// One failing doc must not block the tenant's remaining candidates.
			slog.Warn("retention archive failed; continuing", "tenant_id", tenantID, "path", c.Path, "error", err)
			failures = append(failures, fmt.Errorf("archive %s: %w", c.Path, err))
			continue
		}
		if ok {
			archived = append(archived, c)
		}
	}
	// Every candidate failing points at a systemic fault, so surface it.
	if len(failures) > 0 && len(failures) == len(candidates) {
		return archived, errors.Join(failures...)
	}
	return archived, nil
}

// archiveOne archives one document and records a deletion_events audit row (reason
// stale, ArchivedAt set to mark content preserved) in a single transaction. It locks
// the document and re-checks eligibility first, so a doc pinned, re-verified or
// archived since selection is skipped.
func (r *RetentionRepository) archiveOne(ctx context.Context, tenantID uuid.UUID, c ArchiveResult, days int) (bool, error) {
	var archived bool
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := NewDocumentRepository(tx).LockByID(ctx, c.ID); err != nil {
			return fmt.Errorf("lock document: %w", err)
		}
		var still int64
		if err := tx.WithContext(ctx).Raw(stillArchivableSQL, c.ID, tenantID, days, days).Scan(&still).Error; err != nil {
			return fmt.Errorf("recheck candidate: %w", err)
		}
		if still == 0 {
			return nil
		}
		n, aerr := NewDocumentRepository(tx).ArchiveByID(ctx, c.ID, models.ArchiveReasonStale)
		if aerr != nil {
			return fmt.Errorf("archive document: %w", aerr)
		}
		if n == 0 {
			return nil
		}
		now := time.Now()
		event := &models.DeletionEvent{
			TenantID:     tenantID,
			DocumentPath: c.Path,
			DocType:      c.DocType,
			Reason:       models.ArchiveReasonStale,
			ArchivedAt:   &now,
		}
		if err := tx.WithContext(ctx).Create(event).Error; err != nil {
			return fmt.Errorf("record archive event: %w", err)
		}
		archived = true
		return nil
	})
	return archived, err
}

// CandidateFindings shapes the eviction candidates as lint findings for the
// retention dry-run: it runs the candidate SELECT only, never deletes, and is
// independent of the sweep toggle.
func (r *RetentionRepository) CandidateFindings(ctx context.Context, tenantID uuid.UUID, cutoffs map[string]int) ([]LintFinding, error) {
	candidates, err := r.Candidates(ctx, tenantID, cutoffs)
	if err != nil {
		return nil, err
	}
	findings := make([]LintFinding, 0, len(candidates))
	for _, c := range candidates {
		findings = append(findings, LintFinding{
			Check:        "retention_candidate",
			Severity:     LintSeverityWarning,
			DocumentPath: c.Path,
			Message:      fmt.Sprintf("past its %d-day expiration window (doc_type %s); the sweep would evict it", cutoffs[c.DocType], c.DocType),
		})
	}
	return findings, nil
}
