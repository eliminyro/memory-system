package authzseed

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/authz"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

func adminTuples(t *testing.T, store authz.Store) []authz.Tuple {
	t.Helper()
	got, err := store.ReadByObjectRelation(context.Background(), authz.TypeSystem, authz.SystemObjectID, authz.RelAdmin)
	require.NoError(t, err)
	return got
}

// With a reachable real admin, every svc:<tenant> grant goes, real admin users
// stay, and a rerun changes nothing.
func TestRevokeServiceAdmins_RealAdminReachable(t *testing.T) {
	ctx := context.Background()
	store := authz.NewMemoryStore()
	svcA := authz.ServicePrincipalID(uuid.NewString())
	svcB := authz.ServicePrincipalID(uuid.NewString())
	realAdmin := uuid.NewString()
	for _, tup := range []authz.Tuple{SystemAdmin(svcA), SystemAdmin(svcB), SystemAdmin(realAdmin)} {
		require.NoError(t, store.Write(ctx, tup))
	}

	require.NoError(t, revokeServiceAdmins(ctx, store, adminTuples(t, store), true, map[string]bool{svcA: true}, discard))
	require.ElementsMatch(t, []authz.Tuple{SystemAdmin(realAdmin)}, adminTuples(t, store))

	first := adminTuples(t, store)
	require.NoError(t, revokeServiceAdmins(ctx, store, first, true, nil, discard))
	require.ElementsMatch(t, first, adminTuples(t, store))
}

// With no reachable real admin, a svc grant a live key resolves to stays (the
// operator would be locked out); a dangling one still goes.
func TestRevokeServiceAdmins_NoRealAdminKeepsKeyedGrants(t *testing.T) {
	ctx := context.Background()
	store := authz.NewMemoryStore()
	keyed := authz.ServicePrincipalID(uuid.NewString())
	dangling := authz.ServicePrincipalID(uuid.NewString())
	for _, tup := range []authz.Tuple{SystemAdmin(keyed), SystemAdmin(dangling)} {
		require.NoError(t, store.Write(ctx, tup))
	}

	require.NoError(t, revokeServiceAdmins(ctx, store, adminTuples(t, store), false, map[string]bool{keyed: true}, discard))
	require.ElementsMatch(t, []authz.Tuple{SystemAdmin(keyed)}, adminTuples(t, store))
}

// An admin user only counts as reachable when usable: they hold a live key, or
// OAuth login is available.
func TestUsableAdmins(t *testing.T) {
	existing := []string{"a", "b"}
	require.Equal(t, 0, usableAdmins(existing, map[string]bool{}, false), "no key and no OAuth")
	require.Equal(t, 1, usableAdmins(existing, map[string]bool{"b": true}, false), "one admin holds a key")
	require.Equal(t, 2, usableAdmins(existing, map[string]bool{}, true), "OAuth makes both usable")
	require.Equal(t, 0, usableAdmins(nil, map[string]bool{"x": true}, true), "no admin users")
}
