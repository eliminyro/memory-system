package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/eliminyro/memory-system/internal/authz"
	apperr "github.com/eliminyro/memory-system/internal/errors"
	"github.com/eliminyro/memory-system/internal/models"
	"github.com/eliminyro/memory-system/internal/paging"
	"github.com/eliminyro/memory-system/internal/repository"
)

// GetCleanupQueue returns unresolved cleanup queue entries for the tenant.
// When includeResolved is true, all rows are returned (most recent first).
func (s *MemoryService) GetCleanupQueue(ctx context.Context, limit int, includeResolved bool, overrideID *uuid.UUID) ([]models.CleanupQueue, error) {
	tid, err := s.resolveTenant(ctx, overrideID)
	if err != nil {
		return nil, err
	}
	if s.cleanup == nil {
		return nil, fmt.Errorf("%w: cleanup queue not wired", apperr.ErrInvalidInput)
	}
	limit = paging.Clamp(limit, paging.DefaultList)
	if includeResolved {
		return s.cleanup.ListAll(ctx, tid, limit)
	}
	return s.cleanup.ListPending(ctx, tid, limit)
}

// MarkCleanupDone resolves a queue entry; mergedInto records the survivor when
// resolution is "merged". Editor Check on the referenced doc (finding #17):
// denies resolving a common-pool/cross-tenant entry without the write right.
func (s *MemoryService) MarkCleanupDone(ctx context.Context, queueID uuid.UUID, resolution, note string, mergedInto *uuid.UUID, overrideID *uuid.UUID) error {
	tid, err := s.resolveTenant(ctx, overrideID)
	if err != nil {
		return err
	}
	if s.cleanup == nil {
		return fmt.Errorf("%w: cleanup queue not wired", apperr.ErrInvalidInput)
	}
	switch resolution {
	case models.CleanupResolutionMerged, models.CleanupResolutionIgnored, models.CleanupResolutionFalsePositive:
	default:
		return fmt.Errorf("%w: resolution must be merged, ignored, or false_positive", apperr.ErrInvalidInput)
	}
	entry, err := s.cleanup.GetByID(ctx, tid, queueID)
	if err != nil {
		return err
	}
	if !s.authorize(ctx, authz.TypeDocument, entry.DocAID.String(), authz.RelEditor) {
		return fmt.Errorf("%w: not authorized to resolve cleanup entry %s", apperr.ErrForbidden, queueID)
	}
	return s.cleanup.Resolve(ctx, tid, queueID, resolution, note, mergedInto)
}

// MergeResult holds the surviving doc's post-merge view.
type MergeResult struct {
	Winner *DocumentView `json:"winner"`
}

