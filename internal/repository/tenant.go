package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/eliminyro/memory-system/internal/authz"
	apperr "github.com/eliminyro/memory-system/internal/errors"
	"github.com/eliminyro/memory-system/internal/models"
)

type TenantRepository struct {
	db *gorm.DB
}

func NewTenantRepository(db *gorm.DB) *TenantRepository {
	return &TenantRepository{db: db}
}

func (r *TenantRepository) Create(ctx context.Context, tenant *models.Tenant) error {
	return r.db.WithContext(ctx).Create(tenant).Error
}

func (r *TenantRepository) GetByID(ctx context.Context, id uuid.UUID) (*models.Tenant, error) {
	var tenant models.Tenant
	if err := r.db.WithContext(ctx).First(&tenant, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("%w: tenant %s", apperr.ErrNotFound, id)
		}
		return nil, err
	}
	return &tenant, nil
}

func (r *TenantRepository) List(ctx context.Context) ([]models.Tenant, error) {
	var tenants []models.Tenant
	if err := r.db.WithContext(ctx).Order("name").Find(&tenants).Error; err != nil {
		return nil, err
	}
	return tenants, nil
}

// GetByIDs fetches the tenants for the given ids in one query. Used by the read
// path to label cross-tenant results with their owning tenant's name/type
// without an N+1. Missing ids are simply absent from the result.
func (r *TenantRepository) GetByIDs(ctx context.Context, ids []uuid.UUID) ([]models.Tenant, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var tenants []models.Tenant
	if err := r.db.WithContext(ctx).Where("id IN ?", ids).Find(&tenants).Error; err != nil {
		return nil, err
	}
	return tenants, nil
}

func (r *TenantRepository) Update(ctx context.Context, tenant *models.Tenant) error {
	return r.db.WithContext(ctx).Save(tenant).Error
}

// Patch reads the tenant under a row lock, applies mutate and saves it, all in one
// transaction, so two concurrent patches to different fields both survive. A mutate
// error rolls back and is returned unchanged.
func (r *TenantRepository) Patch(ctx context.Context, id uuid.UUID, mutate func(*models.Tenant) error) (*models.Tenant, error) {
	var tenant models.Tenant
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&tenant, id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("%w: tenant %s", apperr.ErrNotFound, id)
			}
			return err
		}
		if err := mutate(&tenant); err != nil {
			return err
		}
		return tx.Save(&tenant).Error
	})
	if err != nil {
		return nil, err
	}
	return &tenant, nil
}

// Delete removes a tenant and everything scoped to it in one transaction: its
// documents (via purgeDocuments, shared with document delete), API keys, every
// per-tenant bookkeeping table (including mutation_history, which holds pre-change
// document text, and metric_events) and the authz tuples. tenant_users cascade via
// their FK. Leaving any of these behind orphans rows and, for the tuples, leaves live
// authorization grants pointing at a tenant that no longer exists.
func (r *TenantRepository) Delete(ctx context.Context, id uuid.UUID) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := purgeDocuments(tx, id, nil); err != nil {
			return err
		}

		// Tables keyed by tenant_id. Add new tenant-scoped tables here; the
		// integration test enumerates tenant_id columns and fails on a missing one.
		for _, table := range []string{
			"api_keys", "document_edges", "import_jobs", "cleanup_queue", "override_log",
			"deletion_events", "mutation_history", "metric_events",
		} {
			if err := tx.Exec("DELETE FROM "+table+" WHERE tenant_id = ?", id).Error; err != nil {
				return fmt.Errorf("delete tenant %s: %w", table, err)
			}
		}

		// Tenant-scoped authz tuples. The tenant id occupies two positions:
		//   - object: tenant:<id>#{system,admin,owner,manager,member,viewer}@... grants.
		//   - subject: document:<d>#tenant@tenant:<id> edges.
		if err := tx.Exec(`
			DELETE FROM relation_tuples
			WHERE (object_type = ? AND object_id = ?)
			   OR (subject_type = ? AND subject_id = ?)
		`, authz.TypeTenant, id.String(), authz.TypeTenant, id.String()).Error; err != nil {
			return fmt.Errorf("delete tenant tuples: %w", err)
		}

		// Service-principal tuples: the tenant's svc principal is a user subject
		// (subject_type=user, subject_id="svc:<tenant>") and can hold grants OUTSIDE
		// the tenant object, notably system:memory#admin, so it needs its own prune.
		if err := tx.Exec(`
			DELETE FROM relation_tuples
			WHERE subject_type = ? AND subject_id = ?
		`, authz.TypeUser, authz.ServicePrincipalID(id.String())).Error; err != nil {
			return fmt.Errorf("delete tenant service-principal tuples: %w", err)
		}

		result := tx.Delete(&models.Tenant{}, id)
		if result.Error != nil {
			return fmt.Errorf("delete tenant: %w", result.Error)
		}
		if result.RowsAffected == 0 {
			return fmt.Errorf("%w: tenant %s", apperr.ErrNotFound, id)
		}
		return nil
	})
}
