//go:build integration

package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/authzseed"
	"github.com/eliminyro/memory-system/internal/models"
	"github.com/eliminyro/memory-system/internal/repository"
)

func (f *authzFixture) mkDoc(t *testing.T, ctx context.Context, category, text string) uuid.UUID {
	t.Helper()
	res, err := f.svc.StoreDocument(ctx, category, nil, "d-"+uuid.NewString(), "# T\n\n## H\n"+text, true, "seed", nil, nil)
	require.NoError(t, err)
	return res.Document.ID
}

func (f *authzFixture) link(t *testing.T, ctx context.Context, from, to uuid.UUID) {
	t.Helper()
	_, err := f.svc.CreateEdge(ctx, from, to, models.EdgeRelatesTo, nil)
	require.NoError(t, err)
}

func (f *authzFixture) setDocType(t *testing.T, id uuid.UUID, dt string) {
	t.Helper()
	require.NoError(t, f.db.Model(&models.Document{}).Where("id = ?", id).Update("doc_type", dt).Error)
}

func searchLinks(t *testing.T, f *authzFixture, ctx context.Context, token string, category, docType *string, limit int) []repository.SearchResult {
	t.Helper()
	res, err := f.svc.Search(ctx, token, category, nil, docType, limit, false, "", nil, false, true)
	require.NoError(t, err)
	return res
}

// splitLinks separates direct hits from linked ones. The fake embedder's random
// cosines let an unrelated doc pass the vector floor as a direct hit, so tests assert
// on the linked part and on membership of the direct part, never on exact totals.
func splitLinks(res []repository.SearchResult) (direct, linked []repository.SearchResult) {
	for _, r := range res {
		if r.ViaLink == nil {
			direct = append(direct, r)
		} else {
			linked = append(linked, r)
		}
	}
	return direct, linked
}

// requireLinkedLast fails when a direct hit follows a linked one.
func requireLinkedLast(t *testing.T, res []repository.SearchResult) {
	t.Helper()
	seenLinked := false
	for _, r := range res {
		if r.ViaLink != nil {
			seenLinked = true
		} else {
			require.False(t, seenLinked, "direct hit after a linked result")
		}
	}
}

// wantLinked is the doc set follow_links should add: candidates minus direct hits.
func wantLinked(direct []repository.SearchResult, candidates ...uuid.UUID) []uuid.UUID {
	d := map[uuid.UUID]bool{}
	for _, r := range direct {
		d[r.DocumentID] = true
	}
	var out []uuid.UUID
	for _, c := range candidates {
		if !d[c] {
			out = append(out, c)
		}
	}
	return out
}

func docIDs(rs []repository.SearchResult) []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(rs))
	for _, r := range rs {
		ids = append(ids, r.DocumentID)
	}
	return ids
}

// TestSearchFollowLinks_LinkedAfterDirect: a doc linked to a direct hit (either
// direction) is appended after all direct hits with via_link set; with the flag off
// no result carries via_link.
func TestSearchFollowLinks_LinkedAfterDirect(t *testing.T) {
	f := newAuthzFixture(t)
	ctx := ctxFor(f.tenantA, f.subjA)
	const token = "followlinksalpha"

	seed := f.mkDoc(t, ctx, "learnings", token+" body")
	out := f.mkDoc(t, ctx, "learnings", "outgoing neighbour text")
	in := f.mkDoc(t, ctx, "learnings", "incoming neighbour text")
	f.link(t, ctx, seed, out)
	_, err := f.svc.CreateEdge(ctx, in, seed, models.EdgeDependsOn, nil)
	require.NoError(t, err)

	off, err := f.svc.Search(ctx, token, nil, nil, nil, 20, false, "", nil, false, false)
	require.NoError(t, err)
	require.Contains(t, docIDs(off), seed)
	for _, r := range off {
		require.Nil(t, r.ViaLink)
	}

	on := searchLinks(t, f, ctx, token, nil, nil, 20)
	requireLinkedLast(t, on)
	direct, linked := splitLinks(on)
	require.Contains(t, docIDs(direct), seed)
	require.ElementsMatch(t, wantLinked(direct, out, in), docIDs(linked))
	cat, slug := f.catSlug(t, seed)
	for _, r := range linked {
		require.NotEqual(t, uuid.Nil, r.DocumentID)
		require.NotEqual(t, uuid.Nil, r.SectionID)
		require.Equal(t, f.tenantA, r.TenantID)
		require.Equal(t, "learnings", r.Category)
		require.NotEmpty(t, r.Slug)
		require.NotEmpty(t, r.DocTitle)
		want := models.EdgeRelatesTo
		if r.DocumentID == in {
			want = models.EdgeDependsOn
		}
		require.Equal(t, want, r.ViaLink.EdgeType)
		require.Equal(t, cat+"/"+slug, r.ViaLink.DocumentPath)
		require.Equal(t, repository.LinkedTier, r.Tier)
		require.Zero(t, r.Score)
		require.NotEmpty(t, r.Content)
	}
}

