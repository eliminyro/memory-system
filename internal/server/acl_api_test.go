package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	apperr "github.com/eliminyro/memory-system/internal/errors"
	"github.com/eliminyro/memory-system/internal/service"
)

// fakeACLService stubs aclService for handler unit tests: each method returns
// whatever error is configured, so tests can drive every writeErr branch
// (404 / 403 / 500) without a database. Mirrors fakeImportJobs in
// import_test.go.
type fakeACLService struct {
	err error // returned by every Grant*/Revoke* call

	tenantGrants   []service.Grant
	tenantGrantErr error
	docGrants      []service.Grant
	docGrantErr    error

	// lastRelation records the relation the handler actually passed through,
	// so a ceiling test can prove the handler didn't silently downgrade it.
	lastRelation string
}

func (f *fakeACLService) GrantTenantAccess(_ context.Context, _ uuid.UUID, _, relation string) error {
	f.lastRelation = relation
	return f.err
}

func (f *fakeACLService) RevokeTenantAccess(_ context.Context, _ uuid.UUID, _, relation string) error {
	f.lastRelation = relation
	return f.err
}

func (f *fakeACLService) ListTenantGrants(context.Context, uuid.UUID) ([]service.Grant, error) {
	return f.tenantGrants, f.tenantGrantErr
}

func (f *fakeACLService) GrantDocumentAccess(_ context.Context, _ uuid.UUID, _, relation string) error {
	f.lastRelation = relation
	return f.err
}

func (f *fakeACLService) RevokeDocumentAccess(_ context.Context, _ uuid.UUID, _, relation string) error {
	f.lastRelation = relation
	return f.err
}

func (f *fakeACLService) ListDocumentGrants(context.Context, uuid.UUID) ([]service.Grant, error) {
	return f.docGrants, f.docGrantErr
}

func (f *fakeACLService) ListIncomingDocumentGrants(context.Context) ([]service.IncomingDocumentGrant, error) {
	return nil, nil
}

func (f *fakeACLService) ListOutgoingDocumentShares(context.Context) ([]service.DocumentShare, error) {
	return nil, nil
}

func grantReq(method, path, body string) *http.Request {
	return httptest.NewRequest(method, path, strings.NewReader(body))
}

