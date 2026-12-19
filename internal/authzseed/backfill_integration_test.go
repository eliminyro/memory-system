//go:build integration

package authzseed_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/eliminyro/memory-system/internal/authz"
	"github.com/eliminyro/memory-system/internal/authzseed"
	"github.com/eliminyro/memory-system/internal/database"
	"github.com/eliminyro/memory-system/internal/models"
)

// openPG migrates the full schema (idempotently) against the shared
// TEST_DATABASE_URL. Never drops tables — tests isolate on fresh random UUIDs,
// so the suite is safe to re-run. Run with -p 1 so packages don't write the
// shared DB concurrently.
func openPG(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; Postgres integration test skipped")
	}
	db, err := database.Connect(dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if err := database.Migrate(db, "fake", "fake", 768, database.TenantColumnDefaults{}, database.BaselineGlobalConfigDefaults()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return db
}

func tupleKey(tp authz.Tuple) string {
	return tp.ObjectType + "|" + tp.ObjectID + "|" + tp.Relation + "|" +
		tp.SubjectType + "|" + tp.SubjectID + "|" + tp.SubjectRelation
}

// globalTupleSet snapshots every relation tuple as a key set. Valid for
// idempotency comparison only when nothing else writes between two snapshots.
func globalTupleSet(t *testing.T, db *gorm.DB) map[string]bool {
	t.Helper()
	type row struct {
		ObjectType, ObjectID, Relation, SubjectType, SubjectID, SubjectRelation string
	}
	var rows []row
	if err := db.Table("relation_tuples").Find(&rows).Error; err != nil {
		t.Fatalf("read tuples: %v", err)
	}
	set := make(map[string]bool, len(rows))
	for _, r := range rows {
		set[tupleKey(authz.Tuple(r))] = true
	}
	return set
}

func mustCreate(t *testing.T, db *gorm.DB, v any) {
	t.Helper()
	if err := db.Create(v).Error; err != nil {
		t.Fatalf("create %T: %v", v, err)
	}
}

func TestBackfill_IdempotentAndExpected(t *testing.T) {
	db := openPG(t)
	ctx := context.Background()
	store := authz.NewPostgresStore(db)

	tA := models.Tenant{ID: uuid.New(), Name: "a-" + uuid.NewString()}
	tB := models.Tenant{ID: uuid.New(), Name: "b-" + uuid.NewString()}
	mustCreate(t, db, &tA)
	mustCreate(t, db, &tB)

	tuMember := models.TenantUser{ID: uuid.New(), Email: "m-" + uuid.NewString() + "@x", TenantID: tA.ID, Role: models.TenantUserRoleMember}
	tuAdmin := models.TenantUser{ID: uuid.New(), Email: "a-" + uuid.NewString() + "@x", TenantID: tB.ID, Role: models.TenantUserRoleAdmin}
	mustCreate(t, db, &tuMember)
	mustCreate(t, db, &tuAdmin)

	dA := models.Document{ID: uuid.New(), TenantID: tA.ID, Category: "c", Slug: "s-" + uuid.NewString(), Title: "t"}
	dB := models.Document{ID: uuid.New(), TenantID: tB.ID, Category: "c", Slug: "s-" + uuid.NewString(), Title: "t"}
	mustCreate(t, db, &dA)
	mustCreate(t, db, &dB)

	kA := models.APIKey{ID: uuid.New(), TenantID: tA.ID, KeyHash: uuid.NewString(), Label: "k", Prefix: "p"}
	explicit := "tu-" + uuid.NewString()
	kB := models.APIKey{ID: uuid.New(), TenantID: tB.ID, KeyHash: uuid.NewString(), Label: "k", Prefix: "p", SubjectID: &explicit}
	mustCreate(t, db, &kA)
	mustCreate(t, db, &kB)

	if err := authzseed.Backfill(ctx, store, db); err != nil {
		t.Fatalf("backfill 1: %v", err)
	}
	set1 := globalTupleSet(t, db)
	if err := authzseed.Backfill(ctx, store, db); err != nil {
		t.Fatalf("backfill 2: %v", err)
	}
	set2 := globalTupleSet(t, db)

	// Idempotent: the second run adds/removes nothing.
	if len(set1) != len(set2) {
		t.Fatalf("not idempotent: %d tuples after run 1, %d after run 2", len(set1), len(set2))
	}
	for k := range set1 {
		if !set2[k] {
			t.Fatalf("tuple %q present after run 1 but not run 2", k)
		}
	}

	svcA := authz.ServicePrincipalID(tA.ID.String())
	svcB := authz.ServicePrincipalID(tB.ID.String())
	expect := []authz.Tuple{
		authzseed.CommonPoolViewerWildcard(),
		authzseed.TenantSystemEdge(tA.ID), authzseed.TenantMember(tA.ID, svcA),
		authzseed.TenantSystemEdge(tB.ID), authzseed.TenantMember(tB.ID, svcB),
		authzseed.TenantMember(tA.ID, tuMember.ID.String()),
		authzseed.TenantMember(tB.ID, tuAdmin.ID.String()),
		authzseed.TenantAdmin(tB.ID, tuAdmin.ID.String()),
		authzseed.DocumentTenantEdge(dA.ID, tA.ID),
		authzseed.DocumentTenantEdge(dB.ID, tB.ID),
		authzseed.TenantMember(tB.ID, explicit), // key B's explicit subject
	}
	for _, tp := range expect {
		if !set2[tupleKey(tp)] {
			t.Errorf("missing expected tuple %+v", tp)
		}
	}

	// No cross-tenant leakage.
	forbidden := []authz.Tuple{
		authzseed.TenantMember(tB.ID, tuMember.ID.String()),
		authzseed.TenantMember(tA.ID, tuAdmin.ID.String()),
		authzseed.TenantAdmin(tA.ID, tuAdmin.ID.String()),
		authzseed.TenantMember(tA.ID, explicit),
		// svc principals are tenant members only, never global admins.
		authzseed.SystemAdmin(svcA),
		authzseed.SystemAdmin(svcB),
	}
	for _, tp := range forbidden {
		if set2[tupleKey(tp)] {
			t.Errorf("unexpected cross-tenant tuple %+v", tp)
		}
	}
}

func systemAdminSubjects(t *testing.T, store authz.Store) map[string]bool {
	t.Helper()
	got, err := store.ReadByObjectRelation(context.Background(), authz.TypeSystem, authz.SystemObjectID, authz.RelAdmin)
	if err != nil {
		t.Fatalf("read system admins: %v", err)
	}
	set := make(map[string]bool, len(got))
	for _, tp := range got {
		set[tp.SubjectID] = true
	}
	return set
}

func TestBootstrapAdmins_SeedsConfiguredSkipsUnknown(t *testing.T) {
	db := openPG(t)
	ctx := context.Background()
	store := authz.NewPostgresStore(db)

	tid := uuid.New()
	mustCreate(t, db, &models.Tenant{ID: tid, Name: "adm-" + uuid.NewString()})
	adminEmail := "admin-" + uuid.NewString() + "@x"
	tu := models.TenantUser{ID: uuid.New(), Email: adminEmail, TenantID: tid, Role: models.TenantUserRoleAdmin}
	mustCreate(t, db, &tu)

	before := systemAdminSubjects(t, store)
	ghost := "ghost-" + uuid.NewString() + "@x"
	if err := authzseed.BootstrapAdmins(ctx, store, db, []string{adminEmail, ghost, ""}, nil); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	after := systemAdminSubjects(t, store)

	// The configured email with a tenant_user was seeded.
	if !after[tu.ID.String()] {
		t.Fatalf("expected system admin for %s (subject %s)", adminEmail, tu.ID)
	}
	// The admin tenant's service principal was also granted system admin, so
	// operator API keys (svc:<tenant>) keep the admin tool surface.
	svc := authz.ServicePrincipalID(tid.String())
	if !after[svc] {
		t.Fatalf("expected system admin for admin tenant svc principal %s", svc)
	}
	// Two new subjects were added: the configured admin's tenant_user id and its
	// tenant service principal. ghost@x (no tenant_user) was skipped.
	if len(after) != len(before)+2 {
		t.Fatalf("expected exactly 2 new system admins (human + svc; ghost skipped), before=%d after=%d", len(before), len(after))
	}

	// Idempotent: a second run adds nothing.
	if err := authzseed.BootstrapAdmins(ctx, store, db, []string{adminEmail, ghost, ""}, nil); err != nil {
		t.Fatalf("bootstrap 2: %v", err)
	}
	again := systemAdminSubjects(t, store)
	if len(again) != len(after) {
		t.Fatalf("second bootstrap not idempotent: %d -> %d", len(after), len(again))
	}
}

// TestBootstrapAdmins_RevokesServicePrincipalAdmin: a boot never leaves system
// admin on a tenant's svc principal, whatever the tenant's type or users; real
// admin users keep theirs.
func TestBootstrapAdmins_RevokesServicePrincipalAdmin(t *testing.T) {
	db := openPG(t)
	ctx := context.Background()
	store := authz.NewPostgresStore(db)

	adminTenant := models.Tenant{ID: uuid.New(), Name: "adm-" + uuid.NewString(), Type: models.TenantTypeShared}
	personalTenant := models.Tenant{ID: uuid.New(), Name: "per-" + uuid.NewString(), Type: models.TenantTypePersonal}
	mustCreate(t, db, &adminTenant)
	mustCreate(t, db, &personalTenant)
	adminTU := models.TenantUser{ID: uuid.New(), Email: "adm-" + uuid.NewString() + "@x", TenantID: adminTenant.ID, Role: models.TenantUserRoleAdmin}
	mustCreate(t, db, &adminTU)

	svcOf := func(tn models.Tenant) string { return authz.ServicePrincipalID(tn.ID.String()) }
	for _, subj := range []string{svcOf(adminTenant), svcOf(personalTenant), adminTU.ID.String()} {
		if err := store.Write(ctx, authzseed.SystemAdmin(subj)); err != nil {
			t.Fatalf("seed old grant: %v", err)
		}
	}

	for i := 0; i < 2; i++ { // second run: idempotent
		if err := authzseed.BootstrapAdmins(ctx, store, db, nil, nil); err != nil {
			t.Fatalf("bootstrap: %v", err)
		}
		admins := systemAdminSubjects(t, store)
		if admins[svcOf(adminTenant)] || admins[svcOf(personalTenant)] {
			t.Errorf("svc principals must lose system admin")
		}
		if !admins[adminTU.ID.String()] {
			t.Errorf("real admin user grant must be kept")
		}
	}
}

// TestBackfill_BindsUserlessKeysToOwner: a live subject-less key of a
// single-owner tenant becomes that owner's key (and grants no rights); a tenant
// with several owners, and a revoked key, are left alone; a rerun changes nothing.
func TestBackfill_BindsUserlessKeysToOwner(t *testing.T) {
	db := openPG(t)
	ctx := context.Background()
	store := authz.NewPostgresStore(db)

	single := models.Tenant{ID: uuid.New(), Name: "s-" + uuid.NewString(), Type: models.TenantTypePersonal}
	multi := models.Tenant{ID: uuid.New(), Name: "m-" + uuid.NewString(), Type: models.TenantTypePersonal}
	mustCreate(t, db, &single)
	mustCreate(t, db, &multi)
	owner := models.TenantUser{ID: uuid.New(), Email: "o-" + uuid.NewString() + "@x", TenantID: single.ID, Role: models.TenantUserRoleOwner}
	mustCreate(t, db, &owner)
	for i := 0; i < 2; i++ {
		mustCreate(t, db, &models.TenantUser{ID: uuid.New(), Email: "mo-" + uuid.NewString() + "@x", TenantID: multi.ID, Role: models.TenantUserRoleOwner})
	}
	revoked := time.Now().Add(-time.Hour)
	keySingle := models.APIKey{ID: uuid.New(), TenantID: single.ID, KeyHash: uuid.NewString(), Label: "k", Prefix: "p"}
	keyRevoked := models.APIKey{ID: uuid.New(), TenantID: single.ID, KeyHash: uuid.NewString(), Label: "r", Prefix: "p", RevokedAt: &revoked}
	keyMulti := models.APIKey{ID: uuid.New(), TenantID: multi.ID, KeyHash: uuid.NewString(), Label: "k", Prefix: "p"}
	for _, k := range []*models.APIKey{&keySingle, &keyRevoked, &keyMulti} {
		mustCreate(t, db, k)
	}

	subjectOf := func(id uuid.UUID) *string {
		var k models.APIKey
		if err := db.First(&k, "id = ?", id).Error; err != nil {
			t.Fatal(err)
		}
		return k.SubjectID
	}
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	for i := 0; i < 2; i++ {
		if err := authzseed.Backfill(ctx, store, db); err != nil {
			t.Fatalf("backfill: %v", err)
		}
		if got := subjectOf(keySingle.ID); got == nil || *got != owner.ID.String() {
			t.Fatalf("single-owner key subject = %v, want %s", got, owner.ID)
		}
		if got := subjectOf(keyRevoked.ID); got != nil {
			t.Errorf("revoked key must stay untouched, got %v", *got)
		}
		if got := subjectOf(keyMulti.ID); got != nil {
			t.Errorf("multi-owner tenant key must stay untouched, got %v", *got)
		}
	}
	if systemAdminSubjects(t, store)[owner.ID.String()] {
		t.Errorf("binding a key must not make its owner a system admin")
	}
	if out := logs.String(); !strings.Contains(out, keyMulti.ID.String()) || !strings.Contains(out, multi.ID.String()) {
		t.Errorf("expected a warning naming the key and tenant, got %q", out)
	}
}

func clearSystemAdmins(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.Exec("DELETE FROM relation_tuples WHERE object_type = ? AND relation = ?", authz.TypeSystem, authz.RelAdmin).Error; err != nil {
		t.Fatal(err)
	}
}

// upgradeFixture is a pre-upgrade deployment: a personal tenant with one owner
// user, a subject-less key, and the old seeder's system admin on svc:<tenant>.
func upgradeFixture(t *testing.T, db *gorm.DB, store authz.Store) (models.TenantUser, models.APIKey, string) {
	t.Helper()
	clearSystemAdmins(t, db)
	tn := models.Tenant{ID: uuid.New(), Name: "up-" + uuid.NewString(), Type: models.TenantTypePersonal}
	mustCreate(t, db, &tn)
	owner := models.TenantUser{ID: uuid.New(), Email: "up-" + uuid.NewString() + "@x", TenantID: tn.ID, Role: models.TenantUserRoleOwner}
	mustCreate(t, db, &owner)
	key := models.APIKey{ID: uuid.New(), TenantID: tn.ID, KeyHash: uuid.NewString(), Label: "k", Prefix: "p"}
	mustCreate(t, db, &key)
	svc := authz.ServicePrincipalID(tn.ID.String())
	if err := store.Write(context.Background(), authzseed.SystemAdmin(svc)); err != nil {
		t.Fatal(err)
	}
	return owner, key, svc
}

// Upgrade where the founding owner is not a system admin: the key must keep its
// admin reach (still on svc:<tenant>), not be bound to a non-admin and locked out.
func TestUpgrade_OwnerNotAdmin_KeyStaysAdmin(t *testing.T) {
	db := openPG(t)
	ctx := context.Background()
	store := authz.NewPostgresStore(db)
	owner, key, svc := upgradeFixture(t, db, store)

	for i := 0; i < 2; i++ {
		if err := authzseed.Backfill(ctx, store, db); err != nil {
			t.Fatal(err)
		}
		if err := authzseed.BootstrapAdmins(ctx, store, db, nil, nil); err != nil {
			t.Fatal(err)
		}
		var got models.APIKey
		if err := db.First(&got, "id = ?", key.ID).Error; err != nil || got.SubjectID != nil {
			t.Fatalf("key must stay unbound (err=%v, subject=%v)", err, got.SubjectID)
		}
		if !systemAdminSubjects(t, store)[svc] {
			t.Fatalf("svc grant must stay while the owner %s is not an admin", owner.ID)
		}
	}
}

// Upgrade where the owner is an admin in their own right (allowlisted): the key
// is bound to them and the svc grant is revoked.
func TestUpgrade_OwnerIsAdmin_KeyBoundAndSvcRevoked(t *testing.T) {
	db := openPG(t)
	ctx := context.Background()
	store := authz.NewPostgresStore(db)
	owner, key, svc := upgradeFixture(t, db, store)

	if err := authzseed.Backfill(ctx, store, db); err != nil {
		t.Fatal(err)
	}
	if err := authzseed.BootstrapAdmins(ctx, store, db, []string{owner.Email}, nil); err != nil {
		t.Fatal(err)
	}

	var got models.APIKey
	if err := db.First(&got, "id = ?", key.ID).Error; err != nil || got.SubjectID == nil || *got.SubjectID != owner.ID.String() {
		t.Fatalf("key must be bound to the owner (err=%v, subject=%v)", err, got.SubjectID)
	}
	admins := systemAdminSubjects(t, store)
	if admins[svc] || !admins[owner.ID.String()] {
		t.Fatalf("svc grant must be revoked and the owner stay admin: %v", admins)
	}
}

// Two users whose emails differ only by case: lookups refuse to pick one, and the
// allowlist seeding grants neither.
func TestFindUserByEmail_AmbiguousIsRefused(t *testing.T) {
	db := openPG(t)
	ctx := context.Background()
	store := authz.NewPostgresStore(db)
	tn := models.Tenant{ID: uuid.New(), Name: "amb-" + uuid.NewString(), Type: models.TenantTypeShared}
	mustCreate(t, db, &tn)
	base := "amb-" + uuid.NewString() + "@x.test"
	lower := models.TenantUser{ID: uuid.New(), Email: base, TenantID: tn.ID, Role: models.TenantUserRoleMember}
	upper := models.TenantUser{ID: uuid.New(), Email: strings.ToUpper(base), TenantID: tn.ID, Role: models.TenantUserRoleMember}
	mustCreate(t, db, &lower)
	mustCreate(t, db, &upper)

	if _, err := authzseed.FindUserByEmail(ctx, db, base); !errors.Is(err, authzseed.ErrAmbiguousEmail) {
		t.Fatalf("err = %v, want ErrAmbiguousEmail", err)
	}
	if err := authzseed.BootstrapAdmins(ctx, store, db, []string{base}, nil); err != nil {
		t.Fatal(err)
	}
	admins := systemAdminSubjects(t, store)
	if admins[lower.ID.String()] || admins[upper.ID.String()] {
		t.Fatalf("neither ambiguous user may be made admin")
	}
}
