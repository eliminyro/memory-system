package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

// keySubjectID is the API-key subject resolver: explicit subject_id wins, else
// the tenant service principal svc:<tenant_id>.
func TestKeySubjectID(t *testing.T) {
	tid := uuid.New()
	svc := "svc:" + tid.String()

	if got := keySubjectID(nil, tid); got != svc {
		t.Fatalf("nil subject: got %q, want %q", got, svc)
	}
	empty := ""
	if got := keySubjectID(&empty, tid); got != svc {
		t.Fatalf("empty subject: got %q, want %q", got, svc)
	}
	explicit := "tu-abc"
	if got := keySubjectID(&explicit, tid); got != explicit {
		t.Fatalf("explicit subject: got %q, want %q", got, explicit)
	}
}

// An empty SubjectID (should not happen in practice) leaves no subject rather
// than attaching a blank one.
func TestAPIKeyMiddlewareNoSubjectWhenEmpty(t *testing.T) {
	mw := APIKeyMiddleware(stubValidator{info: KeyInfo{TenantID: uuid.New(), Email: "x@y"}})
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer ok")
	rec := httptest.NewRecorder()

	var ok bool
	mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, ok = SubjectFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, req)

	if ok {
		t.Fatal("expected no subject when SubjectID is empty")
	}
}