// TestSearchFollowLinks_SkipsSupersedesAndArchived: a supersedes edge is never
// followed and an archived link target is not returned.
func TestSearchFollowLinks_SkipsSupersedesAndArchived(t *testing.T) {
	f := newAuthzFixture(t)
	ctx := ctxFor(f.tenantA, f.subjA)
	const token = "followlinksbeta"

	seed := f.mkDoc(t, ctx, "learnings", token+" body")
	sup := f.mkDoc(t, ctx, "learnings", "superseded text")
	arch := f.mkDoc(t, ctx, "learnings", "archived text")
	live := f.mkDoc(t, ctx, "learnings", "live neighbour text")
	// supersede requires the manager role.
	require.NoError(t, f.store.Write(ctx, authzseed.TenantManager(f.tenantA, f.subjA)))
	_, err := f.svc.CreateEdge(ctx, seed, sup, models.EdgeSupersedes, nil)
	require.NoError(t, err)
	f.link(t, ctx, seed, arch)
	f.link(t, ctx, seed, live)
	require.NoError(t, f.db.Model(&models.Document{}).Where("id = ?", arch).Update("archived_at", time.Now()).Error)
	// supersedes also archives its target; reset it so only the edge type excludes it.
	require.NoError(t, f.db.Model(&models.Document{}).Where("id = ?", sup).Update("archived_at", nil).Error)

	_, linked := splitLinks(searchLinks(t, f, ctx, token, nil, nil, 20))
	ids := docIDs(linked)
	require.NotContains(t, ids, sup)
	require.NotContains(t, ids, arch)
	direct, _ := splitLinks(searchLinks(t, f, ctx, token, nil, nil, 20))
	require.ElementsMatch(t, wantLinked(direct, live), ids)
}

// TestSearchFollowLinks_UnreadableLinkedDocHidden: a caller who can read a doc only
// through a document grant never receives its linked docs they have no grant on.
func TestSearchFollowLinks_UnreadableLinkedDocHidden(t *testing.T) {
	f := newAuthzFixture(t)
	const token = "followlinksgamma"
	ownerCtx := ctxFor(f.tenantB, f.subjB)
	shared := f.mkDoc(t, ownerCtx, "learnings", token+" body")
	hidden := f.mkDoc(t, ownerCtx, "learnings", token+" hidden body")
	granted := f.mkDoc(t, ownerCtx, "learnings", "linked granted text")
	f.link(t, ownerCtx, shared, hidden)
	f.link(t, ownerCtx, shared, granted)

	guestCtx := ctxFor(f.tenantA, f.subjA)
	require.NoError(t, f.store.Write(guestCtx, authzseed.DocumentViewer(shared, f.subjA)))
	require.NoError(t, f.store.Write(guestCtx, authzseed.DocumentViewer(granted, f.subjA)))

	res := searchLinks(t, f, guestCtx, token, nil, nil, 20)
	ids := docIDs(res)
	require.NotContains(t, ids, hidden)
	require.Contains(t, ids, shared)
	require.Contains(t, ids, granted)
	requireLinkedLast(t, res)
}

