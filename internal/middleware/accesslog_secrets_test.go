package middleware

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Catches: the access line (any status class, so including the Warn/Error paths)
// logging credentials carried in headers, query string or body.
func TestAccessLog_NeverLogsCredentials(t *testing.T) {
	secrets := []string{"mmcp_deadbeefcafe0123", "hunter2-pass", "sess-cookie-value", "tok-in-query", "refresh-in-body"}
	for _, status := range []int{http.StatusOK, http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusInternalServerError} {
		var buf bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
		t.Cleanup(func() { slog.SetDefault(prev) })

		h := AccessLog(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		body := strings.NewReader(`{"password":"hunter2-pass","refresh_token":"refresh-in-body"}`)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/keys?access_token=tok-in-query&api_key=tok-in-query", body)
		req.Header.Set("Authorization", "Bearer mmcp_deadbeefcafe0123")
		req.Header.Set("X-API-Key", "mmcp_deadbeefcafe0123")
		req.Header.Set("Cookie", "session=sess-cookie-value")
		h.ServeHTTP(httptest.NewRecorder(), req)

		if buf.Len() == 0 {
			t.Fatalf("status %d: no access line written", status)
		}
		for _, s := range secrets {
			if bytes.Contains(buf.Bytes(), []byte(s)) {
				t.Errorf("status %d: access line leaked %q: %s", status, s, buf.String())
			}
		}
	}
}
