//go:build integration

package service_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/auth"
	"github.com/eliminyro/memory-system/internal/authz"
	"github.com/eliminyro/memory-system/internal/models"
)

// TestGrantTenantUser_AuthzWriteFailureRollsBack guards B11: on the direct
// autocommit path a failed access-tuple write used to be logged-and-swallowed,
// leaving a committed tenant_users row with NO membership tuple (no access) while
// returning success. The grant is now all-or-nothing: the tuple write hard-fails,
// the row rolls back, and the error propagates.
func TestGrantTenantUser_AuthzWriteFailureRollsBack(t *testing.T) {
	db := openServicePG(t)
	svc := newAdminTestSvc(db, authz.NewPostgresStore(db))
	ctx := auth.WithLocalAdmin(context.Background())

	// Shared tenant (default) so the personal single-owner rule doesn't interfere.
	tenant, err := svc.CreateTenant(ctx, "b11-"+uuid.NewString(), "")
	require.NoError(t, err)
	failTuples(t, db, "INSERT", fmt.Sprintf(
		"NEW.object_id = '%s' AND NEW.subject_id NOT LIKE 'svc:%%'", tenant.ID))

	email := "b11-" + uuid.NewString() + "@example.com"
	_, err = svc.GrantTenantUser(ctx, email, tenant.ID, models.TenantUserRoleMember)
	require.ErrorContains(t, err, "forced tuple failure", "a failed access-tuple write must surface, not be swallowed")

	var n int64
	require.NoError(t, db.Model(&models.TenantUser{}).Where("email = ?", email).Count(&n).Error)
	require.Equal(t, int64(0), n, "no tenant_users row may be committed without its access tuple")
}
