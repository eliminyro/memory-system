//go:build integration

package service_test

import (
	"github.com/pgvector/pgvector-go"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/eliminyro/memory-system/internal/auth"
	"github.com/eliminyro/memory-system/internal/authz"
	"github.com/eliminyro/memory-system/internal/authzseed"
	"github.com/eliminyro/memory-system/internal/models"
	"github.com/eliminyro/memory-system/internal/repository"
	"github.com/eliminyro/memory-system/internal/service"
	"github.com/eliminyro/memory-system/internal/staleness"
)

// countStatements counts every statement gorm sends through db until the test ends.
func countStatements(t *testing.T, db *gorm.DB) func() int64 {
	t.Helper()
	var n atomic.Int64
	name := "qc:" + uuid.NewString()
	inc := func(*gorm.DB) { n.Add(1) }
	cb := db.Callback()
	require.NoError(t, cb.Query().Register(name, inc))
	require.NoError(t, cb.Create().Register(name, inc))
	require.NoError(t, cb.Update().Register(name, inc))
	require.NoError(t, cb.Raw().Register(name, inc))
	require.NoError(t, cb.Row().Register(name, inc))
	t.Cleanup(func() {
		_ = cb.Query().Remove(name)
		_ = cb.Create().Remove(name)
		_ = cb.Update().Remove(name)
		_ = cb.Raw().Remove(name)
		_ = cb.Row().Remove(name)
	})
	return n.Load
}

type perRequestFixture struct {
	db       *gorm.DB
	svc      *service.MemoryService
	store    authz.Store
	tenantID uuid.UUID
	subject  string
}

func newPerRequestFixture(t *testing.T) *perRequestFixture {
	t.Helper()
	db := openServicePG(t)
	store := authz.NewPostgresStore(db)
	svc := service.NewMemoryService(
		db,
		repository.NewDocumentRepository(db),
		repository.NewSectionRepository(db),
		service.NewFakeEmbedder(fakeDim),
		repository.NewTenantRepository(db),
		repository.NewAPIKeyRepository(db),
		repository.NewLintRepository(db),
		staleness.NewPolicyStore(db),
		repository.NewOverrideLogRepository(db),
		repository.NewCleanupQueueRepository(db),
		repository.NewInstanceConfigRepository(db),
		nil,
		store,
		service.WithEdgeRepository(repository.NewEdgeRepository(db)),
	)
	ten := models.Tenant{ID: uuid.New(), Name: "pr-" + uuid.NewString(), Type: models.TenantTypeShared}
	require.NoError(t, db.Create(&ten).Error)
	subj := "user-" + uuid.NewString()
	ctx := t.Context()
	require.NoError(t, store.Write(ctx, authzseed.TenantSystemEdge(ten.ID)))
	require.NoError(t, store.Write(ctx, authzseed.TenantMember(ten.ID, subj)))
	t.Cleanup(func() {
		db.Exec("DELETE FROM documents WHERE tenant_id = ?", ten.ID)
		db.Exec("DELETE FROM tenants WHERE id = ?", ten.ID)
	})
	return &perRequestFixture{db: db, svc: svc, store: store, tenantID: ten.ID, subject: subj}
}

func (f *perRequestFixture) doc(t *testing.T) uuid.UUID {
	t.Helper()
	d := &models.Document{ID: uuid.New(), TenantID: f.tenantID, Category: "learnings", Slug: "d-" + uuid.NewString(), Title: "d", DocType: "learning"}
	require.NoError(t, f.db.Create(d).Error)
	require.NoError(t, f.db.Create(&models.Section{DocumentID: d.ID, Ordinal: 0, Heading: strRef("h"), Content: "c", Embedding: pgvector.NewVector(make([]float32, fakeDim))}).Error)
	require.NoError(t, f.store.Write(t.Context(), authzseed.DocumentTenantEdge(d.ID, f.tenantID)))
	return d.ID
}

func (f *perRequestFixture) include(t *testing.T, from, to uuid.UUID) {
	t.Helper()
	require.NoError(t, f.db.Create(&models.Edge{
		TenantID: f.tenantID, SourceDocumentID: from, TargetDocumentID: to, EdgeType: models.EdgeIncludes,
	}).Error)
}

// expandStatements builds root -> fan children -> one leaf each and returns the
// statements one expanded read issues, plus the number of documents it included.
func (f *perRequestFixture) expandStatements(t *testing.T, fan int) (int64, int) {
	t.Helper()
	root := f.doc(t)
	for i := 0; i < fan; i++ {
		child := f.doc(t)
		f.include(t, root, child)
		f.include(t, child, f.doc(t))
	}
	ctx := auth.WithRequestMemo(auth.WithSubject(auth.WithTenantID(t.Context(), f.tenantID),
		auth.Subject{Type: auth.SubjectTypeUser, ID: f.subject}))

	statements := countStatements(t, f.db)
	view, err := f.svc.GetDocumentByIDExpanded(ctx, root, false, "", "", nil)
	require.NoError(t, err)
	return statements(), len(view.Includes)
}

// Include expansion costs a fixed number of statements per graph level, never
// per included document.
func TestIncludeExpansion_StatementsIndependentOfFanOut(t *testing.T) {
	f := newPerRequestFixture(t)
	small, includedSmall := f.expandStatements(t, 2)
	large, includedLarge := f.expandStatements(t, 12)
	require.Equal(t, 4, includedSmall)
	require.Equal(t, 24, includedLarge)
	require.Equal(t, small, large, "statements must not grow with the number of included documents")
}

func strRef(v string) *string { return &v }
