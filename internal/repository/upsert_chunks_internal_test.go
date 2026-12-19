package repository

import (
	"errors"
	"testing"

	"github.com/eliminyro/memory-system/internal/models"
)

// A failed chunk must not stop later chunks from being applied.
func TestUpsertInChunks_ContinuesAfterFailedChunk(t *testing.T) {
	entries := make([]*models.CleanupQueue, 7)
	for i := range entries {
		entries[i] = &models.CleanupQueue{}
	}
	calls := 0
	boom := errors.New("boom")
	inserted, failed, err := upsertInChunks(entries, 3, func(c []*models.CleanupQueue) (int, error) {
		calls++
		if calls == 2 {
			return 0, boom
		}
		return len(c), nil
	})
	if calls != 3 || inserted != 4 || failed != 3 || !errors.Is(err, boom) {
		t.Fatalf("calls=%d inserted=%d failed=%d err=%v, want 3/4/3/boom", calls, inserted, failed, err)
	}
}
