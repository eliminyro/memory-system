package authz

import (
	"context"
	"errors"
	"testing"
	"time"
)

// seedWorld builds a small authorization world exercising every rewrite path:
//
//	system:memory#admin@user:gadmin            -> global admin
//	tenant:t1  (parent system, member alice, admin t1admin)
//	tenant:t2  (parent system, member bob)
//	tenant:tc  (common pool: parent system, viewer user:*, admin cadmin)
//	document:d1   belongs to t1
//	document:d2   belongs to t2
//	document:dc   belongs to tc (common pool)
//	document:dshare belongs to t2, direct viewer grant to alice
//	document:dgrp belongs to t2, viewer granted to the userset tenant:t1#member
func seedWorld(t *testing.T, s Store) {
	t.Helper()
	ctx := context.Background()
	writes := []Tuple{
		// global admin
		tup(TypeSystem, SystemObjectID, RelAdmin, TypeUser, "gadmin", ""),

		// tenant t1
		tup(TypeTenant, "t1", RelSystem, TypeSystem, SystemObjectID, ""),
		tup(TypeTenant, "t1", RelMember, TypeUser, "alice", ""),
		tup(TypeTenant, "t1", RelAdmin, TypeUser, "t1admin", ""),

		// tenant t2
		tup(TypeTenant, "t2", RelSystem, TypeSystem, SystemObjectID, ""),
		tup(TypeTenant, "t2", RelMember, TypeUser, "bob", ""),

		// common pool tenant tc
		tup(TypeTenant, "tc", RelSystem, TypeSystem, SystemObjectID, ""),
		tup(TypeTenant, "tc", RelViewer, TypeUser, Wildcard, ""), // public read
		tup(TypeTenant, "tc", RelAdmin, TypeUser, "cadmin", ""),  // only admins write

		// documents -> tenant parent edges
		tup(TypeDocument, "d1", RelTenant, TypeTenant, "t1", ""),
		tup(TypeDocument, "d2", RelTenant, TypeTenant, "t2", ""),
		tup(TypeDocument, "dc", RelTenant, TypeTenant, "tc", ""),

		// direct cross-tenant grant: alice can view dshare (owned by t2)
		tup(TypeDocument, "dshare", RelTenant, TypeTenant, "t2", ""),
		tup(TypeDocument, "dshare", RelViewer, TypeUser, "alice", ""),

		// userset grant: everyone who is a member of t1 can view dgrp (owned by t2)
		tup(TypeDocument, "dgrp", RelTenant, TypeTenant, "t2", ""),
		tup(TypeDocument, "dgrp", RelViewer, TypeTenant, "t1", RelMember),
	}
	for _, w := range writes {
		if err := s.Write(ctx, w); err != nil {
			t.Fatalf("seed write %+v: %v", w, err)
		}
	}
}

