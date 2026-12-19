package authletas

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLooksLikeJWT(t *testing.T) {
	cases := map[string]bool{
		"a.b.c":              true,
		"header.payload.sig": true,
		"a.b":                false,
		"a.b.c.d":            false,
		"opaque-token":       false,
		"":                   false,
		".":                  false,
		"..":                 true, // edge: two dots, three (empty) segments
	}
	for in, want := range cases {
		if got := looksLikeJWT(in); got != want {
			t.Errorf("looksLikeJWT(%q) = %v, want %v", in, got, want)
		}
	}
}

// markerMW returns a middleware that sets the X-Path response header to
// label, so tests can assert which branch handled the request.
func markerMW(label string) func(http.Handler) http.Handler {
	return func(_ http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
			rw.Header().Set("X-Path", label)
			rw.WriteHeader(http.StatusOK)
		})
	}
}

func TestDualAuth_Routing(t *testing.T) {
	cases := []struct {
		name   string
		header string // Authorization header; empty means none
		want   string
	}{
		{"bearer JWT", "Bearer aaa.bbb.ccc", "bearer"},
		{"opaque bearer", "Bearer memory_apikey_xyz", "legacy"},
		{"no auth header", "", "legacy"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := &Wiring{BearerMW: markerMW("bearer")}
			h := w.DualAuth(markerMW("legacy"))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if c.header != "" {
				req.Header.Set("Authorization", c.header)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if got := rec.Header().Get("X-Path"); got != c.want {
				t.Fatalf("X-Path = %q, want %q", got, c.want)
			}
		})
	}
}
