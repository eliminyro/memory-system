//go:build integration

package service_test

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/authz"
	"github.com/eliminyro/memory-system/internal/models"
)

// Catches: concurrent first logins of one account (with an issuer and subject, the
// real login shape) leaving two user rows or two tenants, or dropping the subject
// anchor on the surviving row.
func TestProvisionPersonalTenant_ConcurrentFirstLoginsOneUserRow(t *testing.T) {
	db := openServicePG(t)
	store := authz.NewPostgresStore(db)
	svc := newAdminTestSvc(db, store)
	seedFoundingAdmin(t, store)

	email := "first-login-" + uuid.NewString() + "@example.com"
	issuer, subject := "https://accounts.google.com", "sub-"+uuid.NewString()
	const n = 8
	ids := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer wg.Done()
			<-start
			ids[i], errs[i] = svc.ProvisionPersonalTenant(context.Background(), email, "", "", nil, issuer, subject)
		}(i)
	}
	close(start)
	wg.Wait()

	for i := 0; i < n; i++ {
		require.NoError(t, errs[i])
		require.Equal(t, ids[0], ids[i], "every login must resolve to the same tenant")
	}

	var rows []models.TenantUser
	require.NoError(t, db.Where("email = ?", email).Find(&rows).Error)
	require.Len(t, rows, 1, "exactly one user row for the account")
	require.Equal(t, ids[0], rows[0].TenantID.String())
	require.NotNil(t, rows[0].Subject)
	require.Equal(t, subject, *rows[0].Subject, "the surviving row is anchored to the login's subject")
	require.Equal(t, models.TenantUserRoleOwner, rows[0].Role)
}
