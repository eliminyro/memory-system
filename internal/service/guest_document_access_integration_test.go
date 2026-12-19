//go:build integration

package service_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/authzseed"
	apperr "github.com/eliminyro/memory-system/internal/errors"
	"github.com/eliminyro/memory-system/internal/service"
)

// TestGuestDocumentAccess covers per-document viewer/editor grants end to end:
// reads by path, by id, in search and in listings, the write limits per role,
// and revocation.
func TestGuestDocumentAccess(t *testing.T) {
	f := newAuthzFixture(t)
	token := "guesttok" + uuid.NewString()[:8]
	slug := "guest-" + uuid.NewString()
	ownerCtx := ctxFor(f.tenantB, f.subjB)
	shared, err := f.svc.StoreDocument(ownerCtx, "learnings", nil, slug, "# Shared\n\n## H\n"+token+" shared body", true, "seed", nil, nil)
	require.NoError(t, err)
	hidden, err := f.svc.StoreDocument(ownerCtx, "learnings", nil, "hidden-"+uuid.NewString(), "# Hidden\n\n## H\n"+token+" hidden body", true, "seed", nil, nil)
	require.NoError(t, err)

	guestCtx := ctxFor(f.tenantA, f.subjA) // member of A only
	sharedID, hiddenID := shared.Document.ID, hidden.Document.ID

	_, err = f.svc.GetDocument(guestCtx, "learnings", nil, slug, false, "", nil)
	require.ErrorIs(t, err, apperr.ErrNotFound, "no grant, no access")

	viewer := authzseed.DocumentViewer(sharedID, f.subjA)
	require.NoError(t, f.store.Write(guestCtx, viewer))

	byPath, err := f.svc.GetDocument(guestCtx, "learnings", nil, slug, false, "", nil)
	require.NoError(t, err)
	require.Equal(t, sharedID, byPath.ID)
	require.Equal(t, f.tenantB, byPath.TenantID)
	require.NotEmpty(t, byPath.TenantName, "labelled with its owning tenant")

	byID, err := f.svc.GetDocumentByID(guestCtx, sharedID, false, "", nil)
	require.NoError(t, err)
	require.Equal(t, sharedID, byID.ID)

	results, err := f.svc.Search(guestCtx, token, nil, nil, nil, 20, false, "", nil, true, false)
	require.NoError(t, err)
	var foundShared bool
	for _, r := range results {
		require.NotEqual(t, hiddenID, r.DocumentID, "ungranted doc in the owner tenant stays invisible")
		foundShared = foundShared || r.DocumentID == sharedID
	}
	require.True(t, foundShared, "search finds the granted doc")

	docs, err := f.svc.ListDocuments(guestCtx, nil, nil, nil, service.ListOptions{})
	require.NoError(t, err)
	var listed []uuid.UUID
	for _, d := range docs {
		listed = append(listed, d.ID)
	}
	require.Contains(t, listed, sharedID)
	require.NotContains(t, listed, hiddenID)

	_, err = f.svc.GetDocumentByID(guestCtx, hiddenID, false, "", nil)
	require.ErrorIs(t, err, apperr.ErrNotFound, "grant covers one document only")

	// A viewer cannot write; an editor can.
	sec := byID.Sections[0].ID
	edited := "edited " + token
	_, err = f.svc.UpdateSection(guestCtx, sec, &edited, nil, false, nil)
	require.ErrorIs(t, err, apperr.ErrForbidden)
	require.ErrorIs(t, f.svc.MarkVerified(guestCtx, sec, nil), apperr.ErrForbidden, "a viewer cannot verify")

	require.NoError(t, f.store.Write(guestCtx, authzseed.DocumentEditor(sharedID, f.subjA)))
	_, err = f.svc.UpdateSection(guestCtx, sec, &edited, nil, false, nil)
	require.NoError(t, err)
	require.ErrorIs(t, f.svc.DeleteSection(guestCtx, sec, nil), apperr.ErrNotFound, "an editor cannot delete sections")
	require.ErrorIs(t, f.svc.DeleteDocument(guestCtx, "learnings", nil, slug, nil), apperr.ErrNotFound, "an editor cannot delete the document")

	// A guest read of a prunable doc must not list the owner's other expiring docs.
	jSlug, jSibling := "2026-03-01", "2026-03-02"
	journal, err := f.svc.StoreDocument(ownerCtx, "journal", nil, jSlug, "## H\nshared journal", false, "", nil, nil)
	require.NoError(t, err)
	sibling, err := f.svc.StoreDocument(ownerCtx, "journal", nil, jSibling, "## H\nsibling journal", false, "", nil, nil)
	require.NoError(t, err)
	backdateCreated(t, f, sibling.Document.ID, 25)
	require.NoError(t, f.store.Write(guestCtx, authzseed.DocumentViewer(journal.Document.ID, f.subjA)))
	jview, err := f.svc.GetDocument(guestCtx, "journal", nil, jSlug, false, "", nil)
	require.NoError(t, err)
	require.Equal(t, journal.Document.ID, jview.ID)
	require.Empty(t, jview.TypeExpiringSoon, "owner's sibling paths must not leak to a guest")

	// Revoking both grants removes access.
	require.NoError(t, f.store.Delete(guestCtx, viewer))
	require.NoError(t, f.store.Delete(guestCtx, authzseed.DocumentEditor(sharedID, f.subjA)))
	_, err = f.svc.GetDocumentByID(guestCtx, sharedID, false, "", nil)
	require.ErrorIs(t, err, apperr.ErrNotFound)
	_, err = f.svc.GetDocument(guestCtx, "learnings", nil, slug, false, "", nil)
	require.ErrorIs(t, err, apperr.ErrNotFound)
}

// TestGuestDocumentAccess_OwnDocWinsOnPathCollision: when the guest's own tenant
// holds a document at the same path as the shared one, the own document wins.
func TestGuestDocumentAccess_OwnDocWinsOnPathCollision(t *testing.T) {
	f := newAuthzFixture(t)
	slug := "collide-" + uuid.NewString()
	shared, err := f.svc.StoreDocument(ctxFor(f.tenantB, f.subjB), "learnings", nil, slug, "# T\n\n## H\nshared", true, "seed", nil, nil)
	require.NoError(t, err)
	own, err := f.svc.StoreDocument(ctxFor(f.tenantA, f.subjA), "learnings", nil, slug, "# T\n\n## H\nown", true, "seed", nil, nil)
	require.NoError(t, err)
	require.NoError(t, f.store.Write(ctxFor(f.tenantA, f.subjA), authzseed.DocumentViewer(shared.Document.ID, f.subjA)))

	got, err := f.svc.GetDocument(ctxFor(f.tenantA, f.subjA), "learnings", nil, slug, false, "", nil)
	require.NoError(t, err)
	require.Equal(t, own.Document.ID, got.ID)
}
