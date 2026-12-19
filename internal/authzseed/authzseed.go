// Package authzseed populates the RBAC engine's relation tuples out-of-band:
// pure constructors (single source of truth) + idempotent Backfill/BootstrapAdmins
// writers. Write-only; wiring tuples into decisions is Pass 2.
package authzseed

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/eliminyro/memory-system/internal/authz"
	"github.com/eliminyro/memory-system/internal/models"
)

// --- Pure tuple constructors (single source of truth) ---

// TenantSystemEdge returns tenant:<T>#system@system:memory, seeded at tenant
// create; lets global admins reach admin on every tenant via the
// "admin from system" rewrite.
func TenantSystemEdge(tenantID uuid.UUID) authz.Tuple {
	return authz.Tuple{
		ObjectType:  authz.TypeTenant,
		ObjectID:    tenantID.String(),
		Relation:    authz.RelSystem,
		SubjectType: authz.TypeSystem,
		SubjectID:   authz.SystemObjectID,
	}
}

// tenantUserTuple builds tenant:<T>#<relation>@user:<subjectID>, the shape the
// five exported tenant-user constructors share (they differ only by relation).
func tenantUserTuple(tenantID uuid.UUID, relation, subjectID string) authz.Tuple {
	return authz.Tuple{
		ObjectType:  authz.TypeTenant,
		ObjectID:    tenantID.String(),
		Relation:    relation,
		SubjectType: authz.TypeUser,
		SubjectID:   subjectID,
	}
}

// TenantMember returns tenant:<T>#member@user:<subjectID>.
func TenantMember(tenantID uuid.UUID, subjectID string) authz.Tuple {
	return tenantUserTuple(tenantID, authz.RelMember, subjectID)
}

// TenantAdmin returns tenant:<T>#admin@user:<subjectID>.
func TenantAdmin(tenantID uuid.UUID, subjectID string) authz.Tuple {
	return tenantUserTuple(tenantID, authz.RelAdmin, subjectID)
}

// TenantOwner returns tenant:<T>#owner@user:<subjectID>, the personal-tenant
// owner grant. An owner folds up into manager (owner ⇒ manager) but not admin,
// so it confers full self-management without system-admin reach.
func TenantOwner(tenantID uuid.UUID, subjectID string) authz.Tuple {
	return tenantUserTuple(tenantID, authz.RelOwner, subjectID)
}

// TenantManager returns tenant:<T>#manager@user:<subjectID>.
func TenantManager(tenantID uuid.UUID, subjectID string) authz.Tuple {
	return tenantUserTuple(tenantID, authz.RelManager, subjectID)
}

// TenantViewer returns tenant:<T>#viewer@user:<subjectID>.
func TenantViewer(tenantID uuid.UUID, subjectID string) authz.Tuple {
	return tenantUserTuple(tenantID, authz.RelViewer, subjectID)
}

// DocumentTenantEdge returns document:<D>#tenant@tenant:<T>, set at document
// create; routes document viewer/editor through the owning tenant's membership.
func DocumentTenantEdge(docID, tenantID uuid.UUID) authz.Tuple {
	return authz.Tuple{
		ObjectType:  authz.TypeDocument,
		ObjectID:    docID.String(),
		Relation:    authz.RelTenant,
		SubjectType: authz.TypeTenant,
		SubjectID:   tenantID.String(),
	}
}

// DocumentViewer returns document:<D>#viewer@user:<subjectID>, a per-document
// guest read grant.
func DocumentViewer(docID uuid.UUID, subjectID string) authz.Tuple {
	return authz.Tuple{
		ObjectType:  authz.TypeDocument,
		ObjectID:    docID.String(),
		Relation:    authz.RelViewer,
		SubjectType: authz.TypeUser,
		SubjectID:   subjectID,
	}
}

