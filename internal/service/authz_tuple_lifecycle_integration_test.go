//go:build integration

package service_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/eliminyro/memory-system/internal/auth"
	"github.com/eliminyro/memory-system/internal/authz"
	"github.com/eliminyro/memory-system/internal/authzseed"
	"github.com/eliminyro/memory-system/internal/models"
)

// failTuples installs a trigger that makes the given change ("INSERT" or
// "DELETE") on relation_tuples fail inside Postgres whenever the SQL condition
// holds (written over NEW or OLD), for the life of the test. Tuple writes done
// through a transaction-bound store must roll back with the failure.
func failTuples(t *testing.T, db *gorm.DB, event, cond string) {
	t.Helper()
	name := "fail_tuple_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	require.NoError(t, db.Exec(fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger AS $$
		BEGIN RAISE EXCEPTION 'forced tuple failure'; END; $$ LANGUAGE plpgsql`, name)).Error)
	require.NoError(t, db.Exec(fmt.Sprintf(`CREATE TRIGGER %s BEFORE %s ON relation_tuples
		FOR EACH ROW WHEN (%s) EXECUTE FUNCTION %s()`, name, event, cond, name)).Error)
	t.Cleanup(func() {
		db.Exec("DROP TRIGGER IF EXISTS " + name + " ON relation_tuples")
		db.Exec("DROP FUNCTION IF EXISTS " + name + "()")
	})
}

func failTupleDelete(t *testing.T, db *gorm.DB, relation, subjectID string) {
	t.Helper()
	failTuples(t, db, "DELETE", fmt.Sprintf("OLD.relation = '%s' AND OLD.subject_id = '%s'", relation, subjectID))
}

// TestServicePrincipalNeverSystemAdmin guards the removed svc-admin grant: a
// tenant admin (granted or promoted at runtime) must not make the tenant's
// subject-less API key principal a system admin.
func TestServicePrincipalNeverSystemAdmin(t *testing.T) {
	db := openServicePG(t)
	store := authz.NewPostgresStore(db)
	svc := newAdminTestSvc(db, store)
	ctx := auth.WithLocalAdmin(context.Background())

	tenant, err := svc.CreateTenant(ctx, "h1-"+uuid.NewString(), "")
	require.NoError(t, err)
	svcAdmin := authzseed.SystemAdmin(authz.ServicePrincipalID(tenant.ID.String()))

	email := "h1-" + uuid.NewString() + "@example.com"
	_, err = svc.GrantTenantUser(ctx, email, tenant.ID, models.TenantUserRoleAdmin)
	require.NoError(t, err)
	requireNoTuple(t, store, svcAdmin)

	email2 := "h1b-" + uuid.NewString() + "@example.com"
	_, err = svc.GrantTenantUser(ctx, email2, tenant.ID, models.TenantUserRoleMember)
	require.NoError(t, err)
	_, err = svc.UpdateTenantUserRole(ctx, email2, models.TenantUserRoleAdmin)
	require.NoError(t, err)
	requireNoTuple(t, store, svcAdmin)
}

// TestUpdateTenantUserRole_DowngradeFailureRollsBack: when the admin-tuple
// delete of an admin->member downgrade fails, the role stays admin and the
// error surfaces.
func TestUpdateTenantUserRole_DowngradeFailureRollsBack(t *testing.T) {
	db := openServicePG(t)
	store := authz.NewPostgresStore(db)
	svc := newAdminTestSvc(db, store)
	ctx := auth.WithLocalAdmin(context.Background())

	tenant, err := svc.CreateTenant(ctx, "h2-"+uuid.NewString(), "")
	require.NoError(t, err)
	email := "h2-" + uuid.NewString() + "@example.com"
	tu, err := svc.GrantTenantUser(ctx, email, tenant.ID, models.TenantUserRoleAdmin)
	require.NoError(t, err)
	failTupleDelete(t, db, authz.RelAdmin, tu.ID.String())

	_, err = svc.UpdateTenantUserRole(ctx, email, models.TenantUserRoleMember)
	require.ErrorContains(t, err, "forced tuple failure")

	var got models.TenantUser
	require.NoError(t, db.Where("id = ?", tu.ID).First(&got).Error)
	require.Equal(t, models.TenantUserRoleAdmin, got.Role)
	requireTuple(t, store, authzseed.TenantAdmin(tenant.ID, tu.ID.String()))
}

// TestUpdateTenantUserRole_PromotionFailureLeavesNoAdminTuple: promoting a
// member writes tenant#admin first; when a later step fails, the transaction
// rolls back and the admin tuple must not survive (tuples were once written on
// the autocommit store, so a promotion that failed still granted admin).
func TestUpdateTenantUserRole_PromotionFailureLeavesNoAdminTuple(t *testing.T) {
	db := openServicePG(t)
	store := authz.NewPostgresStore(db)
	svc := newAdminTestSvc(db, store)
	ctx := auth.WithLocalAdmin(context.Background())

	tenant, err := svc.CreateTenant(ctx, "h4-"+uuid.NewString(), "")
	require.NoError(t, err)
	email := "h4-" + uuid.NewString() + "@example.com"
	tu, err := svc.GrantTenantUser(ctx, email, tenant.ID, models.TenantUserRoleMember)
	require.NoError(t, err)
	// A stray owner tuple makes the promotion's owner-tuple delete hit a real row.
	require.NoError(t, store.Write(context.Background(), authzseed.TenantOwner(tenant.ID, tu.ID.String())))
	failTupleDelete(t, db, authz.RelOwner, tu.ID.String())

	_, err = svc.UpdateTenantUserRole(ctx, email, models.TenantUserRoleAdmin)
	require.ErrorContains(t, err, "forced tuple failure")

	var got models.TenantUser
	require.NoError(t, db.Where("id = ?", tu.ID).First(&got).Error)
	require.Equal(t, models.TenantUserRoleMember, got.Role)
	requireNoTuple(t, store, authzseed.TenantAdmin(tenant.ID, tu.ID.String()))
}

// TestDeleteDocumentByID_PrunesTuples guards L2: deleting a document must prune
// its relation_tuples — both the document->tenant parent edge seeded at create
// and any per-document guest grant — since relation_tuples has no FK cascade to
// documents.
func TestDeleteDocumentByID_PrunesTuples(t *testing.T) {
	db := openServicePG(t)
	store := authz.NewPostgresStore(db)
	svc := newAdminTestSvc(db, store)
	ctx := auth.WithLocalAdmin(context.Background())

	tenant, err := svc.CreateTenant(ctx, "l2-"+uuid.NewString(), "")
	require.NoError(t, err)

	docCtx := auth.WithTenantID(ctx, tenant.ID)
	res, err := svc.StoreDocument(docCtx, "learnings", nil, "l2-doc-"+uuid.NewString(), "# T\n\nbody", true, "seed", nil, nil)
	require.NoError(t, err)
	docID := res.Document.ID

	// The document->tenant parent edge is seeded at create.
	requireTuple(t, store, authzseed.DocumentTenantEdge(docID, tenant.ID))

	// Grant a per-document guest editor.
	targetEmail := "l2-" + uuid.NewString() + "@example.com"
	targetTU, err := svc.GrantTenantUser(ctx, targetEmail, tenant.ID, models.TenantUserRoleMember)
	require.NoError(t, err)
	require.NoError(t, svc.GrantDocumentAccess(docCtx, docID, targetEmail, authz.RelEditor))
	requireTuple(t, store, authzseed.DocumentEditor(docID, targetTU.ID.String()))

	// Deleting the document prunes both its #tenant edge and #editor grant.
	require.NoError(t, svc.DeleteDocumentByID(docCtx, docID, nil))

	edges, err := store.ReadByObjectRelation(context.Background(), authz.TypeDocument, docID.String(), authz.RelTenant)
	require.NoError(t, err)
	require.Empty(t, edges, "document->tenant edge must be pruned on delete")

	editors, err := store.ReadByObjectRelation(context.Background(), authz.TypeDocument, docID.String(), authz.RelEditor)
	require.NoError(t, err)
	require.Empty(t, editors, "guest editor grant must be pruned on delete")
}