// MergeDocuments moves the sections in sections_to_keep (in the caller's desired
// final order) into the winner, deletes the rest, and deletes the loser. A keep
// ID not belonging to winner or loser rejects the whole operation. The caller
// needs the tenant manager role and editor access on both documents; the merge is recorded in mutation
// history (winner as an overwrite, loser as a document delete).
func (s *MemoryService) MergeDocuments(
	ctx context.Context,
	winnerID, loserID uuid.UUID,
	sectionsToKeep []uuid.UUID,
	overrideID *uuid.UUID,
) (*MergeResult, error) {
	if winnerID == loserID {
		return nil, fmt.Errorf("%w: winner and loser must differ", apperr.ErrInvalidInput)
	}
	if len(sectionsToKeep) == 0 {
		return nil, fmt.Errorf("%w: sections_to_keep is required", apperr.ErrInvalidInput)
	}

	// Merging deletes a document, so it takes the same manager floor as delete.
	tid, err := s.resolveTenant(ctx, overrideID)
	if err != nil {
		return nil, err
	}
	if !s.CanManageTenant(ctx, tid) {
		return nil, s.denyTenant(ctx, tid, fmt.Sprintf("manager access required on tenant %s", tid))
	}

	// Dedup while preserving order.
	seen := make(map[uuid.UUID]struct{}, len(sectionsToKeep))
	ordered := make([]uuid.UUID, 0, len(sectionsToKeep))
	for _, id := range sectionsToKeep {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ordered = append(ordered, id)
	}

	// Read before the tx: inside it this would take a second pool connection.
	recordHistory := s.historyEnabledFor(ctx, tid)
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		txDocs := repository.NewDocumentRepository(tx)

		// Verify both docs through the tenant-scoped read before locking anything.
		for _, id := range []uuid.UUID{winnerID, loserID} {
			d, err := txDocs.GetByID(ctx, repository.ReadTenants(tid), id)
			if err != nil {
				return fmt.Errorf("load document %s: %w", id, err)
			}
			if d.TenantID != tid {
				return fmt.Errorf("%w: cannot merge across tenants", apperr.ErrInvalidInput)
			}
			if !s.isAdmin(ctx) && !s.authorize(ctx, authz.TypeDocument, id.String(), authz.RelEditor) {
				return s.denyDocument(ctx, id, fmt.Sprintf("editor access required on document %s", id))
			}
		}

		// Lock both docs so the merge serializes with put_section / update_section,
		// then re-read: either may have been deleted or archived while waiting.
		if err := lockDocumentsAscending(ctx, txDocs, winnerID, loserID); err != nil {
			return err
		}
		locked := make(map[uuid.UUID]*models.Document, 2)
		for _, id := range []uuid.UUID{winnerID, loserID} {
			d, err := txDocs.GetByID(ctx, repository.ReadTenants(tid), id)
			if err != nil {
				return fmt.Errorf("load document %s: %w", id, err)
			}
			locked[id] = d
		}

		// Map each section to its owning doc.
		ownership := map[uuid.UUID]uuid.UUID{}
		var allSections []models.Section
		if err := tx.Where("document_id IN ?", []uuid.UUID{winnerID, loserID}).Find(&allSections).Error; err != nil {
			return fmt.Errorf("load sections: %w", err)
		}
		for _, sec := range allSections {
			ownership[sec.ID] = sec.DocumentID
		}

		// Validate every keep ID belongs to one of the two docs.
		for _, id := range ordered {
			owner, ok := ownership[id]
			if !ok || (owner != winnerID && owner != loserID) {
				return fmt.Errorf("%w: section %s not in winner or loser", apperr.ErrInvalidInput, id)
			}
		}

		// Move kept sections into the winner and renumber them in ONE statement (CASE
		// per id); placeholders are cast because untyped THEN values infer as text.
		var ordinalCase strings.Builder
		ordinalCase.WriteString("CASE id")
		caseArgs := make([]any, 0, len(ordered)*2)
		for i, id := range ordered {
			ordinalCase.WriteString(" WHEN ?::uuid THEN ?::bigint")
			caseArgs = append(caseArgs, id, i)
		}
		ordinalCase.WriteString(" END")
		if err := tx.Model(&models.Section{}).
			Where("id IN ?", ordered).
			Updates(map[string]any{
				"document_id": winnerID,
				"ordinal":     gorm.Expr(ordinalCase.String(), caseArgs...),
			}).Error; err != nil {
			return fmt.Errorf("reassign kept sections: %w", err)
		}

		// Delete sections that weren't kept.
		if err := tx.Where("document_id IN ? AND id NOT IN ?", []uuid.UUID{winnerID, loserID}, ordered).
			Delete(&models.Section{}).Error; err != nil {
			return fmt.Errorf("delete dropped sections: %w", err)
		}

		// Delete the loser document; its sections were reassigned or deleted above.
		if err := txDocs.Delete(ctx, tid, loserID); err != nil {
			return fmt.Errorf("delete loser doc: %w", err)
		}

		if recordHistory {
			subj, email := s.actorFields(ctx)
			for _, ev := range []struct {
				doc *models.Document
				op  string
			}{
				{locked[winnerID], models.MutationOpOverwrite},
				{locked[loserID], models.MutationOpDeleteDocument},
			} {
				s.logMutationTx(ctx, tx, repository.MutationEvent{
					TenantID:     tid,
					DocumentID:   ev.doc.ID,
					DocumentPath: ev.doc.Path(),
					OpType:       ev.op,
					ActorSubject: subj,
					ActorEmail:   email,
					Before:       docBeforeSnapshot(ev.doc),
				})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Reload the winner for the response.
	postMerge, err := s.docs.GetByID(ctx, repository.ReadTenants(tid), winnerID)
	if err != nil {
		return nil, fmt.Errorf("reload winner: %w", err)
	}
	view, err := buildDocumentView(s.thresholds, postMerge)
	if err != nil {
		return nil, err
	}
	return &MergeResult{Winner: &view}, nil
}
