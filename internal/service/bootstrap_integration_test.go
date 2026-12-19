//go:build integration

package service_test

import (
	"bytes"
	"context"
	"errors"
	apperr "github.com/eliminyro/memory-system/internal/errors"
	"log/slog"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/eliminyro/memory-system/internal/auth"
	"github.com/eliminyro/memory-system/internal/authz"
	"github.com/eliminyro/memory-system/internal/authzseed"
	"github.com/eliminyro/memory-system/internal/models"
	"github.com/eliminyro/memory-system/internal/service"
)

// clearAdmins removes every system:memory#admin tuple so a test starts from an
// un-bootstrapped instance. system:memory is a global singleton object (not
// tenant-scoped), so it cannot be isolated by a random UUID like other fixtures;
// the integration suite runs with -p 1, so this global reset is safe. Cleanup
// re-runs it so the reset does not leak into later tests.
func clearAdmins(t *testing.T, db *gorm.DB) {
	t.Helper()
	del := func() {
		db.Exec("DELETE FROM relation_tuples WHERE object_type = ? AND object_id = ? AND relation = ?",
			authz.TypeSystem, authz.SystemObjectID, authz.RelAdmin)
	}
	del()
	t.Cleanup(del)
}

func systemAdminTuples(t *testing.T, store authz.Store) []authz.Tuple {
	t.Helper()
	got, err := store.ReadByObjectRelation(context.Background(), authz.TypeSystem, authz.SystemObjectID, authz.RelAdmin)
	require.NoError(t, err)
	return got
}

// TestBootstrapEmptyInstanceValidToken: an empty instance with the correct token
// provisions the first tenant + admin key and seeds system:memory#admin.
func TestBootstrapEmptyInstanceValidToken(t *testing.T) {
	db := openServicePG(t)
	clearAdmins(t, db)
	store := authz.NewPostgresStore(db)
	svc := newAdminTestSvc(db, store)
	svc.BootstrapToken = "s3cr3t"

	spec := service.BootstrapSpec{
		TenantName:  "admin-" + uuid.NewString(),
		TenantEmail: uuid.NewString() + "@example.test",
		AdminEmail:  uuid.NewString() + "@example.test",
		KeyLabel:    "admin",
	}
	plaintext, key, err := svc.Bootstrap(context.Background(), "s3cr3t", spec)
	require.NoError(t, err)
	require.NotEmpty(t, plaintext)
	require.NotNil(t, key)

	has, err := svc.HasAnyAdmin(context.Background())
	require.NoError(t, err)
	require.True(t, has)

	// The admin tuple is granted to the admin user the key belongs to.
	requireTuple(t, store, authzseed.SystemAdmin(authzseed.APIKeySubjectID(*key)))
}

// TestBootstrapAlreadyAdminRejects: bootstrap is one-shot — a second attempt on an
// instance that already has an admin is rejected and provisions nothing.
func TestBootstrapAlreadyAdminRejects(t *testing.T) {
	db := openServicePG(t)
	clearAdmins(t, db)
	store := authz.NewPostgresStore(db)
	svc := newAdminTestSvc(db, store)
	svc.BootstrapToken = "s3cr3t"

	_, _, err := svc.Bootstrap(context.Background(), "s3cr3t", service.BootstrapSpec{
		TenantName: "admin-" + uuid.NewString(), AdminEmail: uuid.NewString() + "@example.test",
	})
	require.NoError(t, err)

	before := len(systemAdminTuples(t, store))

	plaintext, key, err := svc.Bootstrap(context.Background(), "s3cr3t", service.BootstrapSpec{
		TenantName: "admin-" + uuid.NewString(), AdminEmail: uuid.NewString() + "@example.test",
	})
	require.ErrorIs(t, err, service.ErrAlreadyBootstrapped)
	require.Empty(t, plaintext)
	require.Nil(t, key)
	require.Equal(t, before, len(systemAdminTuples(t, store)), "rejected bootstrap must not add an admin")
}

