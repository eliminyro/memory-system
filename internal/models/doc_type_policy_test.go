package models

import (
	"strings"
	"testing"
)

func TestDefaultPolicies_EveryDocTypeHasRow(t *testing.T) {
	for dt := range ValidDocTypes {
		if _, ok := DefaultEffectivePolicies[dt]; !ok {
			t.Errorf("no default policy resolved for doc_type %q", dt)
		}
	}
}

func TestResolve_NullInheritsExplicitDoesNot(t *testing.T) {
	ps := DefaultEffectivePolicies[DocTypeProjectState]
	if ps.ExpirationAgeDays != 30 {
		t.Errorf("project_state expiration_age_days = %d, want 30 (inherited reference grace)", ps.ExpirationAgeDays)
	}
	if !ps.Embed || !ps.DuplicateGuard {
		t.Error("project_state must inherit reference's embed/duplicate_guard = true")
	}
	// prompt sets its own expiration (0); it isn't the inherited reference grace (30).
	if p := DefaultEffectivePolicies[DocTypePrompt]; p.ExpirationAgeDays != 0 {
		t.Errorf("prompt expiration_age_days = %d, want 0 (set, not inherited)", p.ExpirationAgeDays)
	}
}

func TestResolve_JournalHandoffRules(t *testing.T) {
	j := DefaultEffectivePolicies[DocTypeJournal]
	if j.WriteMode != WriteModeMergeSections || j.SlugFormat != SlugFormatDate || j.Subcategory != SubcategoryForbidden {
		t.Errorf("journal rules = %+v", j)
	}
	if j.DefaultSearch {
		t.Error("journal default_search must be false")
	}
	if !j.Embed {
		t.Error("journal must inherit embed=true")
	}
	if !j.Prunable || j.ExpirationAgeDays != 30 {
		t.Errorf("journal must be prunable with a 30-day expiration, got %+v", j)
	}
	h := DefaultEffectivePolicies[DocTypeHandoff]
	if h.Subcategory != SubcategoryRequired || !h.Prunable || h.ExpirationAgeDays != 90 {
		t.Errorf("handoff rules = %+v", h)
	}
	if h.ChainPrevious == nil || h.ChainPrevious.EdgeType != "continues_from" || h.ChainPrevious.Scope != "subcategory" {
		t.Errorf("handoff chain_previous = %+v", h.ChainPrevious)
	}
	if j.ChainPrevious != nil {
		t.Errorf("journal must not chain, got %+v", j.ChainPrevious)
	}
	// Knowledge types are never pruned.
	for _, dt := range []string{DocTypeReference, DocTypePrompt} {
		if DefaultEffectivePolicies[dt].Prunable {
			t.Errorf("%s must be prunable=false", dt)
		}
	}
}

func TestResolve_NoReferenceRowErrors(t *testing.T) {
	_, err := ResolveDocTypePolicies([]DocTypePolicy{{DocType: DocTypeLearning, ExpirationAgeDays: iptr(1)}})
	if err == nil || err.Error() != `doc_type_policies: no "reference" row to inherit from` {
		t.Errorf("err = %v, want the missing reference row error", err)
	}
}

func TestValidateEffective(t *testing.T) {
	valid := func(mod func(*EffectivePolicy)) EffectivePolicy {
		p := EffectivePolicy{WriteMode: WriteModeReplace, SlugFormat: SlugFormatAny, Subcategory: SubcategoryOptional}
		mod(&p)
		return p
	}
	cases := []struct {
		name    string
		p       EffectivePolicy
		wantErr string // empty means valid
	}{
		{"valid", valid(func(p *EffectivePolicy) { p.Embed, p.DefaultSearch = true, true }), ""},
		{"expiration 0 disables the grace", valid(func(p *EffectivePolicy) { p.ExpirationAgeDays = 0 }), ""},
		{"positive expiration", valid(func(p *EffectivePolicy) { p.ExpirationAgeDays = 30 }), ""},
		{"default_search without embed", valid(func(p *EffectivePolicy) { p.DefaultSearch = true }), "default_search requires embed"},
		{"duplicate_guard with merge", valid(func(p *EffectivePolicy) {
			p.WriteMode, p.DuplicateGuard, p.Embed = WriteModeMergeSections, true, true
		}), "duplicate_guard requires write_mode=replace"},
		{"bad write_mode", valid(func(p *EffectivePolicy) { p.WriteMode = "bogus" }), `invalid write_mode "bogus"`},
		{"negative expiration age", valid(func(p *EffectivePolicy) { p.ExpirationAgeDays = -1 }), "expiration_age_days must be >= 0"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := ValidateEffective("x", c.p)
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, c.wantErr)
			}
		})
	}
}

func TestValidateSlugFormat(t *testing.T) {
	cases := []struct {
		format  SlugFormat
		slug    string
		wantErr bool
	}{
		{SlugFormatDate, "2026-09-01", false},
		{SlugFormatDate, "sept-1", true},
		{SlugFormatDate, "2026-9-1", true},
		{SlugFormatKebab, "my-slug", false},
		{SlugFormatKebab, "My_Slug", true},
		{SlugFormatAny, "anything at all", false},
	}
	for _, c := range cases {
		if err := ValidateSlugFormat(c.format, c.slug); (err != nil) != c.wantErr {
			t.Errorf("ValidateSlugFormat(%s, %q) err = %v, wantErr %v", c.format, c.slug, err, c.wantErr)
		}
	}
}

func TestValidateSubcategoryRule(t *testing.T) {
	sub, blank := "proj", "  "
	cases := []struct {
		name    string
		rule    SubcategoryRule
		sub     *string
		wantErr bool
	}{
		{"required without", SubcategoryRequired, nil, true},
		{"required blank", SubcategoryRequired, &blank, true},
		{"forbidden with", SubcategoryForbidden, &sub, true},
		{"required with", SubcategoryRequired, &sub, false},
		{"forbidden without", SubcategoryForbidden, nil, false},
		{"optional without", SubcategoryOptional, nil, false},
		{"optional with", SubcategoryOptional, &sub, false},
	}
	for _, c := range cases {
		if err := ValidateSubcategoryRule(c.rule, c.sub); (err != nil) != c.wantErr {
			t.Errorf("%s: err = %v, wantErr %v", c.name, err, c.wantErr)
		}
	}
}
