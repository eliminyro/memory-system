package authletas

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eliminyro/authlet/pkg/jwt"
	"github.com/eliminyro/authlet/pkg/rs"
	"gorm.io/gorm"
)

func countRowQueries(db *gorm.DB) *atomic.Int64 {
	var n atomic.Int64
	_ = db.Callback().Query().Register("count:query", func(*gorm.DB) { n.Add(1) })
	_ = db.Callback().Row().Register("count:row", func(*gorm.DB) { n.Add(1) })
	return &n
}

// The ID-token and access-token callbacks of one token request read the same
// tenant_users row: inside the request's memo that is one query, not two.
func TestLookupUserClaims_OneQueryPerTokenRequest(t *testing.T) {
	db := openLookupTestDB(t)
	seedLookupRow(t, db, "user-1", "u@example.com", "tenant-1")
	n := countRowQueries(db)

	var ctxSeen context.Context
	h := withClaimsMemo(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { ctxSeen = r.Context() }))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/token", nil))

	for i := 0; i < 2; i++ {
		email, tid, found := lookupUserClaims(ctxSeen, db, slog.Default(), "user-1")
		if !found || email != "u@example.com" || tid != "tenant-1" {
			t.Fatalf("call %d: got %q %q %v", i, email, tid, found)
		}
	}
	if got := n.Load(); got != 1 {
		t.Fatalf("queries = %d, want 1", got)
	}

	n.Store(0)
	for i := 0; i < 2; i++ {
		lookupUserClaims(context.Background(), db, slog.Default(), "user-1")
	}
	if got := n.Load(); got != 2 {
		t.Fatalf("queries without a memo = %d, want 2", got)
	}
}

func newPublisher(t *testing.T, calls *atomic.Int64, kids ...string) func(context.Context) (jwt.JWKS, error) {
	t.Helper()
	keys := map[string]*rsa.PublicKey{}
	for _, kid := range kids {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		keys[kid] = &k.PublicKey
	}
	return func(context.Context) (jwt.JWKS, error) {
		calls.Add(1)
		return jwt.PublishJWKS(keys), nil
	}
}

// Key lookups are served from the cache, and unknown kids refresh at most once
// per backoff window, so a flood of bad kids cannot hammer the signing-key store.
func TestLocalJWKS_CachesAndBacksOff(t *testing.T) {
	var calls atomic.Int64
	clock := time.Now()
	c := newLocalJWKS(newPublisher(t, &calls, "k1"), time.Hour)
	c.now = func() time.Time { return clock }

	for i := 0; i < 3; i++ {
		if _, err := c.Key(context.Background(), "k1"); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("publishes = %d, want 1", calls.Load())
	}
	for i := 0; i < 3; i++ {
		if _, err := c.Key(context.Background(), "nope"); !errors.Is(err, rs.ErrNoKey) {
			t.Fatalf("unknown kid: err = %v, want ErrNoKey", err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("unknown kid inside the backoff window republished: %d", calls.Load())
	}
	clock = clock.Add(2 * time.Minute)
	if _, err := c.Key(context.Background(), "nope"); !errors.Is(err, rs.ErrNoKey) || calls.Load() != 2 {
		t.Fatalf("after the window: err=%v publishes=%d, want ErrNoKey and 2", err, calls.Load())
	}
	clock = clock.Add(2 * time.Hour)
	if _, err := c.Key(context.Background(), "k1"); err != nil || calls.Load() != 3 {
		t.Fatalf("stale cache: err=%v publishes=%d, want refresh to 3", err, calls.Load())
	}
}

func TestLocalBearer_ChallengesWithoutBearer(t *testing.T) {
	var calls atomic.Int64
	mw := localBearer(newLocalJWKS(newPublisher(t, &calls, "k1"), time.Hour), "iss", "aud", "https://x/prm")
	called := false
	h := mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))

	for name, header := range map[string]string{"missing": "", "garbage": "Bearer not-a-jwt"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/mcp", nil)
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") == "" {
			t.Fatalf("%s: code=%d challenge=%q", name, rec.Code, rec.Header().Get("WWW-Authenticate"))
		}
	}
	if called {
		t.Fatal("handler ran without a valid token")
	}
}