// TestBootstrapRace: many concurrent valid-token bootstraps against an empty
// instance yield exactly one admin (advisory-lock serialization, design D2).
func TestBootstrapRace(t *testing.T) {
	db := openServicePG(t)
	clearAdmins(t, db)
	store := authz.NewPostgresStore(db)
	svc := newAdminTestSvc(db, store)
	svc.BootstrapToken = "s3cr3t"

	const n = 8
	errs := make([]error, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer wg.Done()
			_, _, errs[i] = svc.Bootstrap(context.Background(), "s3cr3t", service.BootstrapSpec{
				TenantName: "admin-" + uuid.NewString(), AdminEmail: uuid.NewString() + "@example.test",
			})
		}(i)
	}
	wg.Wait()

	var success, rejected int
	for _, err := range errs {
		switch {
		case err == nil:
			success++
		case errors.Is(err, service.ErrAlreadyBootstrapped):
			rejected++
		default:
			t.Fatalf("unexpected bootstrap error: %v", err)
		}
	}
	require.Equal(t, 1, success, "exactly one bootstrap must win the race")
	require.Equal(t, n-1, rejected, "all other bootstraps must be rejected as already-bootstrapped")
	require.Len(t, systemAdminTuples(t, store), 1, "exactly one system#admin tuple must exist")
}

// TestBootstrapNoLog: the plaintext admin key is never written to the log on a
// successful bootstrap.
func TestBootstrapNoLog(t *testing.T) {
	db := openServicePG(t)
	clearAdmins(t, db)
	store := authz.NewPostgresStore(db)
	svc := newAdminTestSvc(db, store)
	svc.BootstrapToken = "s3cr3t"

	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })

	plaintext, _, err := svc.Bootstrap(context.Background(), "s3cr3t", service.BootstrapSpec{
		TenantName: "admin-" + uuid.NewString(), AdminEmail: uuid.NewString() + "@example.test",
	})
	require.NoError(t, err)
	require.NotEmpty(t, plaintext)
	require.NotContains(t, buf.String(), plaintext, "plaintext admin key must never be logged")
}

// TestBootstrapAdminEmailSeedsWhenOAuthConfigured: with OAuth configured and an
// AdminEmail supplied, Bootstrap maps the email to the new personal tenant as its
// owner — a tenant_users row plus the tenant owner tuple (personal-owner-role) —
// so the operator can log in via /ui. Uses a local-admin context (no token on that path).
func TestBootstrapAdminEmailSeedsWhenOAuthConfigured(t *testing.T) {
	db := openServicePG(t)
	clearAdmins(t, db)
	store := authz.NewPostgresStore(db)
	svc := newAdminTestSvc(db, store)
	svc.OAuthConfigured = true

	adminCtx := auth.WithLocalAdmin(context.Background())
	email := uuid.NewString() + "@example.test"
	_, key, err := svc.Bootstrap(adminCtx, "", service.BootstrapSpec{
		TenantName: "admin-" + uuid.NewString(),
		AdminEmail: email,
	})
	require.NoError(t, err)
	require.NotNil(t, key)

	users, err := svc.ListTenantUsers(adminCtx, key.TenantID)
	require.NoError(t, err)
	require.Len(t, users, 1, "the admin email must be mapped to the new tenant")
	require.Equal(t, email, users[0].Email)
	// The founding personal tenant makes its operator an owner, not an admin
	// (personal-owner-role); system-wide reach comes from system#admin instead.
	require.Equal(t, models.TenantUserRoleOwner, users[0].Role)
	requireTuple(t, store, authzseed.TenantOwner(key.TenantID, users[0].ID.String()))
	requireNoTuple(t, store, authzseed.TenantAdmin(key.TenantID, users[0].ID.String()))
}

// TestBootstrapAdminEmailBecomesSystemAdmin: with OAuth configured and an
// AdminEmail supplied, Bootstrap grants that email system:memory#admin on the SAME
// subject id the OAuth UserContextBridge resolves it to (tenant_users.id) — so the
// founding operator reaches the admin console after logging in via /ui (design D1).
// The setup key belongs to that same user, so exactly one system#admin tuple exists.
func TestBootstrapAdminEmailBecomesSystemAdmin(t *testing.T) {
	db := openServicePG(t)
	clearAdmins(t, db)
	store := authz.NewPostgresStore(db)
	svc := newAdminTestSvc(db, store)
	svc.OAuthConfigured = true

	adminCtx := auth.WithLocalAdmin(context.Background())
	email := uuid.NewString() + "@example.test"
	_, key, err := svc.Bootstrap(adminCtx, "", service.BootstrapSpec{
		TenantName: "admin-" + uuid.NewString(),
		AdminEmail: email,
	})
	require.NoError(t, err)
	require.NotNil(t, key)

	users, err := svc.ListTenantUsers(adminCtx, key.TenantID)
	require.NoError(t, err)
	require.Len(t, users, 1)
	subject := users[0].ID.String()

	// The tenant_users.id subject holds system:memory#admin (store-level tuple)...
	requireTuple(t, store, authzseed.SystemAdmin(subject))
	// ...and IsAdmin agrees for a context carrying that subject, exactly as the OAuth
	// login path presents it (UserContextBridge -> auth.WithSubject).
	subjCtx := auth.WithSubject(context.Background(), auth.Subject{Type: auth.SubjectTypeUser, ID: subject})
	require.True(t, svc.IsAdmin(subjCtx), "founding email subject must be recognized as system admin")

	// Exactly one system#admin tuple: the admin user, who also owns the setup key.
	require.Len(t, systemAdminTuples(t, store), 1)
	require.NotNil(t, key.SubjectID)
	require.Equal(t, subject, *key.SubjectID)
}

