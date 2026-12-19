package repository

import (
	"testing"

	"github.com/google/uuid"
)

func TestFuseHybridLimit(t *testing.T) {
	rows := []hybridRow{
		{SectionID: uuid.New(), Content: "a", HasVec: true, VecSim: 0.9},
		{SectionID: uuid.New(), Content: "b", HasVec: true, VecSim: 0.8},
		{SectionID: uuid.New(), Content: "c", HasVec: true, VecSim: 0.7},
	}
	got := fuseHybrid(rows, 2, 20)
	if len(got) != 2 {
		t.Fatalf("got %d results, want 2 (limit)", len(got))
	}
	if got[0].Content != "a" || got[1].Content != "b" {
		t.Errorf("got top-2 %v, want [a b]", contents(got))
	}
}

func contents(rs []SearchResult) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.Content
	}
	return out
}