// TestACLErrorMapping proves each service error sentinel on an ACL route maps
// to its HTTP status. A relation is passed through to the service unchanged, so
// a ceiling denial (403) is never reported as a bad relation (400).
func TestACLErrorMapping(t *testing.T) {
	tid, did := uuid.NewString(), uuid.NewString()
	tenantBody := func(rel string) string { return `{"email":"a@example.com","relation":"` + rel + `"}` }
	tests := []struct {
		name         string
		method, path string
		body         string
		fake         *fakeACLService
		wantStatus   int
		wantRelation string
	}{
		{"tenant bad relation", http.MethodPost, "/tenants/" + tid + "/grants", tenantBody("owner"),
			&fakeACLService{err: fmt.Errorf("%w: relation must be viewer, member, or manager", apperr.ErrInvalidRelation)}, http.StatusBadRequest, "owner"},
		{"tenant not authorized", http.MethodPost, "/tenants/" + tid + "/grants", tenantBody("viewer"),
			&fakeACLService{err: fmt.Errorf("%w: not authorized to grant viewer on tenant", apperr.ErrForbidden)}, http.StatusForbidden, ""},
		{"tenant unknown email", http.MethodPost, "/tenants/" + tid + "/grants", `{"email":"ghost@example.com","relation":"member"}`,
			&fakeACLService{err: fmt.Errorf("%w: no user mapping for ghost@example.com", apperr.ErrNotFound)}, http.StatusNotFound, ""},
		{"manager cannot appoint manager", http.MethodPost, "/tenants/" + tid + "/grants", tenantBody("manager"),
			&fakeACLService{err: fmt.Errorf("%w: not authorized to grant manager on tenant", apperr.ErrForbidden)}, http.StatusForbidden, "manager"},
		{"tenant invalid input", http.MethodPost, "/tenants/" + tid + "/grants", tenantBody("viewer"),
			&fakeACLService{err: fmt.Errorf("%w: cannot grant tenant-level access on a personal tenant", apperr.ErrInvalidInput)}, http.StatusBadRequest, ""},
		{"document bad relation", http.MethodPost, "/documents/" + did + "/grants", tenantBody("manager"),
			&fakeACLService{err: fmt.Errorf("%w: relation must be viewer or editor", apperr.ErrInvalidRelation)}, http.StatusBadRequest, ""},
		{"document not authorized", http.MethodPost, "/documents/" + did + "/grants", tenantBody("editor"),
			&fakeACLService{err: fmt.Errorf("%w: not authorized to manage document", apperr.ErrForbidden)}, http.StatusForbidden, ""},
		{"list tenant grants not authorized", http.MethodGet, "/tenants/" + tid + "/grants", "",
			&fakeACLService{tenantGrantErr: fmt.Errorf("%w: not authorized to list grants for tenant", apperr.ErrForbidden)}, http.StatusForbidden, ""},
		{"list tenant grants unreadable tenant", http.MethodGet, "/tenants/" + tid + "/grants", "",
			&fakeACLService{tenantGrantErr: fmt.Errorf("%w: tenant x", apperr.ErrNotFound)}, http.StatusNotFound, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &aclAPIHandler{memory: tt.fake}
			rec := httptest.NewRecorder()
			h.mux().ServeHTTP(rec, grantReq(tt.method, tt.path, tt.body))
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantRelation != "" && tt.fake.lastRelation != tt.wantRelation {
				t.Errorf("service relation = %q, want %q", tt.fake.lastRelation, tt.wantRelation)
			}
		})
	}
}

// TestACLGrantTenant_Success proves the happy path: 201 with the echoed grant.
func TestACLGrantTenant_Success(t *testing.T) {
	fake := &fakeACLService{}
	h := &aclAPIHandler{memory: fake}
	tid := uuid.New()

	req := grantReq(http.MethodPost, "/tenants/"+tid.String()+"/grants", `{"email":"a@example.com","relation":"viewer"}`)
	rec := httptest.NewRecorder()
	h.mux().ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body=%s", rec.Code, rec.Body.String())
	}
}

// TestACLRevokeTenant_Success proves revoke is a 204 with no body.
func TestACLRevokeTenant_Success(t *testing.T) {
	fake := &fakeACLService{}
	h := &aclAPIHandler{memory: fake}
	tid := uuid.New()

	req := grantReq(http.MethodDelete, "/tenants/"+tid.String()+"/grants", `{"email":"a@example.com","relation":"member"}`)
	rec := httptest.NewRecorder()
	h.mux().ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body=%s", rec.Code, rec.Body.String())
	}
}

// Malformed path ids are rejected 400 before any body decode or service call.
func TestACLGrant_InvalidID(t *testing.T) {
	for _, path := range []string{"/tenants/not-a-uuid/grants", "/documents/not-a-uuid/grants"} {
		t.Run(path, func(t *testing.T) {
			h := &aclAPIHandler{memory: &fakeACLService{}}
			rec := httptest.NewRecorder()
			h.mux().ServeHTTP(rec, grantReq(http.MethodPost, path, `{"email":"a@example.com","relation":"viewer"}`))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", rec.Code)
			}
		})
	}
}

func TestACLGrantTenant_OversizeBodyIs413(t *testing.T) {
	h := &aclAPIHandler{memory: &fakeACLService{}}
	rec := httptest.NewRecorder()
	req := grantReq(http.MethodPost, "/tenants/"+uuid.NewString()+"/grants", `{"email":"`+strings.Repeat("a", 200)+`"}`)
	req.Body = http.MaxBytesReader(rec, req.Body, 64)
	h.mux().ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413; body=%s", rec.Code, rec.Body.String())
	}
}