func TestCheck_Matrix(t *testing.T) {
	store := NewMemoryStore()
	seedWorld(t, store)
	e := NewEngine(store)
	ctx := context.Background()

	tests := []struct {
		name     string
		objType  string
		objID    string
		relation string
		subjID   string // subject is always user:<subjID>
		want     bool
	}{
		// --- own-workspace view + edit ---
		{"alice views own-tenant doc", TypeDocument, "d1", RelViewer, "alice", true},
		{"alice edits own-tenant doc", TypeDocument, "d1", RelEditor, "alice", true},
		{"alice is member of own tenant", TypeTenant, "t1", RelMember, "alice", true},

		// --- cross-tenant denied for non-admins ---
		{"alice cannot view other-tenant doc", TypeDocument, "d2", RelViewer, "alice", false},
		{"alice cannot edit other-tenant doc", TypeDocument, "d2", RelEditor, "alice", false},
		{"alice not member of other tenant", TypeTenant, "t2", RelMember, "alice", false},
		{"bob cannot view t1 doc", TypeDocument, "d1", RelViewer, "bob", false},

		// --- global admin spans tenants (admin from system) ---
		{"gadmin admin of t1", TypeTenant, "t1", RelAdmin, "gadmin", true},
		{"gadmin admin of t2", TypeTenant, "t2", RelAdmin, "gadmin", true},
		{"gadmin member of t1", TypeTenant, "t1", RelMember, "gadmin", true},
		{"gadmin member of t2", TypeTenant, "t2", RelMember, "gadmin", true},
		{"gadmin edits d1", TypeDocument, "d1", RelEditor, "gadmin", true},
		{"gadmin edits d2", TypeDocument, "d2", RelEditor, "gadmin", true},
		{"gadmin views d2", TypeDocument, "d2", RelViewer, "gadmin", true},

		// --- tenant admin (direct) ---
		{"t1admin admin of t1", TypeTenant, "t1", RelAdmin, "t1admin", true},
		{"t1admin member of t1 (admin->member)", TypeTenant, "t1", RelMember, "t1admin", true},
		{"t1admin edits d1", TypeDocument, "d1", RelEditor, "t1admin", true},
		{"t1admin not admin of t2", TypeTenant, "t2", RelAdmin, "t1admin", false},

		// --- common pool: world-read, admin-only write ---
		{"alice reads common doc (wildcard)", TypeDocument, "dc", RelViewer, "alice", true},
		{"bob reads common doc (wildcard)", TypeDocument, "dc", RelViewer, "bob", true},
		{"stranger reads common doc (wildcard)", TypeDocument, "dc", RelViewer, "nobody", true},
		{"stranger cannot edit common doc", TypeDocument, "dc", RelEditor, "nobody", false},
		{"alice cannot edit common doc", TypeDocument, "dc", RelEditor, "alice", false},
		{"cadmin edits common doc (admin->member)", TypeDocument, "dc", RelEditor, "cadmin", true},
		{"gadmin edits common doc", TypeDocument, "dc", RelEditor, "gadmin", true},

		// --- wildcard at the tenant relation directly ---
		{"stranger is tenant viewer via wildcard", TypeTenant, "tc", RelViewer, "nobody", true},
		{"stranger not tenant viewer of t1", TypeTenant, "t1", RelViewer, "nobody", false},

		// --- direct grants ---
		{"alice views dshare via direct grant", TypeDocument, "dshare", RelViewer, "alice", true},
		{"alice cannot edit dshare (no direct editor, not member t2)", TypeDocument, "dshare", RelEditor, "alice", false},

		// --- userset subject resolution ---
		{"alice views dgrp via userset t1#member", TypeDocument, "dgrp", RelViewer, "alice", true},
		{"t1admin views dgrp via userset (admin->member)", TypeDocument, "dgrp", RelViewer, "t1admin", true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := e.Check(ctx, tc.objType, tc.objID, tc.relation, TypeUser, tc.subjID)
			if err != nil {
				t.Fatalf("Check(%s:%s#%s@user:%s) error: %v", tc.objType, tc.objID, tc.relation, tc.subjID, err)
			}
			if got != tc.want {
				t.Errorf("Check(%s:%s#%s@user:%s) = %v, want %v", tc.objType, tc.objID, tc.relation, tc.subjID, got, tc.want)
			}
		})
	}
}

// TestCheck_DepthLimit confirms Check fails closed with a distinguishable error
// past the depth cap. The gadmin grant resolves doc.editor -> tenant.member ->
// tenant.admin -> system.admin (depth 3), so cap 2 forces ErrDepthExceeded.
func TestCheck_DepthLimit(t *testing.T) {
	store := NewMemoryStore()
	seedWorld(t, store)
	e := NewEngine(store)
	e.MaxDepth = 2
	ctx := context.Background()

	got, err := e.Check(ctx, TypeDocument, "d2", RelEditor, TypeUser, "gadmin")
	if got {
		t.Errorf("with depth cap 2, Check granted; want deny (fail closed)")
	}
	if !errors.Is(err, ErrDepthExceeded) {
		t.Errorf("want ErrDepthExceeded, got %v", err)
	}
}

// TestCheck_CycleSafety confirms a userset cycle terminates and denies rather than recursing forever.
func TestCheck_CycleSafety(t *testing.T) {
	store := NewMemoryStore()
	ctx := context.Background()
	// tenant:a#member @ tenant:b#member  and  tenant:b#member @ tenant:a#member
	_ = store.Write(ctx, tup(TypeTenant, "a", RelMember, TypeTenant, "b", RelMember))
	_ = store.Write(ctx, tup(TypeTenant, "b", RelMember, TypeTenant, "a", RelMember))

	e := NewEngine(store)
	done := make(chan struct{})
	var got bool
	var err error
	go func() {
		got, err = e.Check(ctx, TypeTenant, "a", RelMember, TypeUser, "eve")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Check did not terminate on a cycle")
	}
	if err != nil {
		t.Errorf("cycle Check returned error %v, want nil (pruned)", err)
	}
	if got {
		t.Errorf("cycle Check granted; want deny")
	}
}

