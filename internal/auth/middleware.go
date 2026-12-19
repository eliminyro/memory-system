package auth

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
)

// KeyValidator resolves an API key to its tenant identity. Defined as an
// interface so middleware can be tested without a real database.
type KeyValidator interface {
	ValidateKey(ctx context.Context, key string) (KeyInfo, error)
}

// APIKeyMiddleware validates the Bearer token and injects the tenant ID into
// the request context. On rejection it writes an RFC 6750 §3 response (401,
// JSON error/error_description); the WWW-Authenticate challenge is added by an
// outer middleware. A failed key lookup that is not "unknown key" answers 500.
func APIKeyMiddleware(validator KeyValidator) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key, err := BearerToken(r)
			if err != nil {
				writeOAuthError(w, "invalid_request", err.Error())
				return
			}

			info, err := validator.ValidateKey(r.Context(), key)
			if err != nil {
				if !errors.Is(err, ErrInvalidKey) {
					slog.Error("api key lookup failed", "error", err)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusInternalServerError)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": "internal error"})
					return
				}
				writeOAuthError(w, "invalid_token", "invalid or revoked API key")
				return
			}

			ctx := WithTenantID(r.Context(), info.TenantID)
			ctx = WithEmail(ctx, info.Email)
			if info.SubjectID != "" {
				ctx = WithSubject(ctx, Subject{Type: SubjectTypeUser, ID: info.SubjectID})
			}
			next.ServeHTTP(w, r.WithContext(WithRequestMemo(ctx)))
		})
	}
}

func writeOAuthError(w http.ResponseWriter, code, description string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error":             code,
		"error_description": description,
	})
}
