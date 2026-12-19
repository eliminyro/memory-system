//go:build integration

package service_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	apperr "github.com/eliminyro/memory-system/internal/errors"
	"github.com/eliminyro/memory-system/internal/models"
)

func requireNoDeadlock(t *testing.T, err error, what string) {
	t.Helper()
	if err != nil {
		require.False(t, strings.Contains(err.Error(), "40P01") || strings.Contains(strings.ToLower(err.Error()), "deadlock"), "%s: %v", what, err)
	}
}

// TestMergeDocumentsConcurrentWithSectionWrites: a merge racing put_section and
// update_section on both documents neither deadlocks nor loses a successful write.
func TestMergeDocumentsConcurrentWithSectionWrites(t *testing.T) {
	f, tid, ctx := newConcurrentFixture(t)

	for round := 0; round < 5; round++ {
		slugA := fmt.Sprintf("2026-11-%02d", 2*round+1)
		slugB := fmt.Sprintf("2026-11-%02d", 2*round+2)
		var keep []uuid.UUID
		seedIDs := map[uuid.UUID]string{}
		var docA, docB uuid.UUID
		for _, slug := range []string{slugA, slugB} {
			for _, h := range []string{"09:00", "10:00"} {
				_, err := f.svc.PutSection(ctx, "journal", nil, slug, h, "seed "+slug+" "+h, nil)
				require.NoError(t, err)
			}
			var doc models.Document
			require.NoError(t, f.db.Where("tenant_id = ? AND slug = ? AND archived_at IS NULL", tid, slug).First(&doc).Error)
			var secs []models.Section
			require.NoError(t, f.db.Where("document_id = ?", doc.ID).Order("ordinal").Find(&secs).Error)
			require.Len(t, secs, 2)
			for _, s := range secs {
				keep = append(keep, s.ID)
				seedIDs[s.ID] = s.Content
			}
			if slug == slugA {
				docA = doc.ID
			} else {
				docB = doc.ID
			}
		}

		type write struct {
			section uuid.UUID
			content string
			err     error
		}
		var writes []*write
		var wg sync.WaitGroup
		start := make(chan struct{})
		var mergeErr error
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, mergeErr = f.svc.MergeDocuments(ctx, docB, docA, keep, nil)
		}()
		for i, id := range keep {
			for j := 0; j < 2; j++ {
				w := &write{section: id, content: fmt.Sprintf("update %d.%d", i, j)}
				writes = append(writes, w)
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					c := w.content
					_, w.err = f.svc.UpdateSection(ctx, w.section, &c, nil, false, nil)
				}()
			}
		}
		// put_section on the target's seed headings upserts in place.
		var puts []*write
		for _, h := range []string{"09:00", "10:00"} {
			w := &write{content: "put " + h}
			puts = append(puts, w)
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, w.err = f.svc.PutSection(ctx, "journal", nil, slugB, h, w.content, nil)
			}()
		}
		close(start)
		wg.Wait()

		require.NoError(t, mergeErr)

		var secs []models.Section
		require.NoError(t, f.db.Where("document_id = ?", docB).Find(&secs).Error)
		require.Len(t, secs, len(keep))
		ordinals := map[int]bool{}
		byID := map[uuid.UUID]string{}
		for _, s := range secs {
			ordinals[s.Ordinal] = true
			byID[s.ID] = s.Content
		}
		require.Len(t, ordinals, len(keep), "ordinals must be distinct")

		okContent := map[uuid.UUID]map[string]bool{}
		for _, w := range writes {
			requireNoDeadlock(t, w.err, "update_section")
			if w.err != nil {
				require.True(t, errors.Is(w.err, apperr.ErrNotFound), "update_section: %v", w.err)
				continue
			}
			if okContent[w.section] == nil {
				okContent[w.section] = map[string]bool{}
			}
			okContent[w.section][w.content] = true
		}
		for _, w := range puts {
			require.NoError(t, w.err, "put_section")
		}
		for id, contents := range okContent {
			final, present := byID[id]
			require.True(t, present, "section %s missing after merge", id)
			require.NotEqual(t, seedIDs[id], final, "successful write to %s was lost", id)
			require.True(t, contents[final] || strings.HasPrefix(final, "put "), "section %s has unexpected content %q", id, final)
		}

		var gone int64
		require.NoError(t, f.db.Model(&models.Document{}).Where("id = ?", docA).Count(&gone).Error)
		require.Zero(t, gone, "loser document must be deleted")
	}
}

