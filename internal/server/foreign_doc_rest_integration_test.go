//go:build integration

package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/authzseed"
	"github.com/eliminyro/memory-system/internal/models"
)

type foreignDocFixture struct {
	f                *writeAPIFixture
	callerCtx        context.Context
	subj             string
	docID, secID     uuid.UUID
	tenantA, tenantB uuid.UUID
}

// newForeignDocFixture seeds a document in tenant B and a caller who is a member
// of tenant A only.
func newForeignDocFixture(t *testing.T) *foreignDocFixture {
	t.Helper()
	f := newWriteAPIFixture(t)
	a, err := f.svc.CreateTenant(f.adminCtx, "fa-"+uuid.NewString(), "", models.TenantTypeShared)
	require.NoError(t, err)
	b, err := f.svc.CreateTenant(f.adminCtx, "fb-"+uuid.NewString(), "", models.TenantTypeShared)
	require.NoError(t, err)
	subj, owner := "a-"+uuid.NewString(), "b-"+uuid.NewString()
	require.NoError(t, f.store.Write(context.Background(), authzseed.TenantMember(a.ID, subj)))
	require.NoError(t, f.store.Write(context.Background(), authzseed.TenantMember(b.ID, owner)))

	res, err := f.svc.StoreDocument(userCtx(b.ID, owner), "learnings", nil, "foreign-"+uuid.NewString(),
		"# Foreign\n\n## H\nforeign body", true, "seed", nil, nil)
	require.NoError(t, err)
	return &foreignDocFixture{
		f: f, callerCtx: userCtx(a.ID, subj), subj: subj,
		docID: res.Document.ID, secID: res.Document.Sections[0].ID,
		tenantA: a.ID, tenantB: b.ID,
	}
}

// snapshot returns the document title and first section body as the owner tenant's
// admin reads them.
func (x *foreignDocFixture) snapshot(t *testing.T) (string, string) {
	t.Helper()
	got, err := x.f.svc.GetDocumentByID(adminReqCtx(x.tenantB), x.docID, false, "", nil)
	require.NoError(t, err)
	return got.Title, got.Sections[0].Content
}

func (x *foreignDocFixture) do(method, path string, payload any) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	x.f.h.mux().ServeHTTP(rec, ctxJSONReq(method, path, x.callerCtx, payload))
	return rec
}

// Catches: a REST read or mutation of a document the caller cannot read answering
// 403 or 200 instead of 404 (existence leak) or actually changing the document.
func TestREST_ForeignDocumentIsNotFound(t *testing.T) {
	x := newForeignDocFixture(t)
	title, body := x.snapshot(t)
	doc := "/documents/" + x.docID.String()
	sec := "/sections/" + x.secID.String()
	cases := []struct {
		name, method, path string
		body               any
	}{
		{"get", http.MethodGet, doc, nil},
		{"history", http.MethodGet, doc + "/history", nil},
		{"get with tenant filter", http.MethodGet, doc + "?tenant_id=" + x.tenantB.String(), nil},
		{"patch document", http.MethodPatch, doc, map[string]string{"title": "pwned"}},
		{"delete document", http.MethodDelete, doc, nil},
		{"patch section", http.MethodPatch, sec, map[string]string{"content": "pwned"}},
		{"verify section", http.MethodPost, sec + "/verify", nil},
		{"delete section", http.MethodDelete, sec, nil},
		{"create edge", http.MethodPost, doc + "/edges", map[string]string{"target_document_id": uuid.NewString(), "edge_type": models.EdgeSupersedes}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := x.do(c.method, c.path, c.body)
			require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
		})
	}

	// The document is unchanged.
	title2, body2 := x.snapshot(t)
	require.Equal(t, title, title2)
	require.Equal(t, body, body2)
}

// Catches: a viewer-only document grant allowing REST edits (403 expected), or the
// grant failing to give the read it promises.
func TestREST_ViewerGrantReadsButCannotMutate(t *testing.T) {
	x := newForeignDocFixture(t)
	require.NoError(t, x.f.store.Write(context.Background(), authzseed.DocumentViewer(x.docID, x.subj)))
	title, body := x.snapshot(t)
	doc := "/documents/" + x.docID.String()
	sec := "/sections/" + x.secID.String()

	require.Equal(t, http.StatusOK, x.do(http.MethodGet, doc, nil).Code)
	require.Equal(t, http.StatusForbidden, x.do(http.MethodPatch, doc, map[string]string{"title": "pwned"}).Code)
	require.Equal(t, http.StatusForbidden, x.do(http.MethodPatch, sec, map[string]string{"content": "pwned"}).Code)
	require.Equal(t, http.StatusForbidden, x.do(http.MethodPost, sec+"/verify", nil).Code)

	title2, body2 := x.snapshot(t)
	require.Equal(t, title, title2)
	require.Equal(t, body, body2)
}