// TestSearchFollowLinks_HiddenDocTypeAndCategoryFilters: a linked prompt doc stays out
// of an unfiltered search and shows under a doc_type filter; a category filter drops
// linked docs of another category (and, being a filter, lifts default_search hiding).
func TestSearchFollowLinks_HiddenDocTypeAndCategoryFilters(t *testing.T) {
	f := newAuthzFixture(t)
	ctx := ctxFor(f.tenantA, f.subjA)
	const token = "followlinksdelta"

	seed := f.mkDoc(t, ctx, "learnings", token+" seed")
	prompt := f.mkDoc(t, ctx, "learnings", "linked prompt text")
	f.setDocType(t, prompt, models.DocTypePrompt)
	other := f.mkDoc(t, ctx, "projects", "linked project text")
	f.link(t, ctx, seed, prompt)
	f.link(t, ctx, seed, other)

	unfiltered := docIDs(searchLinks(t, f, ctx, token, nil, nil, 20))
	require.Contains(t, unfiltered, other)
	require.NotContains(t, unfiltered, prompt, "prompt stays hidden")

	cat := "learnings"
	byCat := docIDs(searchLinks(t, f, ctx, token, &cat, nil, 20))
	require.NotContains(t, byCat, other, "category filter applies to linked docs")
	require.Contains(t, byCat, prompt, "a category filter lifts default_search hiding, as for direct hits")

	pseed := f.mkDoc(t, ctx, "learnings", token+" prompt seed")
	f.setDocType(t, pseed, models.DocTypePrompt)
	pl := f.mkDoc(t, ctx, "learnings", "second linked prompt")
	f.setDocType(t, pl, models.DocTypePrompt)
	f.link(t, ctx, pseed, pl)
	dt := models.DocTypePrompt
	byType := docIDs(searchLinks(t, f, ctx, token, nil, &dt, 20))
	require.Contains(t, byType, pseed)
	require.Contains(t, byType, pl)
	require.NotContains(t, byType, seed, "doc_type filter applies to seeds and linked docs")
}

// TestSearchFollowLinks_DedupAndLabels: a doc linked from two seeds appears once,
// labelled with the better-ranked seed; a doc that is also a direct hit is not repeated.
func TestSearchFollowLinks_DedupAndLabels(t *testing.T) {
	f := newAuthzFixture(t)
	ctx := ctxFor(f.tenantA, f.subjA)
	const token = "followlinksepsilon"

	s1 := f.mkDoc(t, ctx, "learnings", token+" one")
	s2 := f.mkDoc(t, ctx, "learnings", token+" two")
	shared := f.mkDoc(t, ctx, "learnings", "shared neighbour text")
	f.link(t, ctx, s1, shared)
	f.link(t, ctx, s2, shared)
	f.link(t, ctx, s1, s2)

	res := searchLinks(t, f, ctx, token, nil, nil, 20)
	seen := map[uuid.UUID]bool{}
	for _, id := range docIDs(res) {
		require.False(t, seen[id], "doc %s returned twice", id)
		seen[id] = true
	}
	direct, linked := splitLinks(res)
	require.Contains(t, docIDs(direct), s1)
	require.Contains(t, docIDs(direct), s2)
	require.ElementsMatch(t, wantLinked(direct, shared), docIDs(linked))
	if len(linked) == 1 {
		first := direct[0].DocumentID
		cat, slug := f.catSlug(t, first)
		require.Equal(t, cat+"/"+slug, linked[0].ViaLink.DocumentPath, "labelled with the best-ranked seed")
	}
}

// TestSearchFollowLinks_SeedAndLimitBounds: only the first 5 direct hits seed the
// expansion, and linked docs never exceed the limit.
func TestSearchFollowLinks_SeedAndLimitBounds(t *testing.T) {
	f := newAuthzFixture(t)
	ctx := ctxFor(f.tenantA, f.subjA)
	const token = "followlinkszeta"

	neighbours := map[uuid.UUID][]uuid.UUID{}
	for i := 0; i < 6; i++ {
		s := f.mkDoc(t, ctx, "learnings", token+" seed")
		n1 := f.mkDoc(t, ctx, "learnings", "neighbour text")
		n2 := f.mkDoc(t, ctx, "learnings", "second neighbour text")
		f.link(t, ctx, s, n1)
		f.link(t, ctx, s, n2)
		neighbours[s] = []uuid.UUID{n1, n2}
	}
	// candidates are the neighbours of the first n direct hits that were actually seeds.
	candidates := func(direct []repository.SearchResult, n int) []uuid.UUID {
		var c []uuid.UUID
		for _, r := range direct[:n] {
			c = append(c, neighbours[r.DocumentID]...)
		}
		return wantLinked(direct, c...)
	}

	res := searchLinks(t, f, ctx, token, nil, nil, 20)
	direct, linked := splitLinks(res)
	require.GreaterOrEqual(t, len(direct), 6)
	require.ElementsMatch(t, candidates(direct, 5), docIDs(linked), "only the first 5 direct hits seed")

	capped := searchLinks(t, f, ctx, token, nil, nil, 3)
	cdirect, clinked := splitLinks(capped)
	require.Len(t, cdirect, 3)
	require.Len(t, clinked, min(3, len(candidates(cdirect, 3))))
	require.NotEmpty(t, clinked)
}