// DocumentEditor returns document:<D>#editor@user:<subjectID>, a per-document
// guest write grant (also confers read via the editor⇒viewer rewrite).
func DocumentEditor(docID uuid.UUID, subjectID string) authz.Tuple {
	return authz.Tuple{
		ObjectType:  authz.TypeDocument,
		ObjectID:    docID.String(),
		Relation:    authz.RelEditor,
		SubjectType: authz.TypeUser,
		SubjectID:   subjectID,
	}
}

// SystemAdmin returns system:memory#admin@user:<subjectID>, the global-admin
// grant seeded from ADMIN_ALLOWED_EMAILS.
func SystemAdmin(subjectID string) authz.Tuple {
	return authz.Tuple{
		ObjectType:  authz.TypeSystem,
		ObjectID:    authz.SystemObjectID,
		Relation:    authz.RelAdmin,
		SubjectType: authz.TypeUser,
		SubjectID:   subjectID,
	}
}

// CommonPoolViewerWildcard returns tenant:<bootstrap>#viewer@user:*, the public
// read grant on the common/bootstrap pool.
func CommonPoolViewerWildcard() authz.Tuple {
	return authz.Tuple{
		ObjectType:  authz.TypeTenant,
		ObjectID:    models.BootstrapTenantID.String(),
		Relation:    authz.RelViewer,
		SubjectType: authz.TypeUser,
		SubjectID:   authz.Wildcard,
	}
}

// APIKeySubjectID resolves an API key's authz subject: explicit subject_id when
// set, else the tenant service principal. Mirrors the auth layer so backfill
// membership matches request-time subjects.
func APIKeySubjectID(k models.APIKey) string {
	if k.SubjectID != nil && *k.SubjectID != "" {
		return *k.SubjectID
	}
	return authz.ServicePrincipalID(k.TenantID.String())
}

// --- Idempotent writers ---

// Backfill derives the full tuple set from existing rows and writes it via
// store. Idempotent: re-running produces the same set. Reads use db, writes use
// store, so it can run inside the migration tx (pass authz.PostgresStore(tx), tx).
//
//   - each tenant           -> system parent edge + svc:<tenant> membership
//   - each tenant_user      -> membership (+ admin when role == admin, + owner when role == owner)
//   - subject-less api_key     -> bound to its tenant's single owner user
//   - each document         -> document#tenant parent edge
//   - each api_key          -> its subject's membership
//   - common/bootstrap pool -> viewer@user:* wildcard (public read)
func Backfill(ctx context.Context, store authz.Store, db *gorm.DB) error {
	// Common/bootstrap pool public read.
	if err := store.Write(ctx, CommonPoolViewerWildcard()); err != nil {
		return err
	}

	var tenants []models.Tenant
	if err := db.WithContext(ctx).Find(&tenants).Error; err != nil {
		return err
	}
	for _, t := range tenants {
		if err := store.Write(ctx, TenantSystemEdge(t.ID)); err != nil {
			return err
		}
		if err := store.Write(ctx, TenantMember(t.ID, authz.ServicePrincipalID(t.ID.String()))); err != nil {
			return err
		}
	}

	var tenantUsers []models.TenantUser
	if err := db.WithContext(ctx).Find(&tenantUsers).Error; err != nil {
		return err
	}
	for _, tu := range tenantUsers {
		if err := store.Write(ctx, TenantMember(tu.TenantID, tu.ID.String())); err != nil {
			return err
		}
		switch tu.Role {
		case models.TenantUserRoleAdmin:
			if err := store.Write(ctx, TenantAdmin(tu.TenantID, tu.ID.String())); err != nil {
				return err
			}
		case models.TenantUserRoleOwner:
			if err := store.Write(ctx, TenantOwner(tu.TenantID, tu.ID.String())); err != nil {
				return err
			}
		}
	}

	// Bind leftover subject-less keys to their tenant's owner user. (The
	// svc:<tenant> system admin grants of earlier versions go in BootstrapAdmins,
	// after the allowlisted admins are seeded.)
	if err := assignOwnersToUserlessKeys(ctx, store, db, slog.Default()); err != nil {
		return err
	}

	var keys []models.APIKey
	if err := db.WithContext(ctx).Find(&keys).Error; err != nil {
		return err
	}
	// Keys still without a subject (tenants with no single owner) stay plain
	// svc:<tenant> members.
	for _, k := range keys {
		if err := store.Write(ctx, TenantMember(k.TenantID, APIKeySubjectID(k))); err != nil {
			return err
		}
	}

	// Documents can be the largest table; stream in batches to bound memory.
	var batch []models.Document
	return db.WithContext(ctx).FindInBatches(&batch, 1000, func(_ *gorm.DB, _ int) error {
		for _, d := range batch {
			if err := store.Write(ctx, DocumentTenantEdge(d.ID, d.TenantID)); err != nil {
				return err
			}
		}
		return nil
	}).Error
}

