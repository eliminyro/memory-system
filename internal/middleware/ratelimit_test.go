package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}

// rlConfig is a fixed RateLimitConfig for the throttle tests.
type rlConfig struct {
	rps   float64
	burst int
	depth int
}

func (c rlConfig) RateLimitRPS() float64  { return c.rps }
func (c rlConfig) RateLimitBurst() int    { return c.burst }
func (c rlConfig) TrustedProxyDepth() int { return c.depth }

// With burst=2 the third request from the same client is throttled with 429.
func TestRateLimit_OverLimitReturns429(t *testing.T) {
	h := RateLimit(rlConfig{1, 2, 0})(okHandler())
	call := func() int {
		req := httptest.NewRequest(http.MethodPost, "/api/documents", nil)
		req.RemoteAddr = "203.0.113.7:5555"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if c := call(); c != http.StatusOK {
		t.Fatalf("req1 = %d, want 200", c)
	}
	if c := call(); c != http.StatusOK {
		t.Fatalf("req2 = %d, want 200", c)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/documents", nil)
	req.RemoteAddr = "203.0.113.7:5555"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("req3 = %d, want 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Errorf("429 response missing Retry-After header")
	}
	// API clients parse every error as JSON {"error": ...}.
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("429 Content-Type = %q, want application/json", ct)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] != "rate limit exceeded" {
		t.Errorf("429 body = %q, want JSON {\"error\":\"rate limit exceeded\"}", rec.Body.String())
	}
}

// Distinct clients (different IPs) get independent buckets.
func TestRateLimit_KeyedPerClient(t *testing.T) {
	h := RateLimit(rlConfig{1, 1, 0})(okHandler())
	hit := func(ip string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/documents", nil)
		req.RemoteAddr = ip + ":1000"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if c := hit("198.51.100.1"); c != http.StatusOK {
		t.Fatalf("client A first = %d, want 200", c)
	}
	// Second client's first request must not be blocked by client A.
	if c := hit("198.51.100.2"); c != http.StatusOK {
		t.Fatalf("client B first = %d, want 200", c)
	}
	// Client A's second request exhausts its burst-1 bucket -> 429.
	if c := hit("198.51.100.1"); c != http.StatusTooManyRequests {
		t.Fatalf("client A second = %d, want 429", c)
	}
}

// The cheap liveness probe is never throttled.
func TestRateLimit_ExemptsHealthProbe(t *testing.T) {
	h := RateLimit(rlConfig{1, 1, 0})(okHandler())
	for i := 0; i < 5; i++ {
		req := httptest.NewRequest(http.MethodGet, "/~/health", nil)
		req.RemoteAddr = "203.0.113.50:9" // same key every time
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("/~/health call %d = %d, want 200 (exempt)", i, rec.Code)
		}
	}
}

// /~/ready pings the DB, so it is NOT exempt: past the burst it must throttle.
func TestRateLimit_ReadyIsThrottled(t *testing.T) {
	h := RateLimit(rlConfig{1, 1, 0})(okHandler())
	call := func() int {
		req := httptest.NewRequest(http.MethodGet, "/~/ready", nil)
		req.RemoteAddr = "203.0.113.51:9"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if c := call(); c != http.StatusOK {
		t.Fatalf("/~/ready first = %d, want 200", c)
	}
	if c := call(); c != http.StatusTooManyRequests {
		t.Fatalf("/~/ready second = %d, want 429 (not exempt)", c)
	}
}

// clientIP keys on RemoteAddr unless a trusted proxy depth is configured, then
// on the XFF entry that many hops from the right; a client-spoofed leftmost
// entry never moves the key, and a too-short XFF falls back to RemoteAddr.
func TestClientIP(t *testing.T) {
	tests := []struct {
		name  string
		depth int
		xff   string
		want  string
	}{
		{"depth 0 ignores XFF", 0, "1.2.3.4, 5.6.7.8", "9.9.9.9"},
		{"depth 1 uses last hop", 1, "5.6.7.8, 203.0.113.9", "203.0.113.9"},
		{"depth 1 ignores spoofed leftmost", 1, "6.6.6.6, 203.0.113.9", "203.0.113.9"},
		{"depth 1 single entry", 1, "203.0.113.9", "203.0.113.9"},
		{"depth 1 missing XFF falls back", 1, "", "9.9.9.9"},
		{"depth 2 short XFF falls back", 2, "5.6.7.8", "9.9.9.9"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = "9.9.9.9:4321"
			if tt.xff != "" {
				req.Header.Set("X-Forwarded-For", tt.xff)
			}
			if got := clientIP(req, tt.depth); got != tt.want {
				t.Fatalf("clientIP(depth %d, xff %q) = %q, want %q", tt.depth, tt.xff, got, tt.want)
			}
		})
	}
}
