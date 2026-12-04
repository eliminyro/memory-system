package service

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/auth"
	"github.com/eliminyro/memory-system/internal/authz"
	"github.com/eliminyro/memory-system/internal/authzseed"
	"github.com/eliminyro/memory-system/internal/models"
)

// TestIncomingGrants guards the "shared with me" list: a document in a tenant the
// caller can already read is not shared with them, and a document without a grant
// never appears.
func TestIncomingGrants(t *testing.T) {
	member, foreign := uuid.New(), uuid.New()
	inMember := models.Document{ID: uuid.New(), TenantID: member, Category: "a", Slug: "own"}
	shared := models.Document{ID: uuid.New(), TenantID: foreign, TenantName: "alice", Category: "a", Slug: "doc", Title: "Doc"}
	ungranted := models.Document{ID: uuid.New(), TenantID: foreign, Category: "a", Slug: "other"}
	rels := map[uuid.UUID]string{inMember.ID: authz.RelViewer, shared.ID: authz.RelEditor}

	got := incomingGrants([]models.Document{inMember, shared, ungranted}, []uuid.UUID{member}, rels)
	require.Len(t, got, 1)
	require.Equal(t, shared.ID, got[0].DocumentID)
	require.Equal(t, authz.RelEditor, got[0].Relation)
	require.Equal(t, "alice", got[0].TenantName)
}

// newACLUnitSvc builds a service wired only with an in-memory authz store — no
// database at all — enough to exercise the pure ceiling-decision logic
// (canGrantTenantRelation, CanManageTenant) in isolation. Mirrors
// newBootstrapUnitSvc in bootstrap_test.go.
func newACLUnitSvc(store authz.Store) *MemoryService {
	return NewMemoryService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, store)
}

// TestCanGrantTenantRelation covers the grant-ceiling matrix (design.md §6):
// viewer/member require manager+; manager requires tenant#admin/system admin;
// a manager may never appoint another manager or admin.
func TestCanGrantTenantRelation(t *testing.T) {
	tenantID := uuid.New()

	t.Run("local admin bypasses every ceiling", func(t *testing.T) {
		svc := newACLUnitSvc(authz.NewMemoryStore())
		ctx := auth.WithLocalAdmin(context.Background())
		require.True(t, svc.canGrantTenantRelation(ctx, tenantID, authz.RelViewer))
		require.True(t, svc.canGrantTenantRelation(ctx, tenantID, authz.RelMember))
		require.True(t, svc.canGrantTenantRelation(ctx, tenantID, authz.RelManager))
	})

	t.Run("system admin subject can appoint managers via the system-edge derivation", func(t *testing.T) {
		store := authz.NewMemoryStore()
		svc := newACLUnitSvc(store)
		admin := "admin-" + uuid.NewString()
		require.NoError(t, store.Write(context.Background(), authzseed.SystemAdmin(admin)))
		require.NoError(t, store.Write(context.Background(), authzseed.TenantSystemEdge(tenantID)))
		ctx := auth.WithSubject(context.Background(), auth.Subject{Type: auth.SubjectTypeUser, ID: admin})
		require.True(t, svc.canGrantTenantRelation(ctx, tenantID, authz.RelManager), "system admin must be able to appoint a manager")
		require.True(t, svc.canGrantTenantRelation(ctx, tenantID, authz.RelViewer))
		require.True(t, svc.canGrantTenantRelation(ctx, tenantID, authz.RelMember))
	})

	t.Run("tenant admin can appoint managers", func(t *testing.T) {
		store := authz.NewMemoryStore()
		svc := newACLUnitSvc(store)
		subj := "adm-" + uuid.NewString()
		require.NoError(t, store.Write(context.Background(), authzseed.TenantAdmin(tenantID, subj)))
		ctx := auth.WithSubject(context.Background(), auth.Subject{Type: auth.SubjectTypeUser, ID: subj})
		require.True(t, svc.canGrantTenantRelation(ctx, tenantID, authz.RelManager), "tenant admin must be able to appoint a manager")
		require.True(t, svc.canGrantTenantRelation(ctx, tenantID, authz.RelViewer))
		require.True(t, svc.canGrantTenantRelation(ctx, tenantID, authz.RelMember))
	})

	t.Run("manager can grant viewer/member but NOT manager", func(t *testing.T) {
		store := authz.NewMemoryStore()
		svc := newACLUnitSvc(store)
		subj := "mgr-" + uuid.NewString()
		require.NoError(t, store.Write(context.Background(), authzseed.TenantManager(tenantID, subj)))
		ctx := auth.WithSubject(context.Background(), auth.Subject{Type: auth.SubjectTypeUser, ID: subj})
		require.True(t, svc.canGrantTenantRelation(ctx, tenantID, authz.RelViewer))
		require.True(t, svc.canGrantTenantRelation(ctx, tenantID, authz.RelMember))
		require.False(t, svc.canGrantTenantRelation(ctx, tenantID, authz.RelManager), "a manager must NOT be able to appoint another manager")
	})

	t.Run("plain member cannot grant anything", func(t *testing.T) {
		store := authz.NewMemoryStore()
		svc := newACLUnitSvc(store)
		subj := "mem-" + uuid.NewString()
		require.NoError(t, store.Write(context.Background(), authzseed.TenantMember(tenantID, subj)))
		ctx := auth.WithSubject(context.Background(), auth.Subject{Type: auth.SubjectTypeUser, ID: subj})
		require.False(t, svc.canGrantTenantRelation(ctx, tenantID, authz.RelViewer))
		require.False(t, svc.canGrantTenantRelation(ctx, tenantID, authz.RelMember))
		require.False(t, svc.canGrantTenantRelation(ctx, tenantID, authz.RelManager))
	})

	t.Run("subjectless denied", func(t *testing.T) {
		svc := newACLUnitSvc(authz.NewMemoryStore())
		ctx := context.Background()
		require.False(t, svc.canGrantTenantRelation(ctx, tenantID, authz.RelViewer))
		require.False(t, svc.canGrantTenantRelation(ctx, tenantID, authz.RelManager))
	})

	t.Run("unknown relation always denies even for admin", func(t *testing.T) {
		svc := newACLUnitSvc(authz.NewMemoryStore())
		ctx := auth.WithLocalAdmin(context.Background())
		require.False(t, svc.canGrantTenantRelation(ctx, tenantID, "owner"))
	})
}

