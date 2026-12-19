package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"gorm.io/datatypes"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/eliminyro/memory-system/internal/authletstore"
	"github.com/eliminyro/memory-system/internal/authz"
	"github.com/eliminyro/memory-system/internal/authzseed"
	"github.com/eliminyro/memory-system/internal/models"
)

// DefaultMaxOpenConns is the connection pool size used when none is configured.
const DefaultMaxOpenConns = 10

// ConnectOption tunes Connect.
type ConnectOption func(*connectOptions)

type connectOptions struct{ maxOpenConns int }

// WithMaxOpenConns sets the pool size; n <= 0 keeps DefaultMaxOpenConns.
func WithMaxOpenConns(n int) ConnectOption {
	return func(o *connectOptions) {
		if n > 0 {
			o.maxOpenConns = n
		}
	}
}

func Connect(databaseURL string, opts ...ConnectOption) (*gorm.DB, error) {
	co := connectOptions{maxOpenConns: DefaultMaxOpenConns}
	for _, o := range opts {
		o(&co)
	}
	db, err := gorm.Open(postgres.Open(databaseURL), &gorm.Config{
		Logger: newSlogGormLogger(slog.Default()),
	})
	if err != nil {
		return nil, fmt.Errorf("connect to database: %w", err)
	}

	// PostgreSQL is mandatory (audit #8.2): near-duplicate self-joins, pgvector,
	// and tsvector are Postgres-only; the sqlite gorm driver (unit tests only)
	// silently degrades them. Fail fast rather than serve a half-broken corpus.
	if name := db.Name(); name != "postgres" {
		return nil, fmt.Errorf("unsupported database dialect %q: memory-system requires PostgreSQL", name)
	}

	// Connection pool settings
	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("get sql.DB: %w", err)
	}
	sqlDB.SetMaxOpenConns(co.maxOpenConns)
	sqlDB.SetMaxIdleConns(min(5, co.maxOpenConns))
	sqlDB.SetConnMaxLifetime(30 * time.Minute)

	// Enable pgvector extension
	if err := db.Exec("CREATE EXTENSION IF NOT EXISTS vector").Error; err != nil {
		return nil, fmt.Errorf("enable pgvector: %w", err)
	}

	slog.Info("database connected", "dialect", db.Name())
	return db, nil
}

// migrateAdvisoryLock serializes schema migration across replicas: gorm
// AutoMigrate is check-then-act and not concurrency-safe, so concurrent boots
// race the DDL and crashloop. A tx-scoped advisory lock (like retention /
// bootstrap / signing-key activation) makes losers block, then observe a
// fully-migrated schema so their AutoMigrate/DDL is a no-op. Use a distinct
// fixed key (not shared with retention/rotation locks).
const migrateAdvisoryLock int64 = 0x4D49475241544531 // "MIGRATE1"

// TenantColumnDefaults are the operator-chosen DB-level defaults for the three
// per-tenant toggles. Migrate applies them via ALTER COLUMN SET DEFAULT after
// AutoMigrate, so raw INSERTs into tenants pick up the deploy-time choice.
type TenantColumnDefaults struct {
	DuplicateGuard     bool
	CleanupScanEnabled bool
}

// GlobalConfigDefaults are the env-derived bootstrap values seeded into the
// instance_config singleton at migrate time; once the row exists a stored value
// wins (seed is ON CONFLICT DO NOTHING).
type GlobalConfigDefaults struct {
	MMRLambda             float64
	CandidatePool         int
	FallbackThreshold     int
	SnippetChars          int
	HistoryRetentionDays  int
	DuplicateGuardDefault bool
	CleanupScanDefault    bool
	DuplicateThreshold    float64
	SelfServicePolicy     string
	SignupDomains         string
	AdminEmails           string
	CleanupEnabled        bool
	CleanupIntervalHours  int
	RetentionSweepEnabled bool
	MetricsRetentionDays  int
	RateLimitRPS          float64
	RateLimitBurst        int
	TrustedProxyDepth     int
	MaxRequestBytes       int64
	LogLevel              string
	WebhookURL            string
	RequireConfigListener bool
}