// ErrAmbiguousEmail means several tenant_users rows match one email ignoring case.
var ErrAmbiguousEmail = errors.New("several users match this email")

// FindUserByEmail looks a user up by email ignoring case. It returns (nil, nil)
// when none matches and ErrAmbiguousEmail when more than one does, so callers
// never pick one of several.
func FindUserByEmail(ctx context.Context, db *gorm.DB, email string) (*models.TenantUser, error) {
	var rows []models.TenantUser
	if err := db.WithContext(ctx).Where("LOWER(email) = ?", strings.ToLower(strings.TrimSpace(email))).
		Limit(2).Find(&rows).Error; err != nil {
		return nil, err
	}
	switch len(rows) {
	case 0:
		return nil, nil
	case 1:
		return &rows[0], nil
	default:
		return nil, ErrAmbiguousEmail
	}
}

type options struct{ oauthConfigured bool }

// Option tunes BootstrapAdmins.
type Option func(*options)

// WithOAuthConfigured tells BootstrapAdmins that admins can log in over OAuth, so
// an admin user without an API key still counts as a usable admin.
func WithOAuthConfigured(on bool) Option { return func(o *options) { o.oauthConfigured = on } }

// BootstrapAdmins seeds system:memory#admin for each email with a tenant_users
// row (verified email -> tenant_users.id); unknown emails are skipped, never
// invented. Also revokes leftover svc:<tenant> system#admin grants (see
// RevokeServicePrincipalAdmins). Idempotent. Pass the parsed ADMIN_ALLOWED_EMAILS
// list here.
func BootstrapAdmins(ctx context.Context, store authz.Store, db *gorm.DB, emails []string, logger *slog.Logger, opts ...Option) error {
	if logger == nil {
		logger = slog.Default()
	}
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	for _, email := range emails {
		email = strings.ToLower(strings.TrimSpace(email))
		if email == "" {
			continue
		}
		found, err := FindUserByEmail(ctx, db, email)
		if errors.Is(err, ErrAmbiguousEmail) {
			logger.Error("authzseed: bootstrap admin skipped, several users match this email", "email", email)
			continue
		}
		if err != nil {
			return err
		}
		if found == nil {
			logger.Warn("authzseed: bootstrap admin skipped, no tenant_user row", "email", email)
			continue
		}
		tu := *found
		if err := store.Write(ctx, SystemAdmin(tu.ID.String())); err != nil {
			return err
		}
		logger.Info("authzseed: bootstrap admin seeded", "email", email, "subject_id", tu.ID.String())
	}
	// Allowlisted admins are seeded, so keys of an owner who is a system admin can
	// now move off their svc:<tenant> grant, which is then revoked.
	if err := assignOwnersToUserlessKeys(ctx, store, db, logger); err != nil {
		return err
	}
	if err := RevokeServicePrincipalAdmins(ctx, store, db, logger, o.oauthConfigured); err != nil {
		return err
	}
	// Keys held back only by a svc grant that is now gone can be bound too.
	return assignOwnersToUserlessKeys(ctx, store, db, logger)
}