// TestBootstrapAdminUserWithoutOAuth: the admin user and their key are created
// the same way when OAuth is not configured (they just cannot log in via /ui).
func TestBootstrapAdminUserWithoutOAuth(t *testing.T) {
	db := openServicePG(t)
	clearAdmins(t, db)
	store := authz.NewPostgresStore(db)
	svc := newAdminTestSvc(db, store)
	svc.OAuthConfigured = false

	adminCtx := auth.WithLocalAdmin(context.Background())
	_, key, err := svc.Bootstrap(adminCtx, "", service.BootstrapSpec{
		TenantName: "admin-" + uuid.NewString(),
		AdminEmail: uuid.NewString() + "@example.test",
	})
	require.NoError(t, err)

	users, err := svc.ListTenantUsers(adminCtx, key.TenantID)
	require.NoError(t, err)
	require.Len(t, users, 1)
	require.Equal(t, users[0].ID.String(), *key.SubjectID)
	require.Len(t, systemAdminTuples(t, store), 1)
}

// The setup key belongs to the admin user named at setup: that user owns the
// tenant and holds system admin in their own right, and rotating the key keeps
// the subject.
func TestBootstrapKeyBelongsToAdminUser(t *testing.T) {
	db := openServicePG(t)
	clearAdmins(t, db)
	store := authz.NewPostgresStore(db)
	svc := newAdminTestSvc(db, store)
	svc.BootstrapToken = "s3cr3t"
	svc.OAuthConfigured = true
	adminCtx := auth.WithLocalAdmin(context.Background())

	email := "setup-" + uuid.NewString() + "@example.com"
	_, key, err := svc.Bootstrap(context.Background(), "s3cr3t", service.BootstrapSpec{
		TenantName: "admin-" + uuid.NewString(), AdminEmail: email,
	})
	require.NoError(t, err)
	var user models.TenantUser
	require.NoError(t, db.Where("email = ?", email).First(&user).Error)
	require.Equal(t, key.TenantID, user.TenantID)
	require.Equal(t, models.TenantUserRoleOwner, user.Role)
	require.NotNil(t, key.SubjectID)
	require.Equal(t, user.ID.String(), *key.SubjectID, "the setup key is the admin user's key")
	require.True(t, svc.IsAdmin(ctxFor(key.TenantID, user.ID.String())))
	requireTuple(t, store, authzseed.TenantOwner(key.TenantID, user.ID.String()))

	_, rotated, err := svc.RotateAPIKey(adminCtx, key.ID, 0)
	require.NoError(t, err)
	require.NotNil(t, rotated.SubjectID)
	require.Equal(t, user.ID.String(), *rotated.SubjectID)
}

// Setup without an admin email is refused and creates nothing.
func TestBootstrapRefusesWithoutAdminEmail(t *testing.T) {
	db := openServicePG(t)
	clearAdmins(t, db)
	store := authz.NewPostgresStore(db)
	svc := newAdminTestSvc(db, store)
	svc.BootstrapToken = "s3cr3t"

	name := "admin-" + uuid.NewString()
	_, key, err := svc.Bootstrap(context.Background(), "s3cr3t", service.BootstrapSpec{TenantName: name})
	require.ErrorIs(t, err, apperr.ErrInvalidInput)
	require.Nil(t, key)

	var tenants int64
	require.NoError(t, db.Model(&models.Tenant{}).Where("name = ?", name).Count(&tenants).Error)
	require.Zero(t, tenants, "no tenant may be created")
	require.Empty(t, systemAdminTuples(t, store), "no admin may be created")
}

