package models

import (
	"strings"
	"testing"
)

func strptr(s string) *string { return &s }

func TestValidateDocumentPath(t *testing.T) {
	longCat := strings.Repeat("a", MaxCategoryLen+1)
	okCat := strings.Repeat("a", MaxCategoryLen)
	okLongSlug := strings.Repeat("a", MaxSlugLen)
	longSlug := strings.Repeat("a", MaxSlugLen+1)
	okSub := strings.Repeat("a", MaxSubcategoryLen)
	longSub := strings.Repeat("a", MaxSubcategoryLen+1)

	cases := []struct {
		name        string
		category    string
		slug        string
		subcategory *string
		wantErr     string // substring; empty means valid
	}{
		{"valid no subcategory", "learnings", "gorm", nil, ""},
		{"valid with subcategory", "learnings", "gorm", strptr("go"), ""},
		{"valid dots dashes underscores", "a.b-c_d", "x.y-z_1", strptr("s.u-b_1"), ""},
		{"category at max length", okCat, "gorm", nil, ""},
		{"slug at max length", "learnings", okLongSlug, nil, ""},
		{"subcategory at max length", "learnings", "gorm", &okSub, ""},
		{"multi-segment subcategory", "prompts", "root", strptr("a11s/platform"), ""},
		{"deep multi-segment subcategory", "prompts", "root", strptr("a11s/platform/infra"), ""},
		{"category over max", longCat, "gorm", nil, "category must be <= 50 characters"},
		{"category with space", "a b", "gorm", nil, "is not a valid path segment"},
		{"category with slash", "a/b", "gorm", nil, "is not a valid path segment"},
		{"empty category", "", "gorm", nil, "is not a valid path segment"},
		{"slug over max", "learnings", longSlug, nil, "slug must be <= 100 characters"},
		{"slug with space", "learnings", "has spaces", nil, `slug "has spaces" is not a valid path segment`},
		{"slug leading dot", "learnings", ".hidden", nil, `slug ".hidden" is not a valid path segment`},
		{"empty slug", "learnings", "", nil, `slug "" is not a valid path segment`},
		{"subcategory over max", "learnings", "gorm", &longSub, "subcategory must be <= 100 characters"},
		{"subcategory with space", "learnings", "gorm", strptr("has spaces"), "invalid segment"},
		{"empty non-nil subcategory", "learnings", "gorm", strptr(""), "invalid segment"},
		{"doubled slash subcategory", "prompts", "root", strptr("a11s//platform"), "invalid segment"},
		{"leading slash subcategory", "prompts", "root", strptr("/a11s"), "invalid segment"},
		{"trailing slash subcategory", "prompts", "root", strptr("a11s/"), "invalid segment"},
		{"segment with space in subcategory", "prompts", "root", strptr("a11s/ bad"), "invalid segment"},
		{"dot segment in subcategory", "prompts", "root", strptr("a11s/."), "invalid segment"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := ValidateDocumentPath(c.category, c.slug, c.subcategory)
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("expected nil, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, c.wantErr)
			}
		})
	}
}
