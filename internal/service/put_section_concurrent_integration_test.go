//go:build integration

package service_test

import (
	"context"
	"encoding/json"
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

func storeConcurrently(t *testing.T, f *historyFixture, ctx context.Context, slug string, n int) {
	t.Helper()
	var wg sync.WaitGroup
	errs := make([]error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			body := fmt.Sprintf("# Day\n\n## 11:%02d\nentry %d", i, i)
			_, errs[i] = f.svc.StoreDocument(ctx, "journal", nil, slug, body, false, "", nil, nil)
		}(i)
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		require.NoError(t, err, "writer %d", i)
	}
}

// TestStoreDocumentConcurrentCreate: first stores racing on a missing path all
// succeed and land on one document with every section.
func TestStoreDocumentConcurrentCreate(t *testing.T) {
	f, tid, ctx := newConcurrentFixture(t)
	slug := "2026-10-04"
	storeConcurrently(t, f, ctx, slug, 6)
	requireAllSections(t, f, ctx, tid, slug, 6)
}

// TestStoreDocumentConcurrentMerge: merge-mode stores racing on an existing
// document keep every section with a distinct ordinal.
func TestStoreDocumentConcurrentMerge(t *testing.T) {
	f, tid, ctx := newConcurrentFixture(t)
	slug := "2026-10-05"
	_, err := f.svc.StoreDocument(ctx, "journal", nil, slug, "# Day\n\n## 09:00\nseed", false, "", nil, nil)
	require.NoError(t, err)
	storeConcurrently(t, f, ctx, slug, 6)
	requireAllSections(t, f, ctx, tid, slug, 7)
}

// TestUpdateSectionConcurrentWithPutSection: put_section and update_section racing on
// one section all succeed, and the history "before" values chain: each write sees a
// distinct predecessor, so no write is lost.
func TestUpdateSectionConcurrentWithPutSection(t *testing.T) {
	f, tid, ctx := newConcurrentFixture(t)
	slug := "2026-10-06"
	seed, err := f.svc.PutSection(ctx, "journal", nil, slug, "09:00", "seed", nil)
	require.NoError(t, err)
	sectionID := seed.Document.Sections[0].ID

	const putters, updaters = 4, 4
	written := map[string]bool{}
	var wg sync.WaitGroup
	start := make(chan struct{})
	putErrs := make([]error, putters)
	updateErrs := make([]error, updaters)
	for i := 0; i < putters; i++ {
		c := fmt.Sprintf("put %d", i)
		written[c] = true
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, putErrs[i] = f.svc.PutSection(ctx, "journal", nil, slug, "09:00", c, nil)
		}(i)
	}
	for i := 0; i < updaters; i++ {
		c := fmt.Sprintf("update %d", i)
		written[c] = true
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, updateErrs[i] = f.svc.UpdateSection(ctx, sectionID, &c, nil, false, nil)
		}(i)
	}
	close(start)
	wg.Wait()
	for i, err := range putErrs {
		require.NoError(t, err, "put writer %d", i)
	}
	for i, err := range updateErrs {
		require.NoError(t, err, "update writer %d", i)
	}

	docID := requireAllSections(t, f, ctx, tid, slug, 1)
	var sections []models.Section
	require.NoError(t, f.db.Where("document_id = ? AND heading = ?", docID, "09:00").Find(&sections).Error)
	require.Len(t, sections, 1)
	require.Equal(t, sectionID, sections[0].ID)
	final := sections[0].Content
	require.True(t, written[final], "final content %q was never written", final)

	updates, overwrites, creates := 0, 0, 0
	var befores []string
	for _, r := range f.historyRows(t, docID) {
		switch r.OpType {
		case models.MutationOpCreate:
			creates++
		case models.MutationOpUpdateSection:
			require.NotNil(t, r.Before)
			require.NotNil(t, r.SectionID)
			require.Equal(t, sectionID, *r.SectionID)
			updates++
			var b struct {
				Content string `json:"content"`
			}
			require.NoError(t, json.Unmarshal([]byte(*r.Before), &b))
			befores = append(befores, b.Content)
		case models.MutationOpOverwrite:
			require.NotNil(t, r.Before)
			overwrites++
			var b struct {
				Sections []struct {
					Heading *string `json:"heading"`
					Content string  `json:"content"`
				} `json:"sections"`
			}
			require.NoError(t, json.Unmarshal([]byte(*r.Before), &b))
			for _, sec := range b.Sections {
				if sec.Heading != nil && *sec.Heading == "09:00" {
					befores = append(befores, sec.Content)
				}
			}
		default:
			t.Fatalf("unexpected history op %q", r.OpType)
		}
	}
	require.Equal(t, 1, creates, "one create row for the seed write")
	require.Equal(t, updaters, updates, "one update_section row per update")
	require.Equal(t, putters, overwrites, "one overwrite row per put_section")

	// Serialized writes form a chain: every prior value is read exactly once.
	want := []string{"seed"}
	for c := range written {
		if c != final {
			want = append(want, c)
		}
	}
	require.ElementsMatch(t, want, befores, "each write must read a distinct predecessor")
}