// BaselineGlobalConfigDefaults returns the built-in seed values (matching the
// InstanceConfig column defaults) for callers that don't source them from env.
func BaselineGlobalConfigDefaults() GlobalConfigDefaults {
	return GlobalConfigDefaults{
		MMRLambda: 0.5, CandidatePool: 20, SnippetChars: 400, HistoryRetentionDays: 90,
		DuplicateGuardDefault: true, CleanupScanDefault: true,
		DuplicateThreshold: 0.85, SelfServicePolicy: models.SelfServicePolicyOpen,
		CleanupEnabled: true, CleanupIntervalHours: 24,
		RetentionSweepEnabled: true, MetricsRetentionDays: 90,
		RateLimitRPS: 20, RateLimitBurst: 40, TrustedProxyDepth: 0, MaxRequestBytes: 1048576,
		LogLevel: "info",
	}
}

func Migrate(db *gorm.DB, provider, model string, dimensions int, td TenantColumnDefaults, gc GlobalConfigDefaults) error {
	slog.Info("running migrations", "provider", provider, "model", model, "dimensions", dimensions)
	// All DDL, backfills, and seeds in one transaction so a crash rolls back
	// cleanly. Postgres allows DDL in transactions: CREATE/ALTER/UPDATE/INSERT.
	if err := db.Transaction(func(tx *gorm.DB) error {
		// lock_timeout bounds the DDL table-lock waits so a stuck migration
		// surfaces instead of hanging boot forever.
		if err := tx.Exec("SET LOCAL lock_timeout = '60s'").Error; err != nil {
			return fmt.Errorf("set migrate lock_timeout: %w", err)
		}
		if err := tx.Exec("SELECT pg_advisory_xact_lock(?)", migrateAdvisoryLock).Error; err != nil {
			return fmt.Errorf("acquire migrate advisory lock: %w", err)
		}
		// Probe the corpus under the lock and BEFORE AutoMigrate (which may reset
		// atttypmod). A probe error aborts the boot: it must never read as "empty".
		existingDim, err := probeCorpusDim(tx)
		if err != nil {
			return fmt.Errorf("probe existing embeddings: %w", err)
		}
		corpusPopulated := existingDim > 0
		if corpusPopulated && existingDim != dimensions {
			return fmt.Errorf("embedding dimension mismatch: existing vectors are %d-dim, config wants %d — re-embed all data to fix", existingDim, dimensions)
		}
		return migrateInTx(tx, provider, model, dimensions, corpusPopulated, td, gc)
	}); err != nil {
		return err
	}

	slog.Info("migrations complete")
	return nil
}

// probeCorpusDim returns the dimension of any stored section embedding, or 0 when the
// corpus is empty or the sections table does not exist yet (fresh database). Any other
// error is returned; existence is checked first because a failed statement would abort
// the surrounding transaction.
func probeCorpusDim(tx *gorm.DB) (int, error) {
	var hasColumn bool
	if err := tx.Raw(`
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = 'sections' AND column_name = 'embedding'
		)`).Scan(&hasColumn).Error; err != nil {
		return 0, err
	}
	if !hasColumn {
		return 0, nil
	}
	var dim int
	if err := tx.Raw(`SELECT vector_dims(embedding) FROM sections WHERE embedding IS NOT NULL LIMIT 1`).Scan(&dim).Error; err != nil {
		return 0, err
	}
	return dim, nil
}

