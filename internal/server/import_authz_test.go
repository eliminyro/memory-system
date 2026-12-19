package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/eliminyro/memory-system/internal/auth"
	"github.com/eliminyro/memory-system/internal/authz"
	"github.com/eliminyro/memory-system/internal/authzseed"
	"github.com/eliminyro/memory-system/internal/models"
	"github.com/eliminyro/memory-system/internal/service"
)

// newImportAuthzSvc builds a MemoryService wired only with an in-memory authz
// store — no database at all. IsAdmin/CanManageTenant never touch the
// database (they resolve purely through authz.Check), so this is enough to
// drive the relational import surface's authorization decision (design.md
// §8) in isolation. Mirrors newACLNoDBSvc in internal/service/acl_test.go.
func newImportAuthzSvc(store authz.Store) *service.MemoryService {
	return service.NewMemoryService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, store)
}

// TestRelationalImportEnqueue_SysAdminAnyTenant proves a system admin may
// enqueue an import into any tenant, including one they hold no relation on
// at all (design.md §8).
func TestRelationalImportEnqueue_SysAdminAnyTenant(t *testing.T) {
	store := authz.NewMemoryStore()
	svc := newImportAuthzSvc(store)
	fake := &fakeImportJobs{}
	h := &apiHandler{memory: svc, importJobs: fake, maxUploadBytes: 1 << 20}
	target := uuid.New()

	body, ct := multipartArchiveWithTenant(t, []byte("PK\x03\x04 payload"), target.String())
	req := httptest.NewRequest(http.MethodPost, "/import", body)
	req.Header.Set("Content-Type", ct)
	req = req.WithContext(auth.WithLocalAdmin(req.Context()))
	rec := httptest.NewRecorder()

	h.enqueueImport(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body=%s", rec.Code, rec.Body.String())
	}
	if fake.created == nil || fake.created.TenantID != target {
		t.Fatalf("expected a job created for tenant %s, got %+v", target, fake.created)
	}
}

// TestRelationalImportEnqueue_NoImportTargetForbidden proves the cheap
// identity-level pre-check (apiHandler.hasAnyImportTarget) refuses a caller who
// manages NO tenant at all with 403 BEFORE the (up to 32MiB) archive is
// buffered — no job is ever enqueued. A fresh subject with no tenant tuples and
// no system-admin grant resolves to zero writable tenants without a DB round
// trip (ReadBySubject is empty), so this stays a nil-DB unit test. The
// manager-succeeds path needs the DB and lives in the integration suite.
func TestRelationalImportEnqueue_NoImportTargetForbidden(t *testing.T) {
	store := authz.NewMemoryStore()
	svc := newImportAuthzSvc(store)
	fake := &fakeImportJobs{}
	h := &apiHandler{memory: svc, importJobs: fake, maxUploadBytes: 1 << 20}

	subj := "orphan-" + uuid.NewString() // no tenant tuples, not a system admin
	body, ct := multipartArchiveWithTenant(t, []byte("PK\x03\x04 payload"), uuid.NewString())
	req := httptest.NewRequest(http.MethodPost, "/import", body)
	req.Header.Set("Content-Type", ct)
	req = req.WithContext(auth.WithSubject(req.Context(), auth.Subject{Type: auth.SubjectTypeUser, ID: subj}))
	rec := httptest.NewRecorder()

	h.enqueueImport(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for a caller who manages no tenant; body=%s", rec.Code, rec.Body.String())
	}
	if fake.created != nil {
		t.Error("no job should be enqueued when the identity pre-check refuses the caller")
	}
}

// TestRelationalImportEnqueue_NonManagerForbidden proves an ordinary member of
// the target tenant (not a manager) is refused: 403, no job created.
func TestRelationalImportEnqueue_NonManagerForbidden(t *testing.T) {
	store := authz.NewMemoryStore()
	svc := newImportAuthzSvc(store)
	fake := &fakeImportJobs{}
	h := &apiHandler{memory: svc, importJobs: fake, maxUploadBytes: 1 << 20}

	target := uuid.New()
	subj := "mem-" + uuid.NewString()
	if err := store.Write(context.Background(), authzseed.TenantMember(target, subj)); err != nil {
		t.Fatalf("seed member tuple: %v", err)
	}

	body, ct := multipartArchiveWithTenant(t, []byte("PK\x03\x04 payload"), target.String())
	req := httptest.NewRequest(http.MethodPost, "/import", body)
	req.Header.Set("Content-Type", ct)
	req = req.WithContext(auth.WithSubject(req.Context(), auth.Subject{Type: auth.SubjectTypeUser, ID: subj}))
	rec := httptest.NewRecorder()

	h.enqueueImport(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403; body=%s", rec.Code, rec.Body.String())
	}
	if fake.created != nil {
		t.Error("no job should be created for a non-manager caller")
	}
}

