package service

import (
	"strings"
	"testing"
)

// Catches: the decompressed-size ceiling applying per entry instead of across the
// archive, which lets many just-under-limit entries inflate past the budget.
func TestZipDocSourceLimited_CeilingIsCumulative(t *testing.T) {
	archive := buildZip(t, map[string]string{
		"a.md": strings.Repeat("A", 600),
		"b.md": strings.Repeat("B", 600),
	})
	src, total, err := zipDocSourceLimited(archive, 1000)
	if err != nil || total != 2 {
		t.Fatalf("construct: total=%d err=%v", total, err)
	}
	err = src(func(string, []byte) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "zip bomb") {
		t.Fatalf("err = %v, want a zip-bomb error once the cumulative total passes 1000 bytes", err)
	}

	// Each entry alone fits; the same archive passes with a ceiling above the sum.
	src, _, err = zipDocSourceLimited(archive, 1200)
	if err != nil {
		t.Fatal(err)
	}
	if err := src(func(string, []byte) error { return nil }); err != nil {
		t.Fatalf("drain within budget: %v", err)
	}
}
