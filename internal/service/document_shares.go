package service

import (
	"context"
	"sort"

	"github.com/google/uuid"

	"github.com/eliminyro/memory-system/internal/authz"
)

// DocumentShare is one document with its per-document guest grants, one entry per
// grantee at their strongest relation.
type DocumentShare struct {
	DocumentID  uuid.UUID    `json:"document_id"`
	TenantID    uuid.UUID    `json:"tenant_id"`
	Category    string       `json:"category"`
	Subcategory *string      `json:"subcategory,omitempty"`
	Slug        string       `json:"slug"`
	Title       string       `json:"title"`
	Grants      []ShareGrant `json:"grants"`
}

// ShareGrant is one grantee at their strongest relation; Relations lists every
// relation held, so a revoke can remove them all.
type ShareGrant struct {
	Grant
	Relations []string `json:"relations"`
}

// shareRow is one guest tuple joined to its document.
type shareRow struct {
	ID          uuid.UUID
	TenantID    uuid.UUID
	Category    string
	Subcategory *string
	Slug        string
	Title       string
	SubjectID   string
	Relation    string
}

// ListOutgoingDocumentShares lists the per-document guest grants on documents in
// every tenant the caller manages (owner of a personal tenant, manager or admin of
// a shared one), in one pass. Public wildcard grants are excluded.
func (s *MemoryService) ListOutgoingDocumentShares(ctx context.Context) ([]DocumentShare, error) {
	if s.authz == nil {
		return []DocumentShare{}, nil
	}
	managed, err := s.WritableTenants(ctx)
	if err != nil {
		return nil, err
	}
	if len(managed) == 0 {
		return []DocumentShare{}, nil
	}
	tenantIDs := make([]uuid.UUID, len(managed))
	for i, m := range managed {
		tenantIDs[i] = m.Tenant.ID
	}
	var rows []shareRow
	err = s.db.WithContext(ctx).Raw(`
		SELECT d.id, d.tenant_id, d.category, d.subcategory, d.slug, d.title, rt.subject_id, rt.relation
		FROM relation_tuples rt
		JOIN documents d ON d.id::text = rt.object_id
		WHERE rt.object_type = ? AND rt.relation IN (?, ?)
		  AND rt.subject_type = ? AND rt.subject_relation = '' AND rt.subject_id <> ?
		  AND d.tenant_id IN ? AND d.archived_at IS NULL`,
		authz.TypeDocument, authz.RelViewer, authz.RelEditor, authz.TypeUser, authz.Wildcard, tenantIDs,
	).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.SubjectID
	}
	emails, err := s.subjectEmails(ctx, ids)
	if err != nil {
		return nil, err
	}
	return groupDocumentShares(rows, emails), nil
}

// groupDocumentShares folds tuple rows into one entry per document, one grant per
// grantee (editor beats viewer). Subjects without an email (stale users, service
// principals) are skipped, as in listGrants.
func groupDocumentShares(rows []shareRow, emails map[string]string) []DocumentShare {
	byDoc := make(map[uuid.UUID]*DocumentShare)
	idx := make(map[uuid.UUID]map[string]int)
	for _, r := range rows {
		email, ok := emails[r.SubjectID]
		if !ok {
			continue
		}
		d, ok := byDoc[r.ID]
		if !ok {
			d = &DocumentShare{DocumentID: r.ID, TenantID: r.TenantID, Category: r.Category,
				Subcategory: r.Subcategory, Slug: r.Slug, Title: r.Title, Grants: []ShareGrant{}}
			byDoc[r.ID] = d
			idx[r.ID] = map[string]int{}
		}
		if i, seen := idx[r.ID][r.SubjectID]; seen {
			g := &d.Grants[i]
			g.Relations = append(g.Relations, r.Relation)
			if r.Relation == authz.RelEditor {
				g.Relation = authz.RelEditor
			}
			continue
		}
		idx[r.ID][r.SubjectID] = len(d.Grants)
		d.Grants = append(d.Grants, ShareGrant{
			Grant:     Grant{Email: email, SubjectID: r.SubjectID, Relation: r.Relation},
			Relations: []string{r.Relation},
		})
	}
	out := make([]DocumentShare, 0, len(byDoc))
	for _, d := range byDoc {
		sort.Slice(d.Grants, func(i, j int) bool { return d.Grants[i].Email < d.Grants[j].Email })
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Category != b.Category {
			return a.Category < b.Category
		}
		if a.Slug != b.Slug {
			return a.Slug < b.Slug
		}
		return a.DocumentID.String() < b.DocumentID.String()
	})
	return out
}
