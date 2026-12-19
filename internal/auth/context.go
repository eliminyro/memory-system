package auth

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/google/uuid"
)

type contextKey struct{}

// IdentityHolder is a mutable slot the access log puts in the request context
// before auth runs. Auth middleware derive new contexts for the inner handler,
// so the outer log line cannot see their values; the first WithTenantID and
// WithSubject on the request also record here. It carries ids only, never
// credentials.
type IdentityHolder struct {
	mu       sync.Mutex
	tenantID uuid.UUID
	subject  string
}

// Identity returns the tenant id and subject id recorded so far.
func (h *IdentityHolder) Identity() (uuid.UUID, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.tenantID, h.subject
}

type identityHolderKey struct{}

// WithIdentityHolder returns a context carrying a fresh holder, and the holder.
func WithIdentityHolder(ctx context.Context) (context.Context, *IdentityHolder) {
	h := &IdentityHolder{}
	return context.WithValue(ctx, identityHolderKey{}, h), h
}

func recordIdentity(ctx context.Context, tenantID uuid.UUID, subject string) {
	h, _ := ctx.Value(identityHolderKey{}).(*IdentityHolder)
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if tenantID != uuid.Nil && h.tenantID == uuid.Nil {
		h.tenantID = tenantID
	}
	if subject != "" && h.subject == "" {
		h.subject = subject
	}
}

// WithTenantID returns a new context with the given tenant ID.
func WithTenantID(ctx context.Context, id uuid.UUID) context.Context {
	recordIdentity(ctx, id, "")
	return context.WithValue(ctx, contextKey{}, id)
}

// TenantIDFromContext extracts the tenant ID from the context.
// Returns uuid.Nil if not set.
func TenantIDFromContext(ctx context.Context) uuid.UUID {
	id, _ := ctx.Value(contextKey{}).(uuid.UUID)
	return id
}

type emailContextKey struct{}

// WithEmail returns a new context with the caller's email.
func WithEmail(ctx context.Context, email string) context.Context {
	return context.WithValue(ctx, emailContextKey{}, email)
}

// EmailFromContext extracts the caller's email from the context.
func EmailFromContext(ctx context.Context) string {
	email, _ := ctx.Value(emailContextKey{}).(string)
	return email
}

// SubjectTypeUser is the only subject type in the unified authorization model
// (humans and tenant service principals are both "user"). Matches authz.TypeUser
// and feeds the Pass 2 Check evaluator's subject type.
const SubjectTypeUser = "user"

// Subject is the unified authorization principal for a request. JWT humans
// (id == tenant_users.id) and API-key callers (id == the key's subject_id, else
// "svc:<tenant_id>") both resolve to one; the Pass 2 Check evaluator runs
// against it. Type is always SubjectTypeUser today.
type Subject struct {
	Type string
	ID   string
}

type subjectContextKey struct{}

// WithSubject returns a new context carrying the resolved authorization
// subject.
func WithSubject(ctx context.Context, s Subject) context.Context {
	recordIdentity(ctx, uuid.Nil, s.ID)
	return context.WithValue(ctx, subjectContextKey{}, s)
}

// SubjectFromContext extracts the authorization subject. The bool is false when
// none was resolved (e.g. a JWT caller with no tenant_users row); Pass 2 fails
// closed on that.
func SubjectFromContext(ctx context.Context) (Subject, bool) {
	s, ok := ctx.Value(subjectContextKey{}).(Subject)
	return s, ok
}

type localAdminContextKey struct{}

// WithLocalAdmin marks a context as an in-process, inherently-privileged local
// admin with no Subject to resolve; the admin gate honors it so callers reuse
// the same tuple-seeding lifecycle methods as the network paths.
//
// SECURITY: only in-process callers set this. Network entry points (MCP, HTTP)
// build context from a real authenticated Subject and never call it, so no
// request can escalate by setting it.
func WithLocalAdmin(ctx context.Context) context.Context {
	return context.WithValue(ctx, localAdminContextKey{}, true)
}

// IsLocalAdmin reports whether the context was marked as a local admin.
func IsLocalAdmin(ctx context.Context) bool {
	v, _ := ctx.Value(localAdminContextKey{}).(bool)
	return v
}

// BearerToken extracts the Bearer token from an Authorization header.
// Returns an error if the header is missing or malformed.
func BearerToken(r *http.Request) (string, error) {
	h := r.Header.Get("Authorization")
	if h == "" {
		return "", fmt.Errorf("missing Authorization header")
	}
	token, ok := strings.CutPrefix(h, "Bearer ")
	if !ok || token == "" {
		return "", fmt.Errorf("invalid Authorization header format")
	}
	return token, nil
}