// TestRelationalImportStatus mirrors the enqueue cases for GET /api/import/{id}:
// the same CanManageTenant/IsAdmin gate governs read access to a tenant's
// import jobs (design.md §8).
func TestRelationalImportStatus(t *testing.T) {
	tests := []struct {
		name string
		// caller returns the request context and seeds any tuples for the target.
		caller     func(t *testing.T, ctx context.Context, store authz.Store, target uuid.UUID) context.Context
		wantStatus int
	}{
		{"sys admin any tenant", func(_ *testing.T, ctx context.Context, _ authz.Store, _ uuid.UUID) context.Context {
			return auth.WithLocalAdmin(ctx)
		}, http.StatusOK},
		{"manager of target", func(t *testing.T, ctx context.Context, store authz.Store, target uuid.UUID) context.Context {
			subj := "mgr-" + uuid.NewString()
			if err := store.Write(context.Background(), authzseed.TenantManager(target, subj)); err != nil {
				t.Fatalf("seed manager tuple: %v", err)
			}
			return auth.WithSubject(ctx, auth.Subject{Type: auth.SubjectTypeUser, ID: subj})
		}, http.StatusOK},
		{"non-manager forbidden", func(t *testing.T, ctx context.Context, store authz.Store, target uuid.UUID) context.Context {
			subj := "mem-" + uuid.NewString()
			if err := store.Write(context.Background(), authzseed.TenantMember(target, subj)); err != nil {
				t.Fatalf("seed member tuple: %v", err)
			}
			return auth.WithSubject(ctx, auth.Subject{Type: auth.SubjectTypeUser, ID: subj})
		}, http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := authz.NewMemoryStore()
			svc := newImportAuthzSvc(store)
			target := uuid.New()
			jobID := uuid.New()
			fake := &fakeImportJobs{getJob: &models.ImportJob{ID: jobID, TenantID: target, Status: models.ImportJobStatusRunning}}
			h := &apiHandler{memory: svc, importJobs: fake}

			req := httptest.NewRequest(http.MethodGet, "/import/"+jobID.String()+"?tenant_id="+target.String(), nil)
			req.SetPathValue("id", jobID.String())
			req = req.WithContext(tt.caller(t, req.Context(), store, target))
			rec := httptest.NewRecorder()

			h.importStatus(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tt.wantStatus, rec.Body.String())
			}
		})
	}
}

// TestAPIMux_ImportRoutesWired proves both the relational /api/import surface
// and the pre-existing /api/admin/import surface are reachable through the
// same apiHandler.mux() (design.md §8: both coexist during the frontend
// transition — the already-deployed import page (#58) still calls
// /admin/import until its own follow-up PR switches to /import).
func TestAPIMux_ImportRoutesWired(t *testing.T) {
	store := authz.NewMemoryStore()
	svc := newImportAuthzSvc(store)
	h := &apiHandler{memory: svc, importJobs: &fakeImportJobs{}, maxUploadBytes: 1 << 20}
	mux := h.mux()

	target := uuid.New()
	body, ct := multipartArchiveWithTenant(t, []byte("PK\x03\x04 payload"), target.String())
	req := httptest.NewRequest(http.MethodPost, "/import", body)
	req.Header.Set("Content-Type", ct)
	req = req.WithContext(auth.WithLocalAdmin(req.Context()))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST /import via mux: status = %d, want 202; body=%s", rec.Code, rec.Body.String())
	}

	adminTarget := uuid.New()
	body2, ct2 := multipartArchiveWithTenant(t, []byte("PK\x03\x04 payload2"), adminTarget.String())
	req2 := httptest.NewRequest(http.MethodPost, "/admin/import", body2)
	req2.Header.Set("Content-Type", ct2)
	req2 = req2.WithContext(auth.WithLocalAdmin(req2.Context()))
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusAccepted {
		t.Fatalf("POST /admin/import via mux: status = %d, want 202; body=%s", rec2.Code, rec2.Body.String())
	}
}
