//go:build integration

package authletas

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"testing"

	"github.com/eliminyro/authlet/pkg/idp"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/database"
	"github.com/eliminyro/memory-system/internal/models"
)

// A claim email already held by another identity makes Postgres reject the email
// update with 23505. The login still succeeds and the stored email stays.
func TestMemoryUserResolver_EmailRefreshConflictKeepsOldEmail_Postgres(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; Postgres integration test skipped")
	}
	db, err := database.Connect(dsn)
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db, "fake", "fake", 768, database.TenantColumnDefaults{}, database.BaselineGlobalConfigDefaults()))

	suffix := uuid.NewString()
	t1 := models.Tenant{Name: "refresh-1-" + suffix}
	t2 := models.Tenant{Name: "refresh-2-" + suffix}
	require.NoError(t, db.Create(&t1).Error)
	require.NoError(t, db.Create(&t2).Error)
	t.Cleanup(func() {
		_ = db.Delete(&models.Tenant{}, "id IN ?", []uuid.UUID{t1.ID, t2.ID}).Error
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})

	issuer := "iss-" + suffix
	sub1, sub2 := "sub-1-"+suffix, "sub-2-"+suffix
	ownEmail, heldEmail := "own-"+suffix+"@example.com", "held-"+suffix+"@example.com"
	u1 := models.TenantUser{Issuer: &issuer, Subject: &sub1, Email: ownEmail, TenantID: t1.ID, Role: models.TenantUserRoleOwner}
	u2 := models.TenantUser{Issuer: &issuer, Subject: &sub2, Email: heldEmail, TenantID: t2.ID, Role: models.TenantUserRoleOwner}
	require.NoError(t, db.Create(&u1).Error)
	require.NoError(t, db.Create(&u2).Error)

	buf := &bytes.Buffer{}
	r := &MemoryUserResolver{DB: db, Logger: slog.New(slog.NewJSONHandler(buf, nil))}
	id, err := r.Resolve(context.Background(), idp.Claims{
		Issuer: issuer, Subject: sub1, Email: heldEmail, EmailVerified: true,
	})
	require.NoError(t, err, "login must not fail on an email conflict")
	require.Equal(t, u1.ID.String(), id)

	var got models.TenantUser
	require.NoError(t, db.First(&got, "id = ?", u1.ID).Error)
	require.Equal(t, ownEmail, got.Email, "refresh skipped on the unique conflict")
	require.Contains(t, buf.String(), "email refresh skipped")
	require.Contains(t, buf.String(), "23505", "the skip comes from Postgres's unique violation")
}