// TestCheck_UnknownRelation confirms an undefined relation is a distinguishable error, not a silent allow.
func TestCheck_UnknownRelation(t *testing.T) {
	e := NewEngine(NewMemoryStore())
	for _, c := range []struct{ objType, relation string }{
		{TypeDocument, "owner"},
		{"group", RelMember},
	} {
		got, err := e.Check(context.Background(), c.objType, "d1", c.relation, TypeUser, "alice")
		if got {
			t.Errorf("%s#%s granted; want deny", c.objType, c.relation)
		}
		if !errors.Is(err, ErrUnknownRelation) {
			t.Errorf("%s#%s: want ErrUnknownRelation, got %v", c.objType, c.relation, err)
		}
	}
}

// TestCheck_DiamondMemoization locks that the Check-scoped memo (which caches
// definitive, error-free results so a node reached via two rewrite paths isn't
// recomputed) does NOT change any Check outcome. document#viewer is a natural
// diamond: the owning tenant's member subtree is reachable via BOTH
// computed(editor) -> "member from tenant" AND "viewer from tenant" ->
// computed(member). Each case forces the diamond and asserts the result matches
// the un-memoized semantics — a granting case and a denying case both.
func TestCheck_DiamondMemoization(t *testing.T) {
	store := NewMemoryStore()
	ctx := context.Background()
	writes := []Tuple{
		// tgrant: a direct member, no wildcard. Its #member subtree is the diamond
		// re-convergence node — reached via the editor branch first (memoized),
		// then again via the viewer branch's computed(member).
		tup(TypeTenant, "tgrant", RelMember, TypeUser, "gmember", ""),
		tup(TypeDocument, "dgrant", RelTenant, TypeTenant, "tgrant", ""),
		// tpub: public wildcard read on the tenant#viewer relation, so the grant
		// arrives via the viewer-from-tenant branch AFTER the editor branch has
		// explored and memoized the (denying) member subtree.
		tup(TypeTenant, "tpub", RelViewer, TypeUser, Wildcard, ""),
		tup(TypeDocument, "dpub", RelTenant, TypeTenant, "tpub", ""),
	}
	for _, w := range writes {
		if err := store.Write(ctx, w); err != nil {
			t.Fatalf("seed write %+v: %v", w, err)
		}
	}
	e := NewEngine(store)

	tests := []struct {
		name     string
		objType  string
		objID    string
		relation string
		subjID   string
		want     bool
	}{
		// Grant via editor -> member-from-tenant (diamond node #member is true).
		{"member views doc (grant via editor path)", TypeDocument, "dgrant", RelViewer, "gmember", true},
		{"member edits doc (member from tenant)", TypeDocument, "dgrant", RelEditor, "gmember", true},
		// Deny: the editor branch memoizes tenant#member as deny, then the viewer
		// branch's computed(member) hits that memo — result must stay deny.
		{"non-member denied doc view (memo re-converges on member)", TypeDocument, "dgrant", RelViewer, "nobody", false},
		{"non-member denied doc edit", TypeDocument, "dgrant", RelEditor, "nobody", false},
		// Grant via viewer-from-tenant (wildcard), after the editor branch explored
		// and memoized the member subtree as deny.
		{"stranger views public doc (grant via tenant-viewer wildcard)", TypeDocument, "dpub", RelViewer, "nobody", true},
		// A wildcard on tenant#viewer does NOT confer edit (editor needs member).
		{"stranger cannot edit public doc", TypeDocument, "dpub", RelEditor, "nobody", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := e.Check(ctx, tc.objType, tc.objID, tc.relation, TypeUser, tc.subjID)
			if err != nil {
				t.Fatalf("Check(%s:%s#%s@user:%s) error: %v", tc.objType, tc.objID, tc.relation, tc.subjID, err)
			}
			if got != tc.want {
				t.Errorf("Check(%s:%s#%s@user:%s) = %v, want %v", tc.objType, tc.objID, tc.relation, tc.subjID, got, tc.want)
			}
		})
	}
}
