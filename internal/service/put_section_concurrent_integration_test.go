//go:build integration

package service_test

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/models"
)

func newConcurrentFixture(t *testing.T) (*historyFixture, uuid.UUID, context.Context) {
	t.Helper()
	f := newHistoryFixture(t, true)
	f.setToggle(t, true)
	tid, _, ctx := f.mkTenant(t, models.TenantTypeShared)
	return f, tid, ctx
}

func putConcurrently(t *testing.T, f *historyFixture, ctx context.Context, slug string, n int) {
	t.Helper()
	var wg sync.WaitGroup
	errs := make([]error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, errs[i] = f.svc.PutSection(ctx, "journal", nil, slug, fmt.Sprintf("10:%02d", i), fmt.Sprintf("entry %d", i), nil)
		}(i)
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		require.NoError(t, err, "writer %d", i)
	}
}

// requireAllSections returns the ID of the single active document at the path.
func requireAllSections(t *testing.T, f *historyFixture, ctx context.Context, tid uuid.UUID, slug string, n int) uuid.UUID {
	t.Helper()
	var docs []models.Document
	require.NoError(t, f.db.Where("tenant_id = ? AND category = 'journal' AND slug = ? AND archived_at IS NULL", tid, slug).Find(&docs).Error)
	require.Len(t, docs, 1)

	view, err := f.svc.GetDocument(ctx, "journal", nil, slug, false, "", nil)
	require.NoError(t, err)
	require.Len(t, view.Sections, n)
	ordinals := map[int]bool{}
	contents := map[string]bool{}
	for _, s := range view.Sections {
		ordinals[s.Ordinal] = true
		contents[s.Content] = true
	}
	require.Len(t, ordinals, n, "ordinals must be distinct")
	require.Len(t, contents, n, "no section may be dropped or overwritten")
	return docs[0].ID
}

// TestPutSectionConcurrentCreate: first writers racing on a missing document all
// succeed, land on one document, and exactly one is recorded as the create.
func TestPutSectionConcurrentCreate(t *testing.T) {
	f, tid, ctx := newConcurrentFixture(t)
	slug := "2026-10-01"
	putConcurrently(t, f, ctx, slug, 6)
	docID := requireAllSections(t, f, ctx, tid, slug, 6)

	creates, overwrites := 0, 0
	for _, r := range f.historyRows(t, docID) {
		switch r.OpType {
		case models.MutationOpCreate:
			creates++
		case models.MutationOpOverwrite:
			overwrites++
		}
	}
	require.Equal(t, 1, creates, "only the winning insert is a create")
	require.Equal(t, 5, overwrites)
}

// TestPutSectionConcurrentAppend: appends racing on an existing document keep
// every section with a distinct ordinal.
func TestPutSectionConcurrentAppend(t *testing.T) {
	f, tid, ctx := newConcurrentFixture(t)
	slug := "2026-10-02"
	_, err := f.svc.PutSection(ctx, "journal", nil, slug, "09:00", "seed", nil)
	require.NoError(t, err)
	putConcurrently(t, f, ctx, slug, 6)
	requireAllSections(t, f, ctx, tid, slug, 7)
}

// TestPutSectionIgnoresSharedDocAtSamePath: a doc in the common pool at the same
// path does not block the caller from creating its own.
func TestPutSectionIgnoresSharedDocAtSamePath(t *testing.T) {
	f, tid, ctx := newConcurrentFixture(t)
	slug := "2026-10-03"
	boot := models.Tenant{ID: models.BootstrapTenantID, Name: "common-pool"}
	require.NoError(t, f.db.Where("id = ?", models.BootstrapTenantID).FirstOrCreate(&boot).Error)
	// A run killed before cleanup leaves the fixed-slug row behind.
	stale := f.db.Model(&models.Document{}).Select("id").
		Where("tenant_id = ? AND category = 'journal' AND subcategory IS NULL AND slug = ?", models.BootstrapTenantID, slug)
	require.NoError(t, f.db.Where("document_id IN (?)", stale).Delete(&models.Section{}).Error)
	require.NoError(t, f.db.Where("id IN (?)", stale).Delete(&models.Document{}).Error)
	shared := models.Document{
		TenantID: models.BootstrapTenantID, Category: "journal", Slug: slug, Title: slug,
		DocType: models.InferDocType("journal", nil, slug), ContentHash: "shared",
	}
	require.NoError(t, f.db.Create(&shared).Error)
	t.Cleanup(func() { _ = f.db.Delete(&models.Document{}, "id = ?", shared.ID).Error })

	res, err := f.svc.PutSection(ctx, "journal", nil, slug, "10:00", "mine", nil)
	require.NoError(t, err)
	require.Equal(t, tid, res.Document.TenantID)
	require.NotEqual(t, shared.ID, res.Document.ID)

	var sharedSections int64
	require.NoError(t, f.db.Model(&models.Section{}).Where("document_id = ?", shared.ID).Count(&sharedSections).Error)
	require.Zero(t, sharedSections, "the shared doc must not be written")
}