// RevokeServicePrincipalAdmins removes the system:memory#admin grants a former
// boot-time seeder gave to tenant service principals (svc:<tenant>), which made
// any subject-less API key of such a tenant a system admin that demotion never
// revoked. Real users' grants are never touched. Admin reachability decides how
// far it goes: while no user with a tenant_users row holds system admin and is
// usable (has a live key, or OAuth is configured), a svc
// grant that a live subject-less key still resolves to is kept (the operator
// would be locked out) and an error is logged; dangling grants always go.
// Idempotent.
func RevokeServicePrincipalAdmins(ctx context.Context, store authz.Store, db *gorm.DB, logger *slog.Logger, oauthConfigured bool) error {
	tuples, err := store.ReadByObjectRelation(ctx, authz.TypeSystem, authz.SystemObjectID, authz.RelAdmin)
	if err != nil {
		return err
	}
	var userIDs []uuid.UUID
	for _, t := range tuples {
		if t.SubjectType == authz.TypeUser && !isServicePrincipalGrant(t) {
			if id, err := uuid.Parse(t.SubjectID); err == nil {
				userIDs = append(userIDs, id)
			}
		}
	}
	var existing []string
	withKey := map[string]bool{}
	if len(userIDs) > 0 {
		var ids []uuid.UUID
		if err := db.WithContext(ctx).Model(&models.TenantUser{}).Where("id IN ?", userIDs).Pluck("id", &ids).Error; err != nil {
			return err
		}
		for _, id := range ids {
			existing = append(existing, id.String())
		}
		if len(existing) > 0 {
			var subjects []string
			if err := db.WithContext(ctx).Model(&models.APIKey{}).
				Where("subject_id IN ? AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)", existing, time.Now()).
				Distinct().Pluck("subject_id", &subjects).Error; err != nil {
				return err
			}
			for _, sub := range subjects {
				withKey[sub] = true
			}
		}
	}
	var keyed []uuid.UUID
	if err := db.WithContext(ctx).Model(&models.APIKey{}).
		Where("subject_id IS NULL AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)", time.Now()).
		Distinct().Pluck("tenant_id", &keyed).Error; err != nil {
		return err
	}
	keep := make(map[string]bool, len(keyed))
	for _, id := range keyed {
		keep[authz.ServicePrincipalID(id.String())] = true
	}
	return revokeServiceAdmins(ctx, store, tuples, usableAdmins(existing, withKey, oauthConfigured) > 0, keep, logger)
}

// usableAdmins counts the admin users who can actually act as admin: they hold a
// live API key, or OAuth login is available.
func usableAdmins(existing []string, withKey map[string]bool, oauthConfigured bool) int {
	n := 0
	for _, id := range existing {
		if oauthConfigured || withKey[id] {
			n++
		}
	}
	return n
}

// revokeServiceAdmins deletes the svc grants among tuples: all of them when a real
// admin is reachable, otherwise only those no live key resolves to.
func revokeServiceAdmins(ctx context.Context, store authz.Store, tuples []authz.Tuple, realAdminReachable bool, keyed map[string]bool, logger *slog.Logger) error {
	for _, t := range tuples {
		if !isServicePrincipalGrant(t) {
			continue
		}
		if !realAdminReachable && keyed[t.SubjectID] {
			logger.Error("authzseed: keeping svc:<tenant> system admin grant, no user is a system admin; "+
				"allowlist an admin user (ADMIN_ALLOWED_EMAILS) so the key can move to its owner",
				"subject", t.SubjectID)
			continue
		}
		if err := store.Delete(ctx, t); err != nil {
			return err
		}
	}
	return nil
}

