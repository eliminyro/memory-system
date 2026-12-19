package repository

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestSortedDocumentIDsAscendingAndInputUntouched(t *testing.T) {
	lo := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	mid := uuid.MustParse("7fffffff-ffff-ffff-ffff-ffffffffffff")
	hi := uuid.MustParse("ffffffff-ffff-ffff-ffff-fffffffffffe")

	in := []uuid.UUID{hi, lo, mid}
	require.Equal(t, []uuid.UUID{lo, mid, hi}, sortedDocumentIDs(in))
	require.Equal(t, []uuid.UUID{hi, lo, mid}, in)
	require.Equal(t, sortedDocumentIDs([]uuid.UUID{lo, hi}), sortedDocumentIDs([]uuid.UUID{hi, lo}))
}
