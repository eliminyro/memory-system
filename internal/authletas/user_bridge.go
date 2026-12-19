package authletas

import (
	"encoding/json"
	"net/http"

	"github.com/eliminyro/authlet/pkg/rs"
	"github.com/eliminyro/memory-system/internal/auth"
	"github.com/google/uuid"
)

// UserContextBridge translates authlet's validated JWT claims (under
// rs.ContextKey{}) into memory-system's auth context, so downstream handlers see
// a tenant/subject/email for JWT requests. Everything is read from the signed
// token — the bridge does no DB work. The subject is the token `sub`
// (tenant_users.id); the tenant and email come from the signed "tenant_id" and
// "email" custom claims (set in Setup's additionalClaims).
//
// Claims absent (legacy API-key path) pass through untouched. Validated claims
// whose "tenant_id" is missing, unparseable or nil are refused with 401, so
// legacy pre-fix tokens re-authenticate and no handler runs without a tenant.
func (w *Wiring) UserContextBridge() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			claims, ok := rs.FromContext(r.Context())
			if !ok {
				next.ServeHTTP(rw, r)
				return
			}
			tidStr, _ := claims.Extra["tenant_id"].(string)
			tid, err := uuid.Parse(tidStr)
			if err != nil || tid == uuid.Nil {
				rw.Header().Set("Content-Type", "application/json")
				rw.Header().Set("WWW-Authenticate", w.challenge())
				rw.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(rw).Encode(map[string]string{
					"error":             "invalid_token",
					"error_description": "token has no valid tenant",
				})
				return
			}
			ctx := auth.WithTenantID(r.Context(), tid)
			// sub IS the unified subject (tenant_users.id).
			if sub := claims.Subject; sub != "" {
				ctx = auth.WithSubject(ctx, auth.Subject{Type: auth.SubjectTypeUser, ID: sub})
			}
			if email, ok := claims.Extra["email"].(string); ok && email != "" {
				ctx = auth.WithEmail(ctx, email)
			}
			next.ServeHTTP(rw, r.WithContext(auth.WithRequestMemo(ctx)))
		})
	}
}