func isServicePrincipalGrant(t authz.Tuple) bool {
	raw, ok := strings.CutPrefix(t.SubjectID, authz.ServicePrincipalPrefix)
	if !ok || t.SubjectType != authz.TypeUser || t.SubjectRelation != "" {
		return false
	}
	_, err := uuid.Parse(raw)
	return err == nil
}

// TenantOwnerUsers returns the users that own a tenant according to its owner
// tuples, keeping only real users of that tenant (tenant_users rows): service
// principals, wildcards and dangling subjects are ignored.
func TenantOwnerUsers(ctx context.Context, store authz.Store, db *gorm.DB, tenantID uuid.UUID) ([]string, error) {
	tuples, err := store.ReadByObjectRelation(ctx, authz.TypeTenant, tenantID.String(), authz.RelOwner)
	if err != nil {
		return nil, err
	}
	var ids []uuid.UUID
	for _, t := range tuples {
		if t.SubjectType != authz.TypeUser || t.SubjectRelation != "" || isServicePrincipalGrant(authz.Tuple{SubjectType: t.SubjectType, SubjectID: t.SubjectID}) {
			continue
		}
		if id, err := uuid.Parse(t.SubjectID); err == nil {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	var existing []uuid.UUID
	if err := db.WithContext(ctx).Model(&models.TenantUser{}).
		Where("id IN ? AND tenant_id = ?", ids, tenantID).Pluck("id", &existing).Error; err != nil {
		return nil, err
	}
	out := make([]string, len(existing))
	for i, id := range existing {
		out[i] = id.String()
	}
	return out, nil
}

// assignOwnersToUserlessKeys binds every live subject-less key to its tenant's
// single owner user (from the owner tuples), so a key always belongs to a user. It
// grants no rights. A tenant with zero or several owners is left alone with a
// warning, and so is a key whose svc:<tenant> principal still holds system admin
// while its owner does not (binding would lock the operator out; an error says to
// allowlist an admin user). Each key is updated in its own transaction with
// WHERE subject_id IS NULL, so reruns and concurrent replicas are no-ops.
func assignOwnersToUserlessKeys(ctx context.Context, store authz.Store, db *gorm.DB, logger *slog.Logger) error {
	var keys []models.APIKey
	if err := db.WithContext(ctx).
		Where("subject_id IS NULL AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)", time.Now()).
		Order("created_at ASC, id ASC").Find(&keys).Error; err != nil {
		return err
	}
	if len(keys) == 0 {
		return nil
	}
	admins := map[string]bool{}
	adminTuples, err := store.ReadByObjectRelation(ctx, authz.TypeSystem, authz.SystemObjectID, authz.RelAdmin)
	if err != nil {
		return err
	}
	for _, t := range adminTuples {
		admins[t.SubjectID] = true
	}
	for _, k := range keys {
		owners, err := TenantOwnerUsers(ctx, store, db, k.TenantID)
		if err != nil {
			return err
		}
		if len(owners) != 1 {
			logger.Warn("authzseed: key left without a user, tenant has no single owner",
				"key_id", k.ID, "tenant_id", k.TenantID, "owners", len(owners))
			continue
		}
		owner := owners[0]
		if admins[authz.ServicePrincipalID(k.TenantID.String())] && !admins[owner] {
			logger.Error("authzseed: key stays on its svc:<tenant> admin grant, its tenant owner is not a system admin; "+
				"allowlist an admin user (ADMIN_ALLOWED_EMAILS)",
				"key_id", k.ID, "tenant_id", k.TenantID, "owner", owner)
			continue
		}
		err = db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			st := store
			if _, ok := store.(*authz.PostgresStore); ok {
				st = authz.NewPostgresStore(tx)
			}
			if err := st.Write(ctx, TenantMember(k.TenantID, owner)); err != nil {
				return err
			}
			return tx.Model(&models.APIKey{}).
				Where("id = ? AND subject_id IS NULL", k.ID).
				Update("subject_id", owner).Error
		})
		if err != nil {
			return err
		}
	}
	return nil
}
