//go:build integration

package service_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/models"
)

func pinFlag(b bool) *bool { return &b }

// pinnedOf loads a document's persisted pinned flag.
func pinnedOf(t *testing.T, f *authzFixture, id uuid.UUID) bool {
	t.Helper()
	var doc models.Document
	require.NoError(t, f.db.Where("id = ?", id).First(&doc).Error)
	return doc.Pinned
}

// TestStoreDocument_Pin (5.1) proves store_memory's pin threads to
// documents.pinned: create defaults false, pin=true sets it, and on re-store an
// omitted pin preserves the current value while an explicit false clears it.
func TestStoreDocument_Pin(t *testing.T) {
	f := newAuthzFixture(t)
	ctx := ctxFor(f.tenantA, f.subjA)
	slug := "pin-" + uuid.NewString()
	body := "# T\n\n## H\npin body text"

	// Create without pin -> default false.
	res, err := f.svc.StoreDocument(ctx, "learnings", nil, slug, body, true, "seed", nil, nil)
	require.NoError(t, err)
	require.False(t, pinnedOf(t, f, res.Document.ID), "create without pin must default to unpinned")

	// Re-store with pin=true -> pinned.
	res, err = f.svc.StoreDocument(ctx, "learnings", nil, slug, body, true, "seed", nil, pinFlag(true))
	require.NoError(t, err)
	require.True(t, pinnedOf(t, f, res.Document.ID), "pin=true must set documents.pinned")

	// Re-store with pin omitted -> pin preserved (still true).
	res, err = f.svc.StoreDocument(ctx, "learnings", nil, slug, body, true, "seed", nil, nil)
	require.NoError(t, err)
	require.True(t, pinnedOf(t, f, res.Document.ID), "omitted pin on re-store must preserve the current pin")

	// Re-store with pin=false -> cleared.
	res, err = f.svc.StoreDocument(ctx, "learnings", nil, slug, body, true, "seed", nil, pinFlag(false))
	require.NoError(t, err)
	require.False(t, pinnedOf(t, f, res.Document.ID), "pin=false must clear documents.pinned")

	// Create with pin=true -> pinned from the start.
	res, err = f.svc.StoreDocument(ctx, "learnings", nil, "pin2-"+uuid.NewString(), body, true, "seed", nil, pinFlag(true))
	require.NoError(t, err)
	require.True(t, pinnedOf(t, f, res.Document.ID), "create with pin=true must set documents.pinned")
}
