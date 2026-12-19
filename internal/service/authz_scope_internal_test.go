package service

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/auth"
	"github.com/eliminyro/memory-system/internal/authz"
	"github.com/eliminyro/memory-system/internal/authzseed"
	apperr "github.com/eliminyro/memory-system/internal/errors"
)

var errWriteBoom = errors.New("write boom")

type failWriteStore struct{ authz.Store }

func (failWriteStore) Write(context.Context, authz.Tuple) error { return errWriteBoom }

// In a transaction a swallowed tuple error leaves the transaction aborted
// (Postgres 25P02), so the seed must surface it; outside one it stays best-effort.
func TestSeedTuple_FailureSurfacesOnlyInTransaction(t *testing.T) {
	tup := authzseed.TenantMember(uuid.New(), "u1")
	store := failWriteStore{authz.NewMemoryStore()}

	err := (&MemoryService{authz: store, inTx: true}).seedTuple(context.Background(), tup)
	require.ErrorIs(t, err, errWriteBoom)

	require.NoError(t, (&MemoryService{authz: store}).seedTuple(context.Background(), tup))
}

// Deleting in the caller's own tenant needs the manager floor like a
// cross-tenant delete does; plain writes keep the member floor.
func TestResolveWriteScope_HomeTenantFloor(t *testing.T) {
	tid := uuid.New()
	store := authz.NewMemoryStore()
	svc := &MemoryService{authz: store, authzEngine: authz.NewEngine(store)}
	ctx := context.Background()
	require.NoError(t, store.Write(ctx, authzseed.TenantMember(tid, "member")))
	require.NoError(t, store.Write(ctx, authzseed.TenantMember(tid, "mgr")))
	require.NoError(t, store.Write(ctx, authzseed.TenantManager(tid, "mgr")))

	as := func(subj string) context.Context {
		return auth.WithSubject(auth.WithTenantID(ctx, tid), auth.Subject{Type: auth.SubjectTypeUser, ID: subj})
	}

	_, err := svc.resolveWriteScope(as("member"), nil, authz.RelManager)
	require.ErrorIs(t, err, apperr.ErrInvalidInput)

	got, err := svc.resolveWriteScope(as("mgr"), nil, authz.RelManager)
	require.NoError(t, err)
	require.Equal(t, tid, got)

	got, err = svc.resolveWriteScope(as("member"), nil, authz.RelMember)
	require.NoError(t, err)
	require.Equal(t, tid, got)
}

// The create-key subject rules that need no database: a key always belongs to a
// user, never a svc:* principal or the wildcard; non-admins get only themselves;
// an admin may only name a tenant member.
func TestResolveKeySubject(t *testing.T) {
	tid := uuid.New()
	store := authz.NewMemoryStore()
	require.NoError(t, store.Write(context.Background(), authzseed.TenantMember(tid, "member")))
	svc := &MemoryService{authz: store, authzEngine: authz.NewEngine(store)}
	callerCtx := func(subj string) context.Context {
		return auth.WithSubject(auth.WithTenantID(context.Background(), tid), auth.Subject{Type: auth.SubjectTypeUser, ID: subj})
	}
	str := func(v string) *string { return &v }

	cases := []struct {
		name      string
		ctx       context.Context
		admin     bool
		requested *string
		want      string
		wantErr   bool
	}{
		{"non-admin gets own subject", callerCtx("alice"), false, nil, "alice", false},
		{"non-admin naming self", callerCtx("alice"), false, str("alice"), "alice", false},
		{"non-admin naming another", callerCtx("alice"), false, str("bob"), "", true},
		{"non-admin without a subject", context.Background(), false, nil, "", true},
		{"non-admin on a svc principal", callerCtx("svc:" + tid.String()), false, nil, "", true},
		{"wildcard", callerCtx("alice"), true, str("*"), "", true},
		{"svc principal requested", callerCtx("admin"), true, str("svc:" + tid.String()), "", true},
		{"admin names a member", callerCtx("admin"), true, str("member"), "member", false},
		{"admin names a non-member", callerCtx("admin"), true, str("stranger"), "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := svc.resolveKeySubject(c.ctx, tid, c.admin, c.requested)
			if c.wantErr {
				require.ErrorIs(t, err, apperr.ErrInvalidInput)
				return
			}
			require.NoError(t, err)
			require.Equal(t, c.want, got)
		})
	}

	noEngine := &MemoryService{}
	_, err := noEngine.resolveKeySubject(callerCtx("admin"), tid, true, str("member"))
	require.ErrorIs(t, err, apperr.ErrInvalidInput, "membership cannot be verified without an engine")
}