// Reset removes the setup key and every system admin tuple, but not the admin
// user's own other keys nor another admin's keys.
func TestResetBootstrapDeletesOnlySetupKey(t *testing.T) {
	db := openServicePG(t)
	clearAdmins(t, db)
	store := authz.NewPostgresStore(db)
	svc := newAdminTestSvc(db, store)
	adminCtx := auth.WithLocalAdmin(context.Background())

	_, setupKey, err := svc.Bootstrap(adminCtx, "", service.BootstrapSpec{
		TenantName: "admin-" + uuid.NewString(), AdminEmail: uuid.NewString() + "@example.test",
	})
	require.NoError(t, err)
	// The setup admin's own later key (bound to the same user).
	_, ownKey, err := svc.CreateAPIKey(adminCtx, setupKey.TenantID, "own", nil, nil)
	require.NoError(t, err)
	other, err := svc.CreateTenant(adminCtx, "other-"+uuid.NewString(), uuid.NewString()+"@example.test", models.TenantTypePersonal)
	require.NoError(t, err)
	var otherUser models.TenantUser
	require.NoError(t, db.Where("tenant_id = ?", other.ID).First(&otherUser).Error)
	require.NoError(t, store.Write(context.Background(), authzseed.SystemAdmin(otherUser.ID.String())))
	_, otherKey, err := svc.CreateAPIKey(adminCtx, other.ID, "k", nil, nil)
	require.NoError(t, err)

	require.NoError(t, svc.ResetBootstrap(adminCtx))

	exists := func(id uuid.UUID) int64 {
		var n int64
		require.NoError(t, db.Model(&models.APIKey{}).Where("id = ?", id).Count(&n).Error)
		return n
	}
	require.Zero(t, exists(setupKey.ID), "the setup key is deleted")
	require.EqualValues(t, 1, exists(ownKey.ID), "the admin user's own key survives")
	require.EqualValues(t, 1, exists(otherKey.ID), "another admin's key survives")
	require.Empty(t, systemAdminTuples(t, store))
}

// Setup, reset, then setup again with the same admin email reuses the admin user
// and tenant; the new key is that user's and the user is admin again.
func TestBootstrapAfterResetWithSameEmail(t *testing.T) {
	db := openServicePG(t)
	clearAdmins(t, db)
	store := authz.NewPostgresStore(db)
	svc := newAdminTestSvc(db, store)
	adminCtx := auth.WithLocalAdmin(context.Background())
	spec := service.BootstrapSpec{TenantName: "admin-" + uuid.NewString(), AdminEmail: "Again-" + uuid.NewString() + "@Example.test"}

	_, first, err := svc.Bootstrap(adminCtx, "", spec)
	require.NoError(t, err)
	require.NoError(t, svc.ResetBootstrap(adminCtx))

	_, second, err := svc.Bootstrap(adminCtx, "", spec)
	require.NoError(t, err)
	require.Equal(t, first.TenantID, second.TenantID, "the existing tenant is reused")
	require.NotNil(t, second.SubjectID)
	require.Equal(t, *first.SubjectID, *second.SubjectID, "the existing admin user is reused")
	require.True(t, svc.IsAdmin(ctxFor(second.TenantID, *second.SubjectID)))
	var stored models.APIKey
	require.NoError(t, db.First(&stored, "id = ?", second.ID).Error)
	require.True(t, stored.SetupKey, "the new key is the setup key")

	// The reused user's tenant name is fixed: naming another one is refused.
	require.NoError(t, svc.ResetBootstrap(adminCtx))
	_, _, err = svc.Bootstrap(adminCtx, "", service.BootstrapSpec{TenantName: "other-" + uuid.NewString(), AdminEmail: spec.AdminEmail})
	require.ErrorIs(t, err, apperr.ErrInvalidInput)
}

// A tenant name that is already taken is an input error, not a 500.
func TestBootstrapTenantNameTakenIsInputError(t *testing.T) {
	db := openServicePG(t)
	clearAdmins(t, db)
	store := authz.NewPostgresStore(db)
	svc := newAdminTestSvc(db, store)
	adminCtx := auth.WithLocalAdmin(context.Background())

	name := "taken-" + uuid.NewString()
	_, err := svc.CreateTenant(adminCtx, name, "", models.TenantTypeShared)
	require.NoError(t, err)

	_, key, err := svc.Bootstrap(adminCtx, "", service.BootstrapSpec{TenantName: name, AdminEmail: uuid.NewString() + "@example.test"})
	require.ErrorIs(t, err, apperr.ErrInvalidInput)
	require.Nil(t, key)
}
