package middleware

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/eliminyro/memory-system/internal/auth"
)

// AccessLog seeds a request id into context, exposes it via RequestIDFromContext,
// and echoes it in the X-Request-Id response header.
func TestAccessLog_SetsRequestID(t *testing.T) {
	var seen string
	h := AccessLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = RequestIDFromContext(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/mcp", nil))

	if seen == "" {
		t.Fatal("handler saw no request id in context")
	}
	if got := rec.Header().Get("X-Request-Id"); got != seen {
		t.Fatalf("X-Request-Id = %q, want %q", got, seen)
	}
}

func TestRequestIDFromContext_Absent(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	if id := RequestIDFromContext(req.Context()); id != "" {
		t.Fatalf("id = %q, want empty when unset", id)
	}
}

// statusRecorder records the status and byte count while writing through to the
// underlying ResponseWriter (no buffering).
func TestStatusRecorder_CapturesStatusAndBytes(t *testing.T) {
	under := httptest.NewRecorder()
	rec := &statusRecorder{ResponseWriter: under}
	rec.WriteHeader(http.StatusTeapot)
	n, err := rec.Write([]byte("hello"))
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if n != 5 || rec.bytes != 5 {
		t.Fatalf("bytes = %d/%d, want 5", n, rec.bytes)
	}
	if rec.status != http.StatusTeapot {
		t.Fatalf("status = %d, want %d", rec.status, http.StatusTeapot)
	}
	if under.Body.String() != "hello" {
		t.Fatalf("underlying body = %q, want hello", under.Body.String())
	}
}

// A bare Write (no explicit WriteHeader) defaults the recorded status to 200.
func TestStatusRecorder_DefaultsToOKOnWrite(t *testing.T) {
	rec := &statusRecorder{ResponseWriter: httptest.NewRecorder()}
	if _, err := rec.Write([]byte("x")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if rec.status != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.status)
	}
}

// Auth derives a new context for the inner handler; the access line, written by
// the outer middleware, must still carry the tenant and subject it resolved.
func TestAccessLog_RecordsTenantAndSubjectSetByInnerAuth(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	tid := uuid.New()
	h := AccessLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := auth.WithTenantID(r.Context(), tid)
		_ = auth.WithSubject(ctx, auth.Subject{Type: auth.SubjectTypeUser, ID: "user-1"})
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer super-secret")
	h.ServeHTTP(httptest.NewRecorder(), req)

	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatalf("log line: %v (%q)", err, buf.String())
	}
	if line["tenant_id"] != tid.String() || line["subject"] != "user-1" {
		t.Fatalf("tenant_id/subject = %v/%v, want %s/user-1", line["tenant_id"], line["subject"], tid)
	}
	if bytes.Contains(buf.Bytes(), []byte("super-secret")) {
		t.Fatal("access line leaked the bearer token")
	}
}

func TestAccessLog_UnauthenticatedOmitsIdentity(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	h := AccessLog(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/mcp", nil))

	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatal(err)
	}
	if _, ok := line["tenant_id"]; ok {
		t.Fatal("tenant_id logged for an unauthenticated request")
	}
	if _, ok := line["subject"]; ok {
		t.Fatal("subject logged for an unauthenticated request")
	}
}