func migrateInTx(tx *gorm.DB, provider, model string, dimensions int, corpusPopulated bool, td TenantColumnDefaults, gc GlobalConfigDefaults) error {
	// Migrate all models — Tenant first (referenced by Document, APIKey, TenantUser)
	if err := tx.AutoMigrate(
		&models.Tenant{},
		&models.TenantUser{},
		&models.APIKey{},
		&models.Document{},
		&models.Section{},
		&models.Edge{},
		&models.DocTypePolicy{},
		&models.OverrideLog{},
		&models.CleanupQueue{},
		&models.DeletionEvent{},
		&models.MetricEvent{},
		&models.MutationHistory{},
		&models.EmbeddingMetadata{},
		&models.InstanceConfig{},
		&models.ImportJob{},
		// authlet tables — Phase A of authlet integration
		&authletstore.OAuthClient{},
		&authletstore.OAuthCode{},
		&authletstore.OAuthRefreshToken{},
		&authletstore.FamilyRevocation{},
		&authletstore.AuthletSigningKey{},
		// authorization engine relation tuples
		&authz.RelationTuple{},
	); err != nil {
		return fmt.Errorf("auto-migrate: %w", err)
	}

	// Embedding-identity guard (audit #13/#16): freeze the (provider, model, dim)
	// that built the corpus and refuse a swap that would corrupt
	// similarity/dedup/retention. After AutoMigrate so the table exists.
	if err := guardEmbeddingIdentity(tx, provider, model, dimensions, corpusPopulated); err != nil {
		return err
	}

	// Bootstrap tenant: insert the default tenant for existing data with the
	// operator-chosen toggle defaults (td) set explicitly (it runs before the
	// ALTER COLUMN SET DEFAULT block). td is pre-validated (DDL rejects bind params).
	bootstrapSQL := fmt.Sprintf(`
		INSERT INTO tenants (id, name, duplicate_guard, cleanup_scan_enabled, created_at, updated_at)
		VALUES ('00000000-0000-0000-0000-000000000001', 'default', %t, %t, NOW(), NOW())
		ON CONFLICT (id) DO NOTHING
	`, td.DuplicateGuard, td.CleanupScanEnabled)
	if err := tx.Exec(bootstrapSQL).Error; err != nil {
		return fmt.Errorf("bootstrap tenant: %w", err)
	}

	// Ensure embedding column has the correct dimension
	alterSQL := fmt.Sprintf(
		`ALTER TABLE sections ALTER COLUMN embedding TYPE vector(%d)`, dimensions,
	)
	if err := tx.Exec(alterSQL).Error; err != nil {
		return fmt.Errorf("set embedding dimension: %w", err)
	}

	// Structural DDL AutoMigrate can't express: the tsv generated column plus the
	// GIN / HNSW / partial-unique indexes. Idempotent; runs after AutoMigrate.
	schemaDDL := []string{
		`DO $$ BEGIN
			ALTER TABLE sections ADD COLUMN IF NOT EXISTS tsv tsvector
				GENERATED ALWAYS AS (to_tsvector('english', content)) STORED;
		EXCEPTION WHEN duplicate_column THEN NULL;
		END $$`,
		`CREATE INDEX IF NOT EXISTS idx_sections_tsv ON sections USING gin(tsv)`,
		`CREATE INDEX IF NOT EXISTS idx_sections_embedding ON sections USING hnsw (embedding vector_cosine_ops) WITH (m = 16, ef_construction = 64)`,
		// One ACTIVE doc per (tenant, path): partial unique so an archived row frees
		// the slot for re-store. AutoMigrate can't express a partial index.
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_doc_tenant_path_active ON documents (tenant_id, category, COALESCE(subcategory, ''), slug) WHERE archived_at IS NULL`,
		// One unresolved cleanup_queue row per (tenant, doc_a, doc_b): partial unique
		// keeps the check-then-insert Upsert race-safe; resolved rows don't block re-enqueue.
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_cleanup_pending_pair ON cleanup_queue (tenant_id, doc_a_id, doc_b_id) WHERE resolved_at IS NULL`,
		// One edge per (source, target, type); backs Create's idempotent-on-conflict path.
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_document_edges_triple ON document_edges (source_document_id, target_document_id, edge_type)`,
		// metric_events access paths: per-tenant windowed counters and event-type prune.
		`CREATE INDEX IF NOT EXISTS idx_metric_events_tenant_created ON metric_events (tenant_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_metric_events_type_created ON metric_events (event_type, created_at)`,
	}

	// cleanup_queue has no FK to documents (candidate ids may predate the row), so a
	// trigger removes a deleted document's rows in the same transaction. The one-off
	// DELETE clears rows orphaned before the trigger existed; idempotent.
	schemaDDL = append(schemaDDL,
		`DELETE FROM cleanup_queue q WHERE NOT EXISTS (SELECT 1 FROM documents d WHERE d.id = q.doc_a_id)
			OR NOT EXISTS (SELECT 1 FROM documents d WHERE d.id = q.doc_b_id)`,
		`CREATE OR REPLACE FUNCTION delete_cleanup_queue_for_document() RETURNS trigger
			LANGUAGE plpgsql AS $$
		BEGIN
			DELETE FROM cleanup_queue WHERE doc_a_id = OLD.id OR doc_b_id = OLD.id;
			RETURN NULL;
		END $$`,
		// Created only when missing: DROP TRIGGER would take an ACCESS EXCLUSIVE
		// lock on documents on every boot.
		`DO $$ BEGIN
			IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'documents_cleanup_queue_delete'
			               AND tgrelid = 'documents'::regclass) THEN
				CREATE TRIGGER documents_cleanup_queue_delete
					AFTER DELETE ON documents
					FOR EACH ROW EXECUTE FUNCTION delete_cleanup_queue_for_document();
			END IF;
		END $$`,
	)

	// Config-invalidation: one notify function (channel via TG_ARGV) serving every
	// config table, plus the instance_config trigger. AFTER-trigger pg_notify fires
	// at commit, so a listener always reads a committed row. Idempotent.
	schemaDDL = append(schemaDDL,
		`CREATE OR REPLACE FUNCTION notify_config_change() RETURNS trigger
			LANGUAGE plpgsql AS $$
		BEGIN
			PERFORM pg_notify(TG_ARGV[0], '');
			RETURN NULL;
		END $$`,
		`DROP TRIGGER IF EXISTS instance_config_notify ON instance_config`,
		fmt.Sprintf(`CREATE TRIGGER instance_config_notify
			AFTER INSERT OR UPDATE OR DELETE ON instance_config
			FOR EACH ROW EXECUTE FUNCTION notify_config_change('%s')`, models.InstanceConfigNotifyChannel),
	)

	// doc_type_policies: named CHECKs (defense-in-depth; Go validates first) plus
	// its own notify trigger. DROP+ADD keeps each constraint idempotent per boot.
	policyConstraints := map[string]string{
		"chk_expiration_age_days_range":  "expiration_age_days IS NULL OR expiration_age_days >= 0",
		"chk_write_mode_enum":            "write_mode IS NULL OR write_mode IN ('replace','merge_sections','append_only')",
		"chk_slug_format_enum":           "slug_format IS NULL OR slug_format IN ('any','date','datetime','kebab')",
		"chk_subcategory_enum":           "subcategory IS NULL OR subcategory IN ('optional','required','forbidden')",
		"chk_default_search_needs_embed": "default_search IS NOT TRUE OR embed IS NOT FALSE",
		"chk_rules_is_object":            "jsonb_typeof(rules) = 'object'",
	}
	for name, expr := range policyConstraints {
		schemaDDL = append(schemaDDL,
			fmt.Sprintf(`ALTER TABLE doc_type_policies DROP CONSTRAINT IF EXISTS %s`, name),
			fmt.Sprintf(`ALTER TABLE doc_type_policies ADD CONSTRAINT %s CHECK (%s)`, name, expr),
		)
	}
	schemaDDL = append(schemaDDL,
		`DROP TRIGGER IF EXISTS doc_type_policies_notify ON doc_type_policies`,
		fmt.Sprintf(`CREATE TRIGGER doc_type_policies_notify
			AFTER INSERT OR UPDATE OR DELETE ON doc_type_policies
			FOR EACH ROW EXECUTE FUNCTION notify_config_change('%s')`, models.DocTypePoliciesNotifyChannel),
	)

	// import_jobs: wake idle workers when a job is queued (insert or requeue).
	schemaDDL = append(schemaDDL,
		`DROP TRIGGER IF EXISTS import_jobs_notify ON import_jobs`,
		fmt.Sprintf(`CREATE TRIGGER import_jobs_notify
			AFTER INSERT OR UPDATE OF status ON import_jobs
			FOR EACH ROW WHEN (NEW.status = 'queued')
			EXECUTE FUNCTION notify_config_change('%s')`, models.ImportJobsNotifyChannel),
	)

	for _, m := range schemaDDL {
		if err := tx.Exec(m).Error; err != nil {
			return fmt.Errorf("schema ddl: %w", err)
		}
	}

	// Apply operator-chosen DB defaults for the three tenant toggles. Values are
	// pre-validated by config.ParseTenantDefaults, so interpolation is safe (DDL
	// rejects bind params).
	tenantDefaultMigrations := []string{
		fmt.Sprintf(`ALTER TABLE tenants ALTER COLUMN duplicate_guard SET DEFAULT %t`, td.DuplicateGuard),
		fmt.Sprintf(`ALTER TABLE tenants ALTER COLUMN cleanup_scan_enabled SET DEFAULT %t`, td.CleanupScanEnabled),
	}
	for _, m := range tenantDefaultMigrations {
		if err := tx.Exec(m).Error; err != nil {
			return fmt.Errorf("apply tenant column default: %w", err)
		}
	}

	// Seed doc_type_policies — full rows, idempotent (ON CONFLICT DO NOTHING) so an
	// admin's edited rows survive re-seeding. Empty rules normalize to '{}' (NOT NULL).
	policies := make([]models.DocTypePolicy, len(models.DefaultDocTypePolicies))
	copy(policies, models.DefaultDocTypePolicies)
	for i := range policies {
		if len(policies[i].Rules) == 0 {
			policies[i].Rules = datatypes.JSON([]byte("{}"))
		}
	}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&policies).Error; err != nil {
		return fmt.Errorf("seed doc_type_policies: %w", err)
	}

	// Perishable-retention: the policy seed is insert-only, so flip only rows still
	// at the OLD shipped default (operator edits survive), and drop the now-dead
	// retention_grace_days column.
	retentionMigrations := []string{
		`UPDATE doc_type_policies SET prunable = false WHERE doc_type = 'reference' AND prunable = true`,
		`UPDATE doc_type_policies SET prunable = true, expiration_age_days = 30 WHERE doc_type = 'journal' AND prunable IS NULL AND expiration_age_days IS NULL`,
		`UPDATE doc_type_policies SET prunable = true, expiration_age_days = 90 WHERE doc_type = 'handoff' AND prunable = false AND expiration_age_days IS NULL`,
		`ALTER TABLE instance_config DROP COLUMN IF EXISTS retention_grace_days`,
	}
	for _, m := range retentionMigrations {
		if err := tx.Exec(m).Error; err != nil {
			return fmt.Errorf("perishable-retention migration: %w", err)
		}
	}

	// Knowledge grace: reference (and the knowledge types inheriting it) get a 30-day
	// archive grace; prompt is pinned at 0 so operational prompts never archive. Only
	// NULL rows move, so operator customizations survive.
	knowledgeGraceMigrations := []string{
		`UPDATE doc_type_policies SET expiration_age_days = 30 WHERE doc_type = 'reference' AND expiration_age_days IS NULL`,
		`UPDATE doc_type_policies SET expiration_age_days = 0 WHERE doc_type = 'prompt' AND expiration_age_days IS NULL`,
	}
	for _, m := range knowledgeGraceMigrations {
		if err := tx.Exec(m).Error; err != nil {
			return fmt.Errorf("knowledge-grace migration: %w", err)
		}
	}

	// Move #15's doc-level review flag onto the section needs-verification flag,
	// then drop the doc columns. Guarded/idempotent: skips once the columns are gone.
	if err := tx.Exec(`
		DO $$
		BEGIN
			IF EXISTS (SELECT 1 FROM information_schema.columns
					   WHERE table_name = 'documents' AND column_name = 'review_pending_at') THEN
				UPDATE sections s
				SET flagged_at = d.review_pending_at, flag_reason = d.review_reason
				FROM documents d
				WHERE s.document_id = d.id AND d.review_pending_at IS NOT NULL;
				ALTER TABLE documents DROP COLUMN review_pending_at;
				ALTER TABLE documents DROP COLUMN review_reason;
			END IF;
		END $$`).Error; err != nil {
		return fmt.Errorf("migrate review flag to section: %w", err)
	}

	// Seed the singleton from env bootstrap defaults exactly once: fresh rows are
	// inserted seeded; a pre-existing row is upgraded to env (guarded by
	// globals_seeded so admin edits + the history toggle survive).
	if err := tx.Exec(
		`INSERT INTO instance_config
			(id, history_enabled, mmr_lambda, candidate_pool, fallback_threshold, snippet_chars,
			 history_retention_days, duplicate_guard_default, cleanup_scan_default,
			 duplicate_threshold, self_service_policy, signup_domains, admin_emails, cleanup_enabled,
			 cleanup_interval_hours, rate_limit_rps, rate_limit_burst, trusted_proxy_depth,
			 max_request_bytes, log_level, webhook_url, require_config_listener,
			 retention_sweep_enabled, metrics_retention_days, globals_seeded, updated_at)
		 VALUES (?, false, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, true, now())
		 ON CONFLICT (id) DO UPDATE SET
			mmr_lambda = EXCLUDED.mmr_lambda,
			candidate_pool = EXCLUDED.candidate_pool,
			fallback_threshold = EXCLUDED.fallback_threshold,
			snippet_chars = EXCLUDED.snippet_chars, history_retention_days = EXCLUDED.history_retention_days,
			duplicate_guard_default = EXCLUDED.duplicate_guard_default,
			cleanup_scan_default = EXCLUDED.cleanup_scan_default, duplicate_threshold = EXCLUDED.duplicate_threshold,
			self_service_policy = EXCLUDED.self_service_policy, signup_domains = EXCLUDED.signup_domains,
			admin_emails = EXCLUDED.admin_emails,
			cleanup_enabled = EXCLUDED.cleanup_enabled, cleanup_interval_hours = EXCLUDED.cleanup_interval_hours,
			rate_limit_rps = EXCLUDED.rate_limit_rps, rate_limit_burst = EXCLUDED.rate_limit_burst,
			trusted_proxy_depth = EXCLUDED.trusted_proxy_depth, max_request_bytes = EXCLUDED.max_request_bytes,
			log_level = EXCLUDED.log_level, webhook_url = EXCLUDED.webhook_url,
			require_config_listener = EXCLUDED.require_config_listener,
			retention_sweep_enabled = EXCLUDED.retention_sweep_enabled,
			metrics_retention_days = EXCLUDED.metrics_retention_days,
			globals_seeded = true, updated_at = now()
		 WHERE instance_config.globals_seeded = false`,
		models.InstanceConfigSingletonID,
		gc.MMRLambda, gc.CandidatePool, gc.FallbackThreshold, gc.SnippetChars, gc.HistoryRetentionDays,
		gc.DuplicateGuardDefault, gc.CleanupScanDefault, gc.DuplicateThreshold,
		gc.SelfServicePolicy, gc.SignupDomains, gc.AdminEmails, gc.CleanupEnabled,
		gc.CleanupIntervalHours, gc.RateLimitRPS, gc.RateLimitBurst, gc.TrustedProxyDepth,
		gc.MaxRequestBytes, gc.LogLevel, gc.WebhookURL, gc.RequireConfigListener,
		gc.RetentionSweepEnabled, gc.MetricsRetentionDays,
	).Error; err != nil {
		return fmt.Errorf("seed instance config: %w", err)
	}

	// Retire the calendar-staleness machinery: drop the age/mode columns (and their
	// dependent CHECKs). Idempotent — a re-run finds nothing to drop.
	stalenessRetireMigrations := []string{
		`ALTER TABLE doc_type_policies DROP COLUMN IF EXISTS verification_age_days`,
		`ALTER TABLE tenants DROP COLUMN IF EXISTS staleness_mode`,
		`ALTER TABLE instance_config DROP COLUMN IF EXISTS staleness_penalty`,
		`ALTER TABLE instance_config DROP COLUMN IF EXISTS staleness_default`,
	}
	for _, m := range stalenessRetireMigrations {
		if err := tx.Exec(m).Error; err != nil {
			return fmt.Errorf("retire calendar staleness: %w", err)
		}
	}

	// Personal tenants use the owner relation instead of admin (personal-owner-role).
	// Flip roles BEFORE authzseed.Backfill so it derives tenant#owner (not #admin)
	// tuples for personal tenants. Shared tenants and all system#admin tuples/roles
	// are left untouched. Idempotent + re-runnable (a second boot finds no admin
	// rows on personal tenants).
	if err := tx.Exec(
		`UPDATE tenant_users SET role = ? WHERE role = ? AND tenant_id IN (SELECT id FROM tenants WHERE type = ?)`,
		models.TenantUserRoleOwner, models.TenantUserRoleAdmin, models.TenantTypePersonal,
	).Error; err != nil {
		return fmt.Errorf("personal-owner backfill (roles): %w", err)
	}

	// Backfill authz relation tuples from existing domain rows. Same transaction,
	// idempotent, safe on every migrate. Pass 1: tuples populated but not yet
	// driving any authorization decision.
	if err := authzseed.Backfill(context.Background(), authz.NewPostgresStore(tx), tx); err != nil {
		return fmt.Errorf("authz backfill: %w", err)
	}

	// After Backfill seeds the tenant#owner tuples, drop any stale tenant#admin
	// tuples left on personal tenants by a pre-owner-role deploy, so the end state
	// is owner-only. Scoped to object_type='tenant' + relation='admin' on personal
	// tenants; never touches object_type='system', so the founding operator retains
	// system#admin. Idempotent (a re-run finds nothing to delete).
	if err := tx.Exec(
		`DELETE FROM relation_tuples WHERE object_type = ? AND relation = ? AND object_id IN (SELECT id::text FROM tenants WHERE type = ?)`,
		authz.TypeTenant, authz.RelAdmin, models.TenantTypePersonal,
	).Error; err != nil {
		return fmt.Errorf("personal-owner backfill (stale admin tuples): %w", err)
	}

	return nil
}

// guardEmbeddingIdentity enforces that a populated corpus's embedding (provider,
// model, dimension) never changes silently (audit #13/#16).
//   - Empty corpus or no metadata row: adopt the current identity and proceed.
//   - Populated + recorded: refuse a differing provider OR model even at the same
//     dimension — cosine similarity, dedup, and retention are only comparable
//     within one embedding space. Dimension is validated earlier in Migrate.
func guardEmbeddingIdentity(tx *gorm.DB, provider, model string, dimensions int, corpusPopulated bool) error {
	var meta models.EmbeddingMetadata
	err := tx.Where("id = ?", models.EmbeddingMetadataSingletonID).First(&meta).Error
	metaMissing := errors.Is(err, gorm.ErrRecordNotFound)
	if err != nil && !metaMissing {
		return fmt.Errorf("read embedding metadata: %w", err)
	}

	if !corpusPopulated || metaMissing {
		rec := models.EmbeddingMetadata{
			ID:         models.EmbeddingMetadataSingletonID,
			Provider:   provider,
			Model:      model,
			Dimensions: dimensions,
			UpdatedAt:  time.Now(),
		}
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "id"}},
			DoUpdates: clause.AssignmentColumns([]string{"provider", "model", "dimensions", "updated_at"}),
		}).Create(&rec).Error; err != nil {
			return fmt.Errorf("record embedding metadata: %w", err)
		}
		return nil
	}

	if meta.Provider != provider || meta.Model != model {
		return fmt.Errorf(
			"embedding provider/model change refused: corpus was built with provider=%q model=%q (dim %d), config now requests provider=%q model=%q (dim %d) — similarity/dedup/retention would silently corrupt; restore the previous EMBEDDING_PROVIDER/model or re-embed all data",
			meta.Provider, meta.Model, meta.Dimensions, provider, model, dimensions,
		)
	}

	// Same provider+model: sync the recorded dimension (already validated upstream).
	if meta.Dimensions != dimensions {
		if err := tx.Model(&models.EmbeddingMetadata{}).
			Where("id = ?", models.EmbeddingMetadataSingletonID).
			Update("dimensions", dimensions).Error; err != nil {
			return fmt.Errorf("sync embedding metadata dimension: %w", err)
		}
	}
	return nil
}
