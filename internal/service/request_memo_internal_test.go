package service

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/eliminyro/memory-system/internal/auth"
	"github.com/eliminyro/memory-system/internal/authz"
	"github.com/eliminyro/memory-system/internal/authzseed"
)

// countingStore counts the reads a request makes against the tuple store.
type countingStore struct {
	*authz.MemoryStore
	bySubject, byObject atomic.Int64
}

func (c *countingStore) ReadBySubject(ctx context.Context, st, sid string) ([]authz.Tuple, error) {
	c.bySubject.Add(1)
	return c.MemoryStore.ReadBySubject(ctx, st, sid)
}

func (c *countingStore) ReadByObjectRelation(ctx context.Context, ot, oid, rel string) ([]authz.Tuple, error) {
	c.byObject.Add(1)
	return c.MemoryStore.ReadByObjectRelation(ctx, ot, oid, rel)
}

func newMemoService(t *testing.T, tuples ...authz.Tuple) (*MemoryService, *countingStore) {
	t.Helper()
	store := &countingStore{MemoryStore: authz.NewMemoryStore()}
	for _, tu := range tuples {
		if err := store.Write(context.Background(), tu); err != nil {
			t.Fatal(err)
		}
	}
	return &MemoryService{authz: store, authzEngine: authz.NewEngine(store)}, store
}

func memoCtx(home uuid.UUID, subject string) context.Context {
	ctx := auth.WithTenantID(context.Background(), home)
	ctx = auth.WithSubject(ctx, auth.Subject{Type: auth.SubjectTypeUser, ID: subject})
	return auth.WithRequestMemo(ctx)
}

// A request that resolves its read scope and guest documents twice, and asks the
// admin question three times, must hit the tuple store once per distinct question.
func TestRequestMemoReadsAuthzOncePerRequest(t *testing.T) {
	home, granted, doc := uuid.New(), uuid.New(), uuid.New()
	svc, store := newMemoService(t,
		authzseed.TenantMember(granted, "u1"),
		authzseed.DocumentViewer(doc, "u1"),
	)
	ctx := memoCtx(home, "u1")

	var first []uuid.UUID
	for i := 0; i < 2; i++ {
		scope, err := svc.readScope(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.guestDocIDs(ctx, nil); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = scope
		} else if len(scope) != len(first) {
			t.Fatalf("second scope %v differs from first %v", scope, first)
		}
		for j := 0; j < 3; j++ {
			if svc.isAdmin(ctx) {
				t.Fatal("u1 must not be admin")
			}
		}
	}
	if len(first) != 3 {
		t.Fatalf("scope = %v, want home, common pool and the granted tenant", first)
	}
	if got := store.bySubject.Load(); got != 1 {
		t.Fatalf("ReadBySubject calls = %d, want 1", got)
	}
	// One viewer Check on the granted tenant, one admin Check: each reads the
	// object relations it rewrites through; a repeat must add none.
	after := store.byObject.Load()
	svc.readScope(ctx, nil)   //nolint:errcheck
	svc.isAdmin(ctx)          // repeated question
	svc.guestDocIDs(ctx, nil) //nolint:errcheck
	if got := store.byObject.Load(); got != after {
		t.Fatalf("repeat questions read the store again: %d -> %d", after, got)
	}
}

// A tuple written during the request must be visible to the next check.
func TestRequestMemoPoisonedByAuthzWrite(t *testing.T) {
	home, tenant := uuid.New(), uuid.New()
	svc, _ := newMemoService(t)
	ctx := memoCtx(home, "u1")

	if svc.authorize(ctx, authz.TypeTenant, tenant.String(), authz.RelViewer) {
		t.Fatal("u1 must not read the tenant yet")
	}
	if err := svc.seedTuple(ctx, authzseed.TenantMember(tenant, "u1")); err != nil {
		t.Fatal(err)
	}
	if !svc.authorize(ctx, authz.TypeTenant, tenant.String(), authz.RelViewer) {
		t.Fatal("check after the write still served the pre-write answer")
	}
	scope, err := svc.readScope(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !containsID(scope, tenant) {
		t.Fatalf("scope %v misses the tenant granted mid-request", scope)
	}
}

// A context without a memo (tests, background jobs) always reads fresh data.
func TestNoMemoWithoutRequestContext(t *testing.T) {
	home := uuid.New()
	svc, store := newMemoService(t)
	ctx := auth.WithSubject(auth.WithTenantID(context.Background(), home),
		auth.Subject{Type: auth.SubjectTypeUser, ID: "u1"})
	for i := 0; i < 2; i++ {
		if _, err := svc.readScope(ctx, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got := store.bySubject.Load(); got != 2 {
		t.Fatalf("ReadBySubject calls = %d, want 2 (no memo)", got)
	}
}

// The memo belongs to its subject: a context re-bound to another subject must not
// reuse the first subject's answers.
func TestRequestMemoDoesNotCrossSubjects(t *testing.T) {
	home := uuid.New()
	svc, _ := newMemoService(t, authzseed.SystemAdmin("admin"))
	adminCtx := memoCtx(home, "admin")
	if !svc.isAdmin(adminCtx) {
		t.Fatal("admin must be admin")
	}
	other := auth.WithSubject(adminCtx, auth.Subject{Type: auth.SubjectTypeUser, ID: "u2"})
	if svc.isAdmin(other) {
		t.Fatal("memo leaked admin to another subject")
	}
}

func containsID(ids []uuid.UUID, want uuid.UUID) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

// HasAnyAdmin is polled by every /ui and /bootstrap request: once it is true the
// tuple store must not be read again, and "false" is never cached.
func TestHasAnyAdminLatchesOnceTrue(t *testing.T) {
	svc, store := newMemoService(t)
	svc.adminSeen = new(atomic.Bool)
	ctx := context.Background()

	for i := 0; i < 2; i++ {
		if has, err := svc.HasAnyAdmin(ctx); err != nil || has {
			t.Fatalf("no admin yet: has=%v err=%v", has, err)
		}
	}
	if got := store.byObject.Load(); got != 2 {
		t.Fatalf("store reads before bootstrap = %d, want 2 (false is not cached)", got)
	}
	if err := store.Write(ctx, authzseed.SystemAdmin("admin")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if has, err := svc.HasAnyAdmin(ctx); err != nil || !has {
			t.Fatalf("admin exists: has=%v err=%v", has, err)
		}
	}
	if got := store.byObject.Load(); got != 3 {
		t.Fatalf("store reads after latch = %d, want 3", got)
	}
}

// A write under a context re-bound to another subject must still drop the
// original request's memo.
func TestRequestMemoPoisonedThroughReboundSubject(t *testing.T) {
	home, tenant := uuid.New(), uuid.New()
	svc, _ := newMemoService(t)
	ctx := memoCtx(home, "u1")
	if svc.authorize(ctx, authz.TypeTenant, tenant.String(), authz.RelViewer) {
		t.Fatal("u1 must not read the tenant yet")
	}
	other := auth.WithSubject(ctx, auth.Subject{Type: auth.SubjectTypeUser, ID: "u2"})
	if err := svc.seedTuple(other, authzseed.TenantMember(tenant, "u1")); err != nil {
		t.Fatal(err)
	}
	if !svc.authorize(ctx, authz.TypeTenant, tenant.String(), authz.RelViewer) {
		t.Fatal("original memo served a stale answer after a write under another subject")
	}
}
