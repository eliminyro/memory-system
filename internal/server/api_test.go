package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	apperr "github.com/eliminyro/memory-system/internal/errors"
	"github.com/eliminyro/memory-system/internal/repository"
	"github.com/eliminyro/memory-system/internal/service"
)

// Behavioral counterparts (handlers forwarding context tenant + params, marshaling
// results) live in api_integration_test.go with a real MemoryService.

func TestAPISearch_RequiresQuery(t *testing.T) {
	h := &apiHandler{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/search", nil) // no q
	h.mux().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing q = %d, want 400", rec.Code)
	}
}

// Malformed path ids are 400 on every id route, before the service is reached.
func TestAPI_InvalidPathID(t *testing.T) {
	tests := []struct{ method, path, body string }{
		{http.MethodGet, "/documents/not-a-uuid", ""},
		{http.MethodPatch, "/sections/not-a-uuid", ""},
		{http.MethodPost, "/sections/xxx/verify", ""},
		{http.MethodDelete, "/documents/xxx", ""},
		{http.MethodPatch, "/documents/not-a-uuid", `{"title":"x"}`},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			h := &apiHandler{}
			rec := httptest.NewRecorder()
			h.mux().ServeHTTP(rec, httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body)))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", rec.Code)
			}
		})
	}
}

func TestWriteErr_Mapping(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{apperr.ErrNotFound, http.StatusNotFound},
		{apperr.ErrForbidden, http.StatusForbidden},
		{fmt.Errorf("wrapped: %w", apperr.ErrForbidden), http.StatusForbidden},
		{apperr.ErrInvalidInput, http.StatusBadRequest},
		{apperr.ErrInvalidRelation, http.StatusBadRequest},
		{errors.New("boom"), http.StatusInternalServerError},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		writeErr(rec, c.err)
		if rec.Code != c.want {
			t.Errorf("writeErr(%v) = %d, want %d", c.err, rec.Code, c.want)
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] == "" {
			t.Errorf("writeErr body not JSON {error}: %s", rec.Body.String())
		}
	}
}

// An unmapped (internal) error must not leak its string; the body is generic.
func TestWriteErr_UnmappedDoesNotLeak(t *testing.T) {
	secret := "pq: password authentication failed for user \"memory\""
	rec := httptest.NewRecorder()
	writeErr(rec, errors.New(secret))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body not JSON: %v", err)
	}
	if body["error"] != "internal error" {
		t.Errorf("error body = %q, want generic %q", body["error"], "internal error")
	}
	if strings.Contains(rec.Body.String(), "password") || strings.Contains(rec.Body.String(), "memory") {
		t.Errorf("internal error string leaked to client: %s", rec.Body.String())
	}
}

// Mapped sentinels still surface their (safe) message.
func TestWriteErr_MappedExposesMessage(t *testing.T) {
	rec := httptest.NewRecorder()
	writeErr(rec, apperr.ErrNotFound)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "not found") {
		t.Errorf("expected mapped message on the wire, got %s", rec.Body.String())
	}
}

func TestUIConfigServed(t *testing.T) {
	const base = "https://mem.example.org"
	_, cfg := uiHandlers("test-client-123", base)
	rec := httptest.NewRecorder()
	cfg(rec, httptest.NewRequest(http.MethodGet, "/ui/config.json", nil))
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("config not JSON: %v", err)
	}
	if body["client_id"] != "test-client-123" {
		t.Errorf("client_id = %q", body["client_id"])
	}
	// OAuth config derived from base URL, never hardcoded — the portability guarantee.
	if body["issuer"] != base {
		t.Errorf("issuer = %q, want %q", body["issuer"], base)
	}
	if body["redirect_uri"] != base+"/ui" {
		t.Errorf("redirect_uri = %q, want %q", body["redirect_uri"], base+"/ui")
	}
	if body["resource"] != base+"/mcp" {
		t.Errorf("resource = %q, want %q", body["resource"], base+"/mcp")
	}
}

func TestUIRedirect(t *testing.T) {
	tests := []struct{ name, target, wantLoc string }{
		{"preserves query", "/ui?code=abc&state=xyz", "/ui/?code=abc&state=xyz"},
		{"no query", "/ui", "/ui/"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			uiRedirectHandler(rec, httptest.NewRequest(http.MethodGet, tt.target, nil))
			if rec.Code != http.StatusFound {
				t.Fatalf("status = %d, want 302", rec.Code)
			}
			if loc := rec.Header().Get("Location"); loc != tt.wantLoc {
				t.Errorf("Location = %q, want %q", loc, tt.wantLoc)
			}
		})
	}
}

func TestAPIPatchSection_EmptyBody(t *testing.T) {
	h := &apiHandler{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPatch, "/sections/"+uuid.NewString(), strings.NewReader(`{}`))
	h.mux().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", rec.Code)
	}
}

