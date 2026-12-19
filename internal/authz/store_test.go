package authz

import (
	"context"
	"testing"
)

func tup(objType, objID, rel, subjType, subjID, subjRel string) Tuple {
	return Tuple{
		ObjectType: objType, ObjectID: objID, Relation: rel,
		SubjectType: subjType, SubjectID: subjID, SubjectRelation: subjRel,
	}
}

func TestMemoryStore_WriteIdempotent(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	tp := tup(TypeSystem, SystemObjectID, RelAdmin, TypeUser, "alice", "")

	if err := s.Write(ctx, tp); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if err := s.Write(ctx, tp); err != nil {
		t.Fatalf("second write (idempotent): %v", err)
	}

	got, err := s.ReadByObjectRelation(ctx, TypeSystem, SystemObjectID, RelAdmin)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("after duplicate writes got %d tuples, want 1: %+v", len(got), got)
	}
}

func TestMemoryStore_Delete(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	tp := tup(TypeTenant, "t1", RelMember, TypeUser, "alice", "")

	// Deleting an absent tuple is a no-op.
	if err := s.Delete(ctx, tp); err != nil {
		t.Fatalf("delete absent: %v", err)
	}
	if err := s.Write(ctx, tp); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := s.Delete(ctx, tp); err != nil {
		t.Fatalf("delete: %v", err)
	}
	got, _ := s.ReadByObjectRelation(ctx, TypeTenant, "t1", RelMember)
	if len(got) != 0 {
		t.Fatalf("after delete got %d tuples, want 0", len(got))
	}
}

func TestMemoryStore_ReadFilters(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	t1Alice := tup(TypeTenant, "t1", RelMember, TypeUser, "alice", "")
	t1Bob := tup(TypeTenant, "t1", RelMember, TypeUser, "bob", "")
	t1Carol := tup(TypeTenant, "t1", RelAdmin, TypeUser, "carol", "")
	t2Dave := tup(TypeTenant, "t2", RelMember, TypeUser, "dave", "")
	d9Alice := tup(TypeDocument, "d9", RelViewer, TypeUser, "alice", "")
	d1Userset := tup(TypeDocument, "d1", RelViewer, TypeTenant, "t1", RelMember)
	for _, tp := range []Tuple{t1Alice, t1Bob, t1Carol, t2Dave, d9Alice, d1Userset} {
		if err := s.Write(ctx, tp); err != nil {
			t.Fatal(err)
		}
	}

	cases := []struct {
		name string
		read func() ([]Tuple, error)
		want []Tuple
	}{
		{"by object relation", func() ([]Tuple, error) {
			return s.ReadByObjectRelation(ctx, TypeTenant, "t1", RelMember)
		}, []Tuple{t1Alice, t1Bob}},
		{"by subject", func() ([]Tuple, error) {
			return s.ReadBySubject(ctx, TypeUser, "alice")
		}, []Tuple{t1Alice, d9Alice}},
		{"by userset subject", func() ([]Tuple, error) {
			return s.ReadBySubject(ctx, TypeTenant, "t1")
		}, []Tuple{d1Userset}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := c.read()
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(c.want) {
				t.Fatalf("got %d tuples, want %d: %+v", len(got), len(c.want), got)
			}
			have := map[Tuple]bool{}
			for _, g := range got {
				have[g] = true
			}
			for _, w := range c.want {
				if !have[w] {
					t.Errorf("missing tuple %+v in %+v", w, got)
				}
			}
		})
	}
}
