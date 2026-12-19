//go:build integration

package service_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/auth"
	"github.com/eliminyro/memory-system/internal/authz"
	"github.com/eliminyro/memory-system/internal/authzseed"
	apperr "github.com/eliminyro/memory-system/internal/errors"
	"github.com/eliminyro/memory-system/internal/models"
)

// A caller with no membership in the tenant must not merge its documents, and
// the documents stay untouched.
func TestMergeDocuments_RequiresEditorOnBothDocs(t *testing.T) {
	f := newHistoryFixture(t, true)
	tid, _, ctx := f.mkTenant(t, models.TenantTypeShared)
	winner, winSec := f.storeDoc(t, ctx)
	loser, _ := f.storeDoc(t, ctx)

	outsider := ctxFor(tid, "outsider-"+uuid.NewString())
	_, err := f.svc.MergeDocuments(outsider, winner, loser, []uuid.UUID{winSec}, nil)
	require.ErrorIs(t, err, apperr.ErrInvalidInput)

	var n int64
	require.NoError(t, f.db.Model(&models.Document{}).Where("id IN ?", []uuid.UUID{winner, loser}).Count(&n).Error)
	require.EqualValues(t, 2, n, "a refused merge must delete nothing")
}

// A merge records the winner as an overwrite and the loser as a document
// delete, both with the pre-merge snapshot.
func TestMergeDocuments_RecordsHistory(t *testing.T) {
	f := newHistoryFixture(t, true)
	f.setToggle(t, true)
	_, subj, ctx := f.mkTenant(t, models.TenantTypeShared)
	winner, winSec := f.storeDoc(t, ctx)
	loser, _ := f.storeDoc(t, ctx)

	_, err := f.svc.MergeDocuments(ctx, winner, loser, []uuid.UUID{winSec}, nil)
	require.NoError(t, err)

	type snapshot struct {
		Title    string `json:"title"`
		Sections []struct {
			Content string `json:"content"`
		} `json:"sections"`
	}
	check := func(docID uuid.UUID, op string) {
		t.Helper()
		rows := f.historyRows(t, docID)
		require.NotEmpty(t, rows)
		// Newest first; the merge row is the latest.
		require.Equal(t, op, rows[0].OpType)
		require.Equal(t, subj, rows[0].ActorSubject)
		require.NotNil(t, rows[0].Before)
		var snap snapshot
		require.NoError(t, json.Unmarshal([]byte(*rows[0].Before), &snap))
		require.Equal(t, "Title", snap.Title)
		require.Len(t, snap.Sections, 1)
		require.Equal(t, "some body text", snap.Sections[0].Content)
	}
	check(winner, models.MutationOpOverwrite)
	check(loser, models.MutationOpDeleteDocument)
}

// A plain tenant member is an editor of its documents but not a manager, so it
// cannot merge (a merge deletes a document); the documents stay.
func TestMergeDocuments_RequiresManager(t *testing.T) {
	f := newHistoryFixture(t, true)
	tid, _, ctx := f.mkTenant(t, models.TenantTypeShared)
	winner, winSec := f.storeDoc(t, ctx)
	loser, _ := f.storeDoc(t, ctx)
	member := "member-" + uuid.NewString()
	require.NoError(t, f.store.Write(context.Background(), authzseed.TenantMember(tid, member)))

	_, err := f.svc.MergeDocuments(ctxFor(tid, member), winner, loser, []uuid.UUID{winSec}, nil)
	require.ErrorIs(t, err, apperr.ErrInvalidInput)

	var n int64
	require.NoError(t, f.db.Model(&models.Document{}).Where("id IN ?", []uuid.UUID{winner, loser}).Count(&n).Error)
	require.EqualValues(t, 2, n)
}

// In the caller's own tenant a plain member cannot delete; a manager can.
func TestDeleteDocument_OwnTenantRequiresManager(t *testing.T) {
	f := newHistoryFixture(t, false)
	tid, _, ctx := f.mkTenant(t, models.TenantTypeShared)
	docID, _ := f.storeDoc(t, ctx)
	member := "member-" + uuid.NewString()
	require.NoError(t, f.store.Write(context.Background(), authzseed.TenantMember(tid, member)))
	memberCtx := ctxFor(tid, member)

	err := f.svc.DeleteDocumentByID(memberCtx, docID, nil)
	require.ErrorIs(t, err, apperr.ErrInvalidInput)
	var n int64
	require.NoError(t, f.db.Model(&models.Document{}).Where("id = ?", docID).Count(&n).Error)
	require.EqualValues(t, 1, n)

	require.NoError(t, f.svc.DeleteDocumentByID(ctx, docID, nil), "the fixture subject is a manager")
}

