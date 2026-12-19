package server

import (
	"context"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/eliminyro/authlet/pkg/as"
	"github.com/eliminyro/authlet/pkg/idp"
	"github.com/eliminyro/authlet/pkg/jwt"
	"github.com/eliminyro/authlet/pkg/rs"
	"github.com/eliminyro/authlet/pkg/storage/memstore"
	"github.com/google/uuid"

	"github.com/eliminyro/memory-system/internal/authletas"
	"github.com/eliminyro/memory-system/internal/authz"
	"github.com/eliminyro/memory-system/internal/service"
)

type apiRoute struct{ method, path string }

// apiRoutes lists every route the /api mux registers. ServeMux cannot enumerate
// its patterns at runtime, so the registrations are read from source: this is the
// only way to guarantee a newly added route lands in the auth tests below.
func apiRoutes(t *testing.T) []apiRoute {
	t.Helper()
	re := regexp.MustCompile(`m\.HandleFunc\("([A-Z]+) (/[^"]*)"`)
	var routes []apiRoute
	for file, prefix := range map[string]string{"api.go": "", "admin_api.go": "/admin", "acl_api.go": "/acl"} {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(src), -1) {
			p := regexp.MustCompile(`\{[^}]+\}`).ReplaceAllString(prefix+m[2], uuid.NewString())
			routes = append(routes, apiRoute{m[1], p})
		}
	}
	if len(routes) < 40 {
		t.Fatalf("found only %d routes; the registration pattern drifted", len(routes))
	}
	return routes
}

// routeTestHandler builds the real handler with a stub bearer stage: no token or
// "Bearer revoked" is refused with 401, "Bearer user" resolves a non-admin user.
func routeTestHandler(t *testing.T) http.Handler {
	t.Helper()
	mk := make([]byte, 32)
	if _, err := rand.Read(mk); err != nil {
		t.Fatal(err)
	}
	store := memstore.New()
	mgr := jwt.NewManager(store.SigningKeys(), mk)
	if err := mgr.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	server, err := as.New(as.Config{
		Issuer:       "https://mem.example.test",
		PathPrefix:   authletas.PathPrefix,
		Upstream:     idp.NewForTest("https://upstream.test"),
		UserResolver: idp.UserResolverFunc(func(context.Context, idp.Claims) (string, error) { return "u", nil }),
		Storage:      store,
		KeyManager:   mgr,
	})
	if err != nil {
		t.Fatal(err)
	}
	userTenant := uuid.NewString()
	w := &authletas.Wiring{
		AS:         server,
		PRMHandler: func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(http.StatusOK) },
		RunCleanup: func(context.Context) <-chan struct{} { ch := make(chan struct{}); close(ch); return ch },
		BearerMW: func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer user" {
					rw.WriteHeader(http.StatusUnauthorized)
					return
				}
				claims := jwt.Claims{Subject: "plain-user", Extra: map[string]any{"tenant_id": userTenant}}
				next.ServeHTTP(rw, r.WithContext(context.WithValue(r.Context(), rs.ContextKey{}, claims)))
			})
		},
	}
	svc := service.NewMemoryService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, authz.NewMemoryStore())
	return NewHandler(Deps{Memory: svc, AuthletWiring: w})
}

// Catches: a route registered outside the bearer stage, which would serve data
// to an unauthenticated or revoked-token caller.
func TestAPIRoutes_RequireValidToken(t *testing.T) {
	h := routeTestHandler(t)
	for _, rt := range apiRoutes(t) {
		for name, header := range map[string]string{"missing": "", "revoked": "Bearer revoked"} {
			req := httptest.NewRequest(rt.method, "/api"+rt.path, strings.NewReader("{}"))
			if header != "" {
				req.Header.Set("Authorization", header)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s with %s token = %d, want 401", rt.method, rt.path, name, rec.Code)
			}
		}
	}
}

// Catches: an /admin route reachable by an authenticated non-admin (the adminOnly
// gate bypassed or a route registered next to it).
func TestAdminRoutes_RefuseNonAdmin(t *testing.T) {
	h := routeTestHandler(t)
	n := 0
	for _, rt := range apiRoutes(t) {
		if !strings.HasPrefix(rt.path, "/admin/") {
			continue
		}
		n++
		req := httptest.NewRequest(rt.method, "/api"+rt.path, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer user")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s as non-admin = %d, want 403", rt.method, rt.path, rec.Code)
		}
	}
	if n < 15 {
		t.Fatalf("checked only %d admin routes", n)
	}
}
