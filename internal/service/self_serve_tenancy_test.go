package service_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/auth"
	"github.com/eliminyro/memory-system/internal/authz"
	"github.com/eliminyro/memory-system/internal/authzseed"
	apperr "github.com/eliminyro/memory-system/internal/errors"
	"github.com/eliminyro/memory-system/internal/models"
	"github.com/eliminyro/memory-system/internal/service"
)

func strPtr(s string) *string { return &s }

// TestProvisionPersonalTenantGateBlocks proves the signup gate rejects a
// non-listed domain with ErrSignupNotAllowed BEFORE touching the database: the
// service is wired with a nil db, so any DB access would panic. This is the 403
// path the auth adapter maps from. A founding admin is seeded so the
// bootstrap precondition passes and the DOMAIN gate is what does the rejecting.
func TestProvisionPersonalTenantGateBlocks(t *testing.T) {
	store := authz.NewMemoryStore()
	require.NoError(t, store.Write(context.Background(), authzseed.SystemAdmin("svc:founding-admin")))
	svc := service.NewMemoryService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, store)
	id, err := svc.ProvisionPersonalTenant(context.Background(), "bob@other.com", "Bob", "", []string{"example.com"}, "", "")
	require.ErrorIs(t, err, service.ErrSignupNotAllowed)
	require.Empty(t, id, "a blocked signup must not return a tenant id")
}

// TestProvisionPersonalTenantRefusedBeforeBootstrap proves the bootstrap
// precondition (PR-A4): on an un-bootstrapped instance (no system#admin tuple),
// auto-provision fails closed with ErrSignupNotAllowed BEFORE any DB write. The
// db is nil so a create would panic, and the allow-list is empty so the domain
// gate would otherwise pass — proving the refusal comes from HasAnyAdmin, not
// the domain gate. Nothing is created; this is the 403 path.
func TestProvisionPersonalTenantRefusedBeforeBootstrap(t *testing.T) {
	svc := service.NewMemoryService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, authz.NewMemoryStore())
	id, err := svc.ProvisionPersonalTenant(context.Background(), "alice@example.com", "Alice", "", nil, "", "")
	require.ErrorIs(t, err, service.ErrSignupNotAllowed)
	require.Empty(t, id, "no founding admin yet: nothing may be provisioned")
}

// TestProvisionPersonalTenantEmptyEmail rejects an empty email before any DB or
// gate work.
func TestProvisionPersonalTenantEmptyEmail(t *testing.T) {
	svc := service.NewMemoryService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	id, err := svc.ProvisionPersonalTenant(context.Background(), "", "", "", nil, "", "")
	require.ErrorIs(t, err, apperr.ErrInvalidInput)
	require.Empty(t, id)
}

// TestTenantTypeRejectedBeforeDB proves an unknown tenant type yields
// ErrInvalidInput on every entry point before the nil repository is touched.
func TestTenantTypeRejectedBeforeDB(t *testing.T) {
	svc := service.NewMemoryService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	admin := auth.WithLocalAdmin(context.Background())
	cases := map[string]func() error{
		"create": func() error { _, err := svc.CreateTenant(admin, "acme", "a@b.com", "bogus"); return err },
		"update": func() error {
			_, err := svc.UpdateTenant(admin, uuid.New(), service.UpdateTenantFields{Type: strPtr("bogus")})
			return err
		},
		"list by type": func() error { _, err := svc.ListTenantsByType(context.Background(), "bogus", ""); return err },
	}
	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			require.ErrorIs(t, call(), apperr.ErrInvalidInput)
		})
	}
}

// TestListTenantsByTypeSubjectlessEmpty proves a valid type with no subject
// yields an empty (non-error) list without any DB access — WritableTenants
// returns early for a subjectless caller.
func TestListTenantsByTypeSubjectlessEmpty(t *testing.T) {
	svc := service.NewMemoryService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, authz.NewMemoryStore())
	got, err := svc.ListTenantsByType(context.Background(), models.TenantTypeShared, "")
	require.NoError(t, err)
	require.Empty(t, got)
}