// Superseding archives the target and deletes its sections, so a plain member
// is refused and the sections stay; a manager succeeds and the removed content
// is recorded as a delete_document history row.
func TestCreateEdgeSupersedes_RequiresManagerAndRecordsHistory(t *testing.T) {
	f := newHistoryFixture(t, true)
	f.setToggle(t, true)
	tid, _, mgrCtx := f.mkTenant(t, models.TenantTypeShared)
	src, _ := f.storeDoc(t, mgrCtx)
	target, _ := f.storeDoc(t, mgrCtx)
	member := "member-" + uuid.NewString()
	require.NoError(t, f.store.Write(context.Background(), authzseed.TenantMember(tid, member)))

	_, err := f.svc.CreateEdge(ctxFor(tid, member), src, target, models.EdgeSupersedes, nil)
	require.ErrorIs(t, err, apperr.ErrInvalidInput)
	var sections int64
	require.NoError(t, f.db.Model(&models.Section{}).Where("document_id = ?", target).Count(&sections).Error)
	require.EqualValues(t, 1, sections, "a refused supersede keeps the target's sections")

	// A per-document editor (not a tenant member, so not a manager) is refused too.
	guest := "guest-" + uuid.NewString()
	require.NoError(t, f.store.Write(context.Background(), authzseed.DocumentEditor(src, guest)))
	require.NoError(t, f.store.Write(context.Background(), authzseed.DocumentEditor(target, guest)))
	_, err = f.svc.CreateEdge(ctxFor(tid, guest), src, target, models.EdgeSupersedes, nil)
	require.ErrorIs(t, err, apperr.ErrInvalidInput)
	require.NoError(t, f.db.Model(&models.Section{}).Where("document_id = ?", target).Count(&sections).Error)
	require.EqualValues(t, 1, sections)

	res, err := f.svc.CreateEdge(mgrCtx, src, target, models.EdgeSupersedes, nil)
	require.NoError(t, err)
	require.True(t, res.TargetArchived)
	rows := f.historyRows(t, target)
	require.NotEmpty(t, rows)
	require.Equal(t, models.MutationOpDeleteDocument, rows[0].OpType)
	require.NotNil(t, rows[0].Before)
	require.Contains(t, *rows[0].Before, "some body text")
}

// An admin creating a key without naming a user gets the tenant's single owner;
// zero or several owners is an input error.
func TestCreateAPIKey_AdminDefaultsToSingleOwner(t *testing.T) {
	db := openServicePG(t)
	store := authz.NewPostgresStore(db)
	svc := newAdminTestSvc(db, store)
	adminCtx := auth.WithLocalAdmin(context.Background())

	one, err := svc.CreateTenant(adminCtx, "one-"+uuid.NewString(), "own-"+uuid.NewString()+"@example.com", models.TenantTypePersonal)
	require.NoError(t, err)
	var owner models.TenantUser
	require.NoError(t, db.Where("tenant_id = ?", one.ID).First(&owner).Error)
	_, key, err := svc.CreateAPIKey(adminCtx, one.ID, "k", nil, nil)
	require.NoError(t, err)
	require.NotNil(t, key.SubjectID)
	require.Equal(t, owner.ID.String(), *key.SubjectID)

	none, err := svc.CreateTenant(adminCtx, "none-"+uuid.NewString(), "", models.TenantTypePersonal)
	require.NoError(t, err)
	_, _, err = svc.CreateAPIKey(adminCtx, none.ID, "k", nil, nil)
	require.ErrorContains(t, err, "no owner")

	many, err := svc.CreateTenant(adminCtx, "many-"+uuid.NewString(), "", models.TenantTypePersonal)
	require.NoError(t, err)
	for i := 0; i < 2; i++ {
		u := models.TenantUser{ID: uuid.New(), Email: uuid.NewString() + "@x", TenantID: many.ID, Role: models.TenantUserRoleOwner}
		require.NoError(t, db.Create(&u).Error)
		require.NoError(t, store.Write(context.Background(), authzseed.TenantOwner(many.ID, u.ID.String())))
	}
	_, _, err = svc.CreateAPIKey(adminCtx, many.ID, "k", nil, nil)
	require.ErrorContains(t, err, "several owners")
}