// TestDocumentTitleAndDeleteConcurrentWithPutSection: renames, a delete and
// put_section on one document never deadlock; the delete's history snapshot holds
// every section a put committed to that document, and rename "before" titles chain.
func TestDocumentTitleAndDeleteConcurrentWithPutSection(t *testing.T) {
	f, tid, ctx := newConcurrentFixture(t)
	slug := "2026-11-20"
	seed, err := f.svc.PutSection(ctx, "journal", nil, slug, "09:00", "seed", nil)
	require.NoError(t, err)
	docID := seed.Document.ID
	var seedDoc models.Document
	require.NoError(t, f.db.First(&seedDoc, "id = ?", docID).Error)

	const putters, renamers = 6, 4
	var wg sync.WaitGroup
	start := make(chan struct{})
	putErrs := make([]error, putters)
	putDocs := make([]uuid.UUID, putters)
	renameErrs := make([]error, renamers)
	var deleteErr error
	for i := 0; i < putters; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			res, err := f.svc.PutSection(ctx, "journal", nil, slug, fmt.Sprintf("10:%02d", i), fmt.Sprintf("entry %d", i), nil)
			putErrs[i] = err
			if err == nil {
				putDocs[i] = res.Document.ID
			}
		}(i)
	}
	for i := 0; i < renamers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, renameErrs[i] = f.svc.UpdateDocumentTitle(ctx, docID, fmt.Sprintf("title %d", i), nil)
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		deleteErr = f.svc.DeleteDocument(ctx, "journal", nil, slug, nil)
	}()
	close(start)
	wg.Wait()

	requireNoDeadlock(t, deleteErr, "delete")
	require.NoError(t, deleteErr)
	for i := 0; i < putters; i++ {
		requireNoDeadlock(t, putErrs[i], fmt.Sprintf("put %d", i))
		require.NoError(t, putErrs[i], "put writer %d", i)
	}
	renamed := map[string]bool{}
	for i, err := range renameErrs {
		requireNoDeadlock(t, err, fmt.Sprintf("rename %d", i))
		if err != nil {
			require.True(t, errors.Is(err, apperr.ErrNotFound), "rename %d: %v", i, err)
			continue
		}
		renamed[fmt.Sprintf("title %d", i)] = true
	}

	var left int64
	require.NoError(t, f.db.Model(&models.Section{}).Where("document_id = ?", docID).Count(&left).Error)
	require.Zero(t, left, "deleted document must keep no sections")

	var snap struct {
		Title    string `json:"title"`
		Sections []struct {
			Heading *string `json:"heading"`
			Content string  `json:"content"`
		} `json:"sections"`
	}
	var titleBefores []string
	deletes := 0
	for _, row := range f.historyRows(t, docID) {
		switch row.OpType {
		case models.MutationOpDeleteDocument:
			deletes++
			require.NotNil(t, row.Before)
			require.NoError(t, json.Unmarshal([]byte(*row.Before), &snap))
		case models.MutationOpUpdateTitle:
			require.NotNil(t, row.Before)
			var b struct {
				Title string `json:"title"`
			}
			require.NoError(t, json.Unmarshal([]byte(*row.Before), &b))
			titleBefores = append(titleBefores, b.Title)
		}
	}
	require.Equal(t, 1, deletes, "delete must record one snapshot")

	// A put that returned this document committed before the delete, so its section is in the snapshot.
	inSnap := map[string]string{}
	for _, sec := range snap.Sections {
		require.NotNil(t, sec.Heading)
		inSnap[*sec.Heading] = sec.Content
	}
	require.Equal(t, "seed", inSnap["09:00"], "seed section missing from snapshot")
	for i := 0; i < putters; i++ {
		if putDocs[i] == docID {
			require.Equal(t, fmt.Sprintf("entry %d", i), inSnap[fmt.Sprintf("10:%02d", i)], "put %d committed but is not in the delete snapshot", i)
		}
	}

	// Renames serialize: each "before" is the previous title, so the befores plus the
	// title at deletion are the initial title and every successful new title, once each.
	require.Len(t, titleBefores, len(renamed))
	got := append(titleBefores, snap.Title)
	want := []string{seedDoc.Title}
	for title := range renamed {
		want = append(want, title)
	}
	require.ElementsMatch(t, want, got, "rename history does not chain")

	var docs []models.Document
	require.NoError(t, f.db.Where("tenant_id = ? AND category = 'journal' AND slug = ? AND archived_at IS NULL", tid, slug).Find(&docs).Error)
	require.LessOrEqual(t, len(docs), 1)
	if len(docs) == 1 {
		var secs []models.Section
		require.NoError(t, f.db.Where("document_id = ?", docs[0].ID).Find(&secs).Error)
		ordinals := map[int]bool{}
		for _, s := range secs {
			ordinals[s.Ordinal] = true
		}
		require.Len(t, ordinals, len(secs), "ordinals must be distinct")
	}
}

// TestWritersNeverNeedSecondConnectionInsideTx guards the pool-exhaustion deadlock:
// with a pool smaller than the number of concurrent writers, a transaction that
// asks the pool for another connection while holding a row lock never finishes.
func TestWritersNeverNeedSecondConnectionInsideTx(t *testing.T) {
	f, _, ctx := newConcurrentFixture(t)
	sqlDB, err := f.db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(3)

	slug := "2026-11-21"
	seed, err := f.svc.PutSection(ctx, "journal", nil, slug, "09:00", "seed", nil)
	require.NoError(t, err)

	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			switch i % 3 {
			case 0:
				_, _ = f.svc.PutSection(ctx, "journal", nil, slug, fmt.Sprintf("10:%02d", i), "entry", nil)
			case 1:
				_, _ = f.svc.UpdateDocumentTitle(ctx, seed.Document.ID, fmt.Sprintf("t%d", i), nil)
			default:
				_ = f.svc.DeleteDocument(ctx, "journal", nil, slug, nil)
			}
		}(i)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	close(start)
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("writers hung: a transaction is waiting for a second pool connection")
	}
}
