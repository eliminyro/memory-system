//go:build integration

package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/auth"
	"github.com/eliminyro/memory-system/internal/authz"
	apperr "github.com/eliminyro/memory-system/internal/errors"
	"github.com/eliminyro/memory-system/internal/models"
	"github.com/eliminyro/memory-system/internal/service"
)

// keyIDs lists the tenant's key ids through the admin listing.
func keyIDs(t *testing.T, ctx context.Context, svc *service.MemoryService, tenantID uuid.UUID) map[uuid.UUID]bool {
	t.Helper()
	keys, err := svc.ListAPIKeys(ctx, tenantID)
	require.NoError(t, err)
	out := make(map[uuid.UUID]bool, len(keys))
	for _, k := range keys {
		out[k.ID] = true
	}
	return out
}

// Catches: a non-admin (even a tenant member) hard-deleting a key row because the
// admin gate was dropped from DeleteAPIKey.
func TestDeleteAPIKey_NonAdminForbidden(t *testing.T) {
	db := openServicePG(t)
	svc := newAdminTestSvc(db, authz.NewPostgresStore(db))
	admin := auth.WithLocalAdmin(context.Background())

	tenant, err := svc.CreateTenant(admin, "del-key-"+uuid.NewString(), "o-"+uuid.NewString()+"@example.com", models.TenantTypePersonal)
	require.NoError(t, err)
	_, key, err := svc.CreateAPIKey(admin, tenant.ID, "k", nil, nil)
	require.NoError(t, err)
	require.NoError(t, svc.RevokeAPIKey(admin, key.ID))

	member := ctxFor(tenant.ID, "user-"+uuid.NewString())
	require.ErrorIs(t, svc.DeleteAPIKey(member, key.ID), apperr.ErrForbidden)
	require.True(t, keyIDs(t, admin, svc, tenant.ID)[key.ID], "a refused delete must leave the key row")
}

// Catches: DeleteAPIKey removing a live key (only revoked or expired keys may go),
// and a missing id surfacing as anything but ErrNotFound.
func TestDeleteAPIKey_OnlyDeadKeys(t *testing.T) {
	db := openServicePG(t)
	svc := newAdminTestSvc(db, authz.NewPostgresStore(db))
	admin := auth.WithLocalAdmin(context.Background())

	tenant, err := svc.CreateTenant(admin, "del-dead-"+uuid.NewString(), "o-"+uuid.NewString()+"@example.com", models.TenantTypePersonal)
	require.NoError(t, err)
	mk := func() *models.APIKey {
		_, k, err := svc.CreateAPIKey(admin, tenant.ID, "k", nil, nil)
		require.NoError(t, err)
		return k
	}
	active, revoked, expired := mk(), mk(), mk()
	require.NoError(t, svc.RevokeAPIKey(admin, revoked.ID))
	require.NoError(t, db.Model(&models.APIKey{}).Where("id = ?", expired.ID).
		Update("expires_at", time.Now().Add(-time.Hour)).Error)

	require.ErrorIs(t, svc.DeleteAPIKey(admin, active.ID), apperr.ErrInvalidInput)
	require.NoError(t, svc.DeleteAPIKey(admin, revoked.ID))
	require.NoError(t, svc.DeleteAPIKey(admin, expired.ID))
	require.ErrorIs(t, svc.DeleteAPIKey(admin, uuid.New()), apperr.ErrNotFound)

	ids := keyIDs(t, admin, svc, tenant.ID)
	require.True(t, ids[active.ID], "the active key must survive")
	require.False(t, ids[revoked.ID], "the revoked key must be gone")
	require.False(t, ids[expired.ID], "the expired key must be gone")
}

// Catches: the scheduled sweep removing keys that died inside the retention
// window or still-active keys, and ttl <= 0 deleting anything instead of
// disabling the sweep.
func TestPurgeDeadKeys_HonoursTTL(t *testing.T) {
	db := openServicePG(t)
	svc := newAdminTestSvc(db, authz.NewPostgresStore(db))
	admin := auth.WithLocalAdmin(context.Background())

	tenant, err := svc.CreateTenant(admin, "purge-ttl-"+uuid.NewString(), "o-"+uuid.NewString()+"@example.com", models.TenantTypePersonal)
	require.NoError(t, err)
	mk := func() *models.APIKey {
		_, k, err := svc.CreateAPIKey(admin, tenant.ID, "k", nil, nil)
		require.NoError(t, err)
		return k
	}
	active, recentDead, oldDead := mk(), mk(), mk()
	setRevoked := func(id uuid.UUID, at time.Time) {
		require.NoError(t, db.Model(&models.APIKey{}).Where("id = ?", id).Update("revoked_at", at).Error)
	}
	setRevoked(recentDead.ID, time.Now())
	setRevoked(oldDead.ID, time.Now().Add(-48*time.Hour))

	n, err := svc.PurgeDeadKeys(context.Background(), 0)
	require.NoError(t, err)
	require.Zero(t, n, "ttl 0 must be a no-op")
	require.True(t, keyIDs(t, admin, svc, tenant.ID)[oldDead.ID], "ttl 0 must not delete")

	_, err = svc.PurgeDeadKeys(context.Background(), 24*time.Hour)
	require.NoError(t, err)
	ids := keyIDs(t, admin, svc, tenant.ID)
	require.False(t, ids[oldDead.ID], "a key dead longer than the ttl must be purged")
	require.True(t, ids[recentDead.ID], "a key dead inside the ttl must survive")
	require.True(t, ids[active.ID], "an active key must survive")
}

// Catches: GetCleanupQueue / LintMemory honouring a tenant_id override from a
// non-admin, which would read another tenant's findings.
func TestCleanupQueueAndLint_NonAdminTenantOverrideForbidden(t *testing.T) {
	f := newAuthzFixture(t)
	ctxA := ctxFor(f.tenantA, f.subjA)

	_, err := f.svc.GetCleanupQueue(ctxA, 10, false, &f.tenantB)
	require.ErrorIs(t, err, apperr.ErrForbidden)
	_, err = f.svc.GetCleanupQueue(ctxA, 10, true, &f.tenantB)
	require.ErrorIs(t, err, apperr.ErrForbidden)
	_, err = f.svc.LintMemory(ctxA, nil, nil, &f.tenantB)
	require.ErrorIs(t, err, apperr.ErrForbidden)

	adminCtx := ctxFor(f.tenantA, f.admin)
	_, err = f.svc.GetCleanupQueue(adminCtx, 10, false, &f.tenantB)
	require.NoError(t, err, "admin keeps the override")
	_, err = f.svc.LintMemory(adminCtx, nil, nil, &f.tenantB)
	require.NoError(t, err, "admin keeps the override")
}
