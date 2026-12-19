//go:build integration

package repository_test

import (
	"context"
	"math/rand"
	"testing"

	"github.com/google/uuid"
	"github.com/pgvector/pgvector-go"
	"github.com/stretchr/testify/require"

	apperr "github.com/eliminyro/memory-system/internal/errors"
	"github.com/eliminyro/memory-system/internal/models"
	"github.com/eliminyro/memory-system/internal/repository"
)

// Section writes carry the owning tenant: a caller holding another tenant's section
// id cannot update or delete it.
func TestSectionWrites_FilterByTenant(t *testing.T) {
	db := openLintPG(t)
	rng := rand.New(rand.NewSource(31))
	owner := seedTenant(t, db)
	other := seedTenant(t, db)
	t.Cleanup(func() {
		cleanupTenant(db, owner)
		cleanupTenant(db, other)
	})
	ctx := context.Background()
	docID := seedDoc(t, db, owner, "scope-"+uuid.NewString(), randUnit(rng))
	secs := repository.NewSectionRepository(db)

	var sec models.Section
	require.NoError(t, db.Where("document_id = ?", docID).First(&sec).Error)

	content := func() string {
		var c string
		require.NoError(t, db.Raw(`SELECT content FROM sections WHERE id = ?`, sec.ID).Scan(&c).Error)
		return c
	}

	edited := sec
	edited.Content = "hijacked"
	edited.Embedding = pgvector.NewVector(randUnit(rng))
	require.ErrorIs(t, secs.Update(ctx, other, &edited), apperr.ErrNotFound)
	require.ErrorIs(t, secs.UpdateOmitEmbedding(ctx, other, &edited), apperr.ErrNotFound)
	require.ErrorIs(t, secs.UpdateSectionContent(ctx, other, sec.ID, "hijacked", edited.Embedding, true), apperr.ErrNotFound)
	n, err := secs.Delete(ctx, other, sec.ID)
	require.NoError(t, err)
	require.Zero(t, n)
	require.NoError(t, secs.DeleteByDocumentID(ctx, other, docID))
	require.Equal(t, sec.Content, content(), "a foreign tenant must not modify or remove the section")

	edited.Content = "legit"
	require.NoError(t, secs.Update(ctx, owner, &edited))
	require.Equal(t, "legit", content())
	n, err = secs.Delete(ctx, owner, sec.ID)
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
}