// jsonList must coerce a nil slice (empty corpus) to a JSON array, never null —
// a null body breaks the /ui client (design D2). The getIndex element type stands
// in for every list endpoint's empty-result path.
func TestJSONList_NilCoercesToArray(t *testing.T) {
	var empty []repository.IndexEntry // nil, as GenerateIndex returns on an empty corpus
	b, err := json.Marshal(jsonList(empty))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(b) != "[]" {
		t.Fatalf("nil list marshaled to %s, want []", b)
	}
	// A populated slice passes through unchanged.
	if got := jsonList([]int{1, 2}); len(got) != 2 {
		t.Errorf("populated slice len = %d, want 2", len(got))
	}
}

// tenantFilter is the parse-and-produce-overrideID logic the read handlers feed
// straight into the service call, so testing it directly covers the ?tenant_id
// pass-through: absent/empty ⇒ nil (aggregate), valid ⇒ &id, malformed ⇒ error.
func TestTenantFilter(t *testing.T) {
	// absent ⇒ nil, no error
	if id, err := tenantFilter(httptest.NewRequest(http.MethodGet, "/search?q=x", nil)); err != nil || id != nil {
		t.Fatalf("absent tenant_id: id=%v err=%v, want nil,nil", id, err)
	}
	// present-but-empty ⇒ nil, no error
	if id, err := tenantFilter(httptest.NewRequest(http.MethodGet, "/search?q=x&tenant_id=", nil)); err != nil || id != nil {
		t.Fatalf("empty tenant_id: id=%v err=%v, want nil,nil", id, err)
	}
	// valid ⇒ &id equal to the parsed UUID, no error
	want := uuid.New()
	id, err := tenantFilter(httptest.NewRequest(http.MethodGet, "/search?q=x&tenant_id="+want.String(), nil))
	if err != nil {
		t.Fatalf("valid tenant_id: unexpected err %v", err)
	}
	if id == nil || *id != want {
		t.Fatalf("valid tenant_id: got %v, want &%v", id, want)
	}
	// malformed ⇒ error (handler turns this into 400; never a silent aggregate)
	if _, err := tenantFilter(httptest.NewRequest(http.MethodGet, "/search?q=x&tenant_id=not-a-uuid", nil)); err == nil {
		t.Fatal("malformed tenant_id: want error, got nil")
	}
}

// A malformed ?tenant_id must 400 before the handler ever reaches the service —
// so these run with a nil memory (parse failure short-circuits). The document
// route uses a valid path id so parsing reaches the tenant_id check.
func TestAPI_MalformedTenantID(t *testing.T) {
	for _, path := range []string{
		"/search?q=x&tenant_id=not-a-uuid",
		"/documents?tenant_id=not-a-uuid",
		"/index?tenant_id=not-a-uuid",
		"/documents/" + uuid.NewString() + "?tenant_id=not-a-uuid",
	} {
		t.Run(path, func(t *testing.T) {
			h := &apiHandler{}
			rec := httptest.NewRecorder()
			h.mux().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("malformed tenant_id = %d, want 400", rec.Code)
			}
		})
	}
}

// Search results and the get-document response marshal their structs directly,
// so the owning-tenant labels must appear on the wire via the json tags.
func TestTenantLabelsInResponse(t *testing.T) {
	tid := uuid.New()
	tests := []struct {
		name string
		body any
	}{
		{"search result", jsonList([]repository.SearchResult{{TenantID: tid, TenantName: "acme", TenantType: "shared"}})},
		{"document view", []service.DocumentView{{TenantID: tid, TenantName: "acme", TenantType: "shared"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, err := json.Marshal(tt.body)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var got []map[string]any
			if err := json.Unmarshal(b, &got); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("len = %d, want 1", len(got))
			}
			want := map[string]any{"tenant_id": tid.String(), "tenant_name": "acme", "tenant_type": "shared"}
			for k, v := range want {
				if got[0][k] != v {
					t.Errorf("%s = %v, want %v", k, got[0][k], v)
				}
			}
		})
	}
}

// A body over the size cap is 413, not the generic 400 "invalid body".
func TestDecodeJSON_OversizeBodyIs413(t *testing.T) {
	big := `{"email":"` + strings.Repeat("a", 200) + `"}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(big))
	req.Body = http.MaxBytesReader(rec, req.Body, 64)
	var dst struct {
		Email string `json:"email"`
	}
	if decodeJSON(rec, req, &dst) {
		t.Fatal("decodeJSON accepted an oversize body")
	}
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize body = %d, want 413", rec.Code)
	}
}

func TestDecodeJSON_MalformedBodyIs400(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{not json"))
	var dst struct{}
	if decodeJSON(rec, req, &dst) {
		t.Fatal("decodeJSON accepted malformed JSON")
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed body = %d, want 400", rec.Code)
	}
}
