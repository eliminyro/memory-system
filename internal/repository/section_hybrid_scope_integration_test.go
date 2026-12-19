//go:build integration

package repository_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/pgvector/pgvector-go"
	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/repository"
)

// Catches: HybridSearch returning sections of a tenant the caller did not request,
// through either the semantic or the keyword list. Both tenants hold a document
// with the same slug, text and embedding, so every ranking signal ties and only the
// tenant filter can separate them.
func TestHybridSearch_OnlyRequestedTenantsAndGuestDocs(t *testing.T) {
	db := openLintPG(t)
	repo := repository.NewSectionRepository(db)
	ctx := context.Background()

	tenantA, tenantB, tenantC := seedTenant(t, db), seedTenant(t, db), seedTenant(t, db)
	t.Cleanup(func() { cleanupTenant(db, tenantA); cleanupTenant(db, tenantB); cleanupTenant(db, tenantC) })

	slug := "scope-" + uuid.NewString()
	emb := vec2D(1, 0)
	docA := seedDoc(t, db, tenantA, slug, emb)
	docB := seedDoc(t, db, tenantB, slug, emb)
	docC := seedDoc(t, db, tenantC, slug, emb)

	search := func(p repository.SearchParams) map[uuid.UUID]bool {
		p.Embedding = pgvector.NewVector(emb)
		p.Query = slug
		p.Limit = 20
		got, err := repo.HybridSearch(ctx, p)
		require.NoError(t, err)
		ids := map[uuid.UUID]bool{}
		for _, r := range got {
			ids[r.DocumentID] = true
		}
		return ids
	}

	only := search(repository.SearchParams{TenantIDs: []uuid.UUID{tenantA}})
	require.Equal(t, map[uuid.UUID]bool{docA: true}, only, "only tenant A's document may be returned")

	two := search(repository.SearchParams{TenantIDs: []uuid.UUID{tenantA, tenantB}})
	require.Equal(t, map[uuid.UUID]bool{docA: true, docB: true}, two, "tenant C must not appear")

	guest := search(repository.SearchParams{TenantIDs: []uuid.UUID{tenantA}, GuestDocIDs: []uuid.UUID{docC}})
	require.Equal(t, map[uuid.UUID]bool{docA: true, docC: true}, guest, "a guest grant adds exactly that document, not its tenant")

	none := search(repository.SearchParams{})
	require.Empty(t, none, "no tenants and no guest documents means no results")
}
