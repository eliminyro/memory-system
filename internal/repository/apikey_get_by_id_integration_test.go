//go:build integration

package repository

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"gorm.io/gorm"

	apperr "github.com/eliminyro/memory-system/internal/errors"
	"github.com/eliminyro/memory-system/internal/testdb/pgtest"
)

func openAPIKeyPG(t *testing.T) *gorm.DB {
	t.Helper()
	return pgtest.Open(t)
}

// TestAPIKeyGetByID_NotFound locks the not-found mapping (L4): a missing id
// yields apperr.ErrNotFound. After the fix, GetByID only maps
// gorm.ErrRecordNotFound to ErrNotFound — any genuine DB error now propagates
// verbatim instead of being masked as not-found, so this test guards the one
// case that must still surface as ErrNotFound.
func TestAPIKeyGetByID_NotFound(t *testing.T) {
	db := openAPIKeyPG(t)
	repo := NewAPIKeyRepository(db)

	_, err := repo.GetByID(context.Background(), uuid.New())
	if !errors.Is(err, apperr.ErrNotFound) {
		t.Fatalf("GetByID(random uuid) err = %v, want apperr.ErrNotFound", err)
	}
}
