package authletas

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/eliminyro/authlet/pkg/jwt"
	"github.com/eliminyro/authlet/pkg/rs"
)

// localJWKS resolves token kids from the signing-key manager in this process,
// with the same cache TTL and refresh backoff as rs.JWKSClient, so validating a
// token never makes an HTTP request to the server's own public URL.
type localJWKS struct {
	publish    func(context.Context) (jwt.JWKS, error)
	ttl        time.Duration
	minRefresh time.Duration
	now        func() time.Time

	mu          sync.Mutex
	cache       map[string]*rsa.PublicKey
	expiresAt   time.Time
	lastRefresh time.Time
}

func newLocalJWKS(publish func(context.Context) (jwt.JWKS, error), ttl time.Duration) *localJWKS {
	return &localJWKS{publish: publish, ttl: ttl, minRefresh: rs.DefaultMinRefreshInterval, now: time.Now, cache: map[string]*rsa.PublicKey{}}
}

func (c *localJWKS) Key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if pk, ok := c.cache[kid]; ok && now.Before(c.expiresAt) {
		return pk, nil
	}
	// A miss refreshes at most once per backoff window, so unknown kids cannot
	// force a store read per request.
	if !c.lastRefresh.IsZero() && now.Sub(c.lastRefresh) < c.minRefresh {
		if pk, ok := c.cache[kid]; ok {
			return pk, nil
		}
		return nil, rs.ErrNoKey
	}
	c.lastRefresh = now
	doc, err := c.publish(ctx)
	if err != nil {
		return nil, err
	}
	fresh := map[string]*rsa.PublicKey{}
	for _, k := range doc.Keys {
		if k.Kty != "RSA" || (k.Alg != "" && k.Alg != "RS256") {
			continue
		}
		n, errN := base64.RawURLEncoding.DecodeString(k.N)
		e, errE := base64.RawURLEncoding.DecodeString(k.E)
		if errN != nil || errE != nil {
			continue
		}
		fresh[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	if len(fresh) == 0 {
		return nil, fmt.Errorf("jwks: parsed 0 usable keys (%d published)", len(doc.Keys))
	}
	c.cache, c.expiresAt = fresh, now.Add(c.ttl)
	pk, ok := c.cache[kid]
	if !ok {
		return nil, rs.ErrNoKey
	}
	return pk, nil
}

// localBearer is rs.Middleware with the key lookup served by localJWKS: same
// checks, same claims on the context, same 401 challenge.
func localBearer(keys *localJWKS, issuer, audience, resourceMetadata string) func(http.Handler) http.Handler {
	challenge := func(w http.ResponseWriter, errCode string) {
		v := `Bearer realm="authlet"`
		if resourceMetadata != "" {
			v += `, resource_metadata="` + resourceMetadata + `"`
		}
		if errCode != "" {
			v += `, error="` + errCode + `"`
		}
		w.Header().Set("WWW-Authenticate", v)
		w.WriteHeader(http.StatusUnauthorized)
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok || tok == "" {
				challenge(w, "")
				return
			}
			claims, err := jwt.Verify(tok, func(kid string) (*rsa.PublicKey, error) {
				return keys.Key(r.Context(), kid)
			}, jwt.VerifyOptions{ExpectedIssuer: issuer, ExpectedAudience: audience})
			if err != nil {
				challenge(w, "invalid_token")
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), rs.ContextKey{}, claims)))
		})
	}
}
