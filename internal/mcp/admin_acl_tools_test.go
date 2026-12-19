package mcp

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/eliminyro/memory-system/internal/auth"
	"github.com/eliminyro/memory-system/internal/authz"
	"github.com/eliminyro/memory-system/internal/authzseed"
	"github.com/eliminyro/memory-system/internal/service"
)

// newNoDBToolServer builds a Server backed by a service with only an authz
// store wired (no database), mirroring the service package's newACLNoDBSvc.
// It is enough to exercise every validation / grant-ceiling rejection that
// must short-circuit before any database access — the same no-DB surface the
// service unit tests use.
func newNoDBToolServer(store authz.Store) *Server {
	svc := service.NewMemoryService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, store)
	return &Server{memory: svc}
}

func memberCtx(store authz.Store, tenantID uuid.UUID) (context.Context, error) {
	subj := "mem-" + uuid.NewString()
	if err := store.Write(context.Background(), authzseed.TenantMember(tenantID, subj)); err != nil {
		return nil, err
	}
	return auth.WithSubject(context.Background(), auth.Subject{Type: auth.SubjectTypeUser, ID: subj}), nil
}

// TestMCPGrantTenantAccess_NonManagerRefused proves the grant-ceiling is
// inherited from the service, identical to the /api/acl surface: a plain
// member (not a manager) is refused, with no database wired.
func TestMCPGrantTenantAccess_NonManagerRefused(t *testing.T) {
	store := authz.NewMemoryStore()
	srv := newNoDBToolServer(store)
	tenantID := uuid.New()
	ctx, err := memberCtx(store, tenantID)
	if err != nil {
		t.Fatalf("seed member: %v", err)
	}

	res, _, err := srv.GrantTenantAccess(ctx, nil, GrantTenantAccessInput{
		TenantID: tenantID.String(),
		Email:    "a@example.com",
		Relation: authz.RelViewer,
	})
	if err != nil {
		t.Fatalf("unexpected transport error: %v", err)
	}
	if res == nil || !res.IsError {
		t.Fatalf("non-manager grant must be refused (ceiling), got %+v", res)
	}
	if got := resultText(t, res); !strings.HasPrefix(got, "forbidden") {
		t.Errorf("message = %q, want a forbidden error", got)
	}
}

// TestMCPAdminACLTools_InvalidArgs proves the tools reject bad arguments as a
// tool error with the specific message (not just IsError) before any database
// access: relation sets are validated by the service, ids and types by the
// shared validators.
func TestMCPAdminACLTools_InvalidArgs(t *testing.T) {
	bogus := "bogus"
	tests := []struct {
		name string
		call func(srv *Server, ctx context.Context) (*mcpsdk.CallToolResult, any, error)
		want string
	}{
		{"grant tenant bad relation", func(srv *Server, ctx context.Context) (*mcpsdk.CallToolResult, any, error) {
			return srv.GrantTenantAccess(ctx, nil, GrantTenantAccessInput{TenantID: uuid.NewString(), Email: "a@example.com", Relation: "owner"})
		}, "invalid input: relation must be viewer, member, or manager"},
		{"grant document bad relation", func(srv *Server, ctx context.Context) (*mcpsdk.CallToolResult, any, error) {
			return srv.GrantDocumentAccess(ctx, nil, GrantDocumentAccessInput{DocumentID: uuid.NewString(), Email: "a@example.com", Relation: authz.RelManager})
		}, "invalid input: relation must be viewer or editor"},
		{"grant tenant invalid id", func(srv *Server, ctx context.Context) (*mcpsdk.CallToolResult, any, error) {
			return srv.GrantTenantAccess(ctx, nil, GrantTenantAccessInput{TenantID: "not-a-uuid", Email: "a@example.com", Relation: authz.RelViewer})
		}, "invalid tenant_id: invalid UUID length: 10"},
		{"create tenant invalid type", func(srv *Server, ctx context.Context) (*mcpsdk.CallToolResult, any, error) {
			return srv.CreateTenant(ctx, nil, CreateTenantInput{Name: "acme", Type: bogus})
		}, "invalid input: tenant type must be personal or shared"},
		{"update tenant invalid type", func(srv *Server, ctx context.Context) (*mcpsdk.CallToolResult, any, error) {
			return srv.UpdateTenant(ctx, nil, UpdateTenantInput{TenantID: uuid.NewString(), Type: &bogus})
		}, "invalid input: tenant type must be personal or shared"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newNoDBToolServer(authz.NewMemoryStore())
			res, _, err := tt.call(srv, auth.WithLocalAdmin(context.Background()))
			if err != nil {
				t.Fatalf("unexpected transport error: %v", err)
			}
			if res == nil || !res.IsError {
				t.Fatalf("want a tool error, got %+v", res)
			}
			if got := resultText(t, res); got != tt.want {
				t.Errorf("message = %q, want %q", got, tt.want)
			}
		})
	}
}
