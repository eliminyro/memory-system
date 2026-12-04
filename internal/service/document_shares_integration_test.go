//go:build integration

package service_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/auth"
	"github.com/eliminyro/memory-system/internal/authz"
	"github.com/eliminyro/memory-system/internal/models"
)

// TestDocumentShareByEmailReachesGrantee catches a grant/read subject mismatch: a
// document granted by email must be found by the request subject of that user
// (tenant_users.id), and the owner must see the grant while an unrelated user
// sees none.
func TestDocumentShareByEmailReachesGrantee(t *testing.T) {
	db := openServicePG(t)
	store := authz.NewPostgresStore(db)
	svc := newAdminTestSvc(db, store)
	adminCtx := auth.WithLocalAdmin(context.Background())

	personal, err := svc.CreateTenant(adminCtx, "share-own-"+uuid.NewString(), "", models.TenantTypePersonal)
	require.NoError(t, err)
	ownerTU, err := svc.GrantTenantUser(adminCtx, "own-"+uuid.NewString()+"@example.com", personal.ID, models.TenantUserRoleOwner)
	require.NoError(t, err)
	ownerCtx := ctxFor(personal.ID, ownerTU.ID.String())

	shared, err := svc.CreateTenant(adminCtx, "share-team-"+uuid.NewString(), "", models.TenantTypeShared)
	require.NoError(t, err)
	guestEmail := "guest-" + uuid.NewString() + "@example.com"
	guestTU, err := svc.GrantTenantUser(adminCtx, guestEmail, shared.ID, models.TenantUserRoleMember)
	require.NoError(t, err)
	guestCtx := ctxFor(shared.ID, guestTU.ID.String())
	strangerTU, err := svc.GrantTenantUser(adminCtx, "str-"+uuid.NewString()+"@example.com", shared.ID, models.TenantUserRoleMember)
	require.NoError(t, err)
	strangerCtx := ctxFor(shared.ID, strangerTU.ID.String())

	res, err := svc.StoreDocument(ownerCtx, "learnings", nil, "sh-"+uuid.NewString(), "# T\n\n## H\nbody", true, "seed", nil, nil)
	require.NoError(t, err)
	docID := res.Document.ID
	require.NoError(t, svc.GrantDocumentAccess(ownerCtx, docID, guestEmail, authz.RelViewer))

	incoming, err := svc.ListIncomingDocumentGrants(guestCtx)
	require.NoError(t, err)
	require.Len(t, incoming, 1)
	require.Equal(t, docID, incoming[0].DocumentID)
	_, err = svc.GetDocumentByID(guestCtx, docID, false, "", nil)
	require.NoError(t, err)

	shares, err := svc.ListOutgoingDocumentShares(ownerCtx)
	require.NoError(t, err)
	require.Len(t, shares, 1)
	require.Equal(t, docID, shares[0].DocumentID)
	require.Len(t, shares[0].Grants, 1)
	require.Equal(t, guestEmail, shares[0].Grants[0].Email)

	for name, c := range map[string]context.Context{"grantee": guestCtx, "stranger": strangerCtx} {
		other, err := svc.ListOutgoingDocumentShares(c)
		require.NoError(t, err)
		require.Empty(t, other, "%s manages no tenant holding the document", name)
	}

	// A document in a shared tenant: a plain member must not see its grants, a
	// manager of that tenant must.
	mgrTU, err := svc.GrantTenantUser(adminCtx, "mgr-"+uuid.NewString()+"@example.com", shared.ID, models.TenantUserRoleAdmin)
	require.NoError(t, err)
	mgrCtx := ctxFor(shared.ID, mgrTU.ID.String())
	teamDoc, err := svc.StoreDocument(mgrCtx, "learnings", nil, "team-"+uuid.NewString(), "# T\n\n## H\nbody", true, "seed", nil, nil)
	require.NoError(t, err)
	require.NoError(t, svc.GrantDocumentAccess(mgrCtx, teamDoc.Document.ID, guestEmail, authz.RelViewer))

	memberShares, err := svc.ListOutgoingDocumentShares(strangerCtx)
	require.NoError(t, err)
	require.Empty(t, memberShares, "plain member must not see grants on shared-tenant documents")

	mgrShares, err := svc.ListOutgoingDocumentShares(mgrCtx)
	require.NoError(t, err)
	require.Len(t, mgrShares, 1)
	require.Equal(t, teamDoc.Document.ID, mgrShares[0].DocumentID)
	require.Equal(t, guestEmail, mgrShares[0].Grants[0].Email)
}