// TestTenantGrantTupleMapping proves each accepted relation maps to the
// matching authzseed constructor (design.md §2/§5).
func TestTenantGrantTupleMapping(t *testing.T) {
	tenantID := uuid.New()
	subj := uuid.NewString()
	require.Equal(t, authzseed.TenantViewer(tenantID, subj), tenantGrantTuple(tenantID, subj, authz.RelViewer))
	require.Equal(t, authzseed.TenantMember(tenantID, subj), tenantGrantTuple(tenantID, subj, authz.RelMember))
	require.Equal(t, authzseed.TenantManager(tenantID, subj), tenantGrantTuple(tenantID, subj, authz.RelManager))
}

// TestDocumentGrantTupleMapping proves each accepted relation maps to the
// matching authzseed constructor (design.md §2/§5).
func TestDocumentGrantTupleMapping(t *testing.T) {
	docID := uuid.New()
	subj := uuid.NewString()
	require.Equal(t, authzseed.DocumentViewer(docID, subj), documentGrantTuple(docID, subj, authz.RelViewer))
	require.Equal(t, authzseed.DocumentEditor(docID, subj), documentGrantTuple(docID, subj, authz.RelEditor))
}

// TestGuestDocIDs guards the per-document grant read scope: only the caller's own
// direct viewer/editor tuples count, editor outranks viewer, a revoked grant
// disappears, and a tenant_id filter never widens to guest documents.
func TestGuestDocIDs(t *testing.T) {
	ctx := context.Background()
	store := authz.NewMemoryStore()
	svc := newACLUnitSvc(store)
	me := "guest-" + uuid.NewString()
	viewDoc, editDoc, bothDoc, otherUsersDoc := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	require.NoError(t, store.Write(ctx, authzseed.DocumentViewer(viewDoc, me)))
	require.NoError(t, store.Write(ctx, authzseed.DocumentEditor(editDoc, me)))
	require.NoError(t, store.Write(ctx, authzseed.DocumentViewer(bothDoc, me)))
	require.NoError(t, store.Write(ctx, authzseed.DocumentEditor(bothDoc, me)))
	require.NoError(t, store.Write(ctx, authzseed.DocumentViewer(otherUsersDoc, "someone-else")))
	// A tenant grant is a tenant-scope concern, never a guest document.
	require.NoError(t, store.Write(ctx, authzseed.TenantViewer(uuid.New(), me)))
	meCtx := auth.WithSubject(ctx, auth.Subject{Type: auth.SubjectTypeUser, ID: me})

	got, err := svc.guestDocIDs(meCtx, nil)
	require.NoError(t, err)
	require.ElementsMatch(t, []uuid.UUID{viewDoc, editDoc, bothDoc}, got)

	rels, err := svc.guestDocRelations(meCtx, nil)
	require.NoError(t, err)
	require.Equal(t, map[uuid.UUID]string{viewDoc: authz.RelViewer, editDoc: authz.RelEditor, bothDoc: authz.RelEditor}, rels)

	filter := uuid.New()
	got, err = svc.guestDocIDs(meCtx, &filter)
	require.NoError(t, err)
	require.Empty(t, got, "a tenant filter must not surface guest documents")

	require.NoError(t, store.Delete(ctx, authzseed.DocumentViewer(viewDoc, me)))
	got, err = svc.guestDocIDs(meCtx, nil)
	require.NoError(t, err)
	require.ElementsMatch(t, []uuid.UUID{editDoc, bothDoc}, got, "revoked grant drops out")

	got, err = svc.guestDocIDs(ctx, nil)
	require.NoError(t, err)
	require.Empty(t, got, "subjectless caller has no guest documents")
}
