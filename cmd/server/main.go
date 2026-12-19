package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/eliminyro/authlet/pkg/idp"
	"gorm.io/gorm"

	"github.com/eliminyro/memory-system/internal/auth"
	"github.com/eliminyro/memory-system/internal/authletas"
	"github.com/eliminyro/memory-system/internal/authletstore"
	"github.com/eliminyro/memory-system/internal/authz"
	"github.com/eliminyro/memory-system/internal/authzseed"
	"github.com/eliminyro/memory-system/internal/cleanup"
	"github.com/eliminyro/memory-system/internal/config"
	"github.com/eliminyro/memory-system/internal/database"
	"github.com/eliminyro/memory-system/internal/globalconfig"
	"github.com/eliminyro/memory-system/internal/mcp"
	"github.com/eliminyro/memory-system/internal/models"
	"github.com/eliminyro/memory-system/internal/panicguard"
	"github.com/eliminyro/memory-system/internal/pgnotify"
	"github.com/eliminyro/memory-system/internal/repository"
	"github.com/eliminyro/memory-system/internal/server"
	"github.com/eliminyro/memory-system/internal/service"
	"github.com/eliminyro/memory-system/internal/staleness"
)

// selfCheckBootstrapAdmins verifies every configured bootstrap admin with a
// tenant_users row passes an admin Check after seeding. A resolvable admin that
// fails means broken authz wiring / an admin lockout — fatal (error). Emails with
// no row are skipped (warn); an empty allowlist warns and returns nil.
func selfCheckBootstrapAdmins(ctx context.Context, engine *authz.Engine, db *gorm.DB, emails []string, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.Default()
	}
	configured := 0
	for _, email := range emails {
		email = strings.ToLower(strings.TrimSpace(email))
		if email == "" {
			continue
		}
		configured++
		found, err := authzseed.FindUserByEmail(ctx, db, email)
		if errors.Is(err, authzseed.ErrAmbiguousEmail) {
			logger.Error("admin self-check: several users match this email, skipping", "email", email)
			continue
		}
		if err != nil {
			return fmt.Errorf("self-check: lookup admin %q: %w", email, err)
		}
		if found == nil {
			logger.Warn("admin self-check: no tenant_user row yet, skipping", "email", email)
			continue
		}
		tu := *found
		ok, err := engine.Check(ctx, authz.TypeSystem, authz.SystemObjectID, authz.RelAdmin, authz.TypeUser, tu.ID.String())
		if err != nil {
			return fmt.Errorf("self-check: admin Check for %q errored: %w", email, err)
		}
		if !ok {
			return fmt.Errorf("self-check: configured admin %q (subject %s) does not hold system:%s#%s after bootstrap",
				email, tu.ID, authz.SystemObjectID, authz.RelAdmin)
		}
		logger.Info("admin self-check passed", "email", email, "subject_id", tu.ID.String())
	}
	if configured == 0 {
		logger.Warn("no bootstrap admins configured (ADMIN_ALLOWED_EMAILS empty); admin tools will be unavailable until an admin tuple is seeded")
	}
	return nil
}

// resetBootstrapper is the subset of *service.MemoryService that
// maybeResetBootstrap needs, narrowed so the boot-time decision is
// unit-testable without a database.
type resetBootstrapper interface {
	ResetBootstrap(ctx context.Context) error
}

// maybeResetBootstrap implements the break-glass reset (task 6.1, design D5):
// a boot-time-only signal, never a route. When reset (cfg.MemoryReset /
// MEMORY_RESET) is set, it calls ResetBootstrap to clear the admin-key set +
// system#admin tuple(s) so bootstrap re-arms; all tenants, documents, and
// memories are preserved (ResetBootstrap only touches keys/tuples — see
// internal/service/memory.go). No HTTP handler reads cfg.MemoryReset, so this
// call is the only trigger path — it cannot be invoked over the network.
func maybeResetBootstrap(ctx context.Context, reset bool, svc resetBootstrapper, logger *slog.Logger) error {
	if !reset {
		return nil
	}
	if err := svc.ResetBootstrap(ctx); err != nil {
		return fmt.Errorf("reset bootstrap: %w", err)
	}
	logger.Warn("MEMORY_RESET set: cleared admin set, bootstrap re-armed")
	return nil
}

// generateBootstrapToken returns a hex-encoded 32-byte random token from
// crypto/rand for the first-run HTTP bootstrap gate. Held only in memory and
// regenerated every boot (design D1); never persisted.
func generateBootstrapToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate bootstrap token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// armBootstrapToken is the boot-time decision seam (design D1), kept pure and
// DB-free — the caller performs the HasAnyAdmin lookup and passes the result in.
// On an un-bootstrapped instance (hasAdmin == false) it generates a token, logs
// it at WARN so it is unmissable in `docker logs`, and returns it for
// MemoryService.BootstrapToken. When an admin already exists it generates and
// logs nothing and returns "", leaving the HTTP bootstrap path failing closed.
func armBootstrapToken(hasAdmin bool, logger *slog.Logger) (string, error) {
	if hasAdmin {
		return "", nil
	}
	token, err := generateBootstrapToken()
	if err != nil {
		return "", err
	}
	logger.Warn("instance not bootstrapped: POST this one-time token to /bootstrap to provision the first admin; regenerated every boot, never persisted",
		"bootstrap_token", token)
	return token, nil
}

// globalConfigSeed maps env-derived config into the instance_config bootstrap
// seed applied at migrate time (a stored value then wins).
func globalConfigSeed(cfg *config.Config) database.GlobalConfigDefaults {
	return database.GlobalConfigDefaults{
		MMRLambda:             cfg.MMRLambda,
		CandidatePool:         cfg.CandidatePool,
		FallbackThreshold:     cfg.FallbackThreshold,
		SnippetChars:          cfg.SnippetChars,
		HistoryRetentionDays:  cfg.HistoryRetentionDays,
		DuplicateGuardDefault: cfg.TenantDefaults.DuplicateGuard,
		CleanupScanDefault:    cfg.TenantDefaults.CleanupScanEnabled,
		DuplicateThreshold:    0.85, // global default (design)
		SelfServicePolicy:     cfg.SelfServicePolicy,
		SignupDomains:         cfg.SignupAllowedDomainsSpec,
		AdminEmails:           cfg.AdminAllowedEmails,
		CleanupEnabled:        cfg.CleanupEnabled,
		CleanupIntervalHours:  cfg.CleanupIntervalHours,
		RetentionSweepEnabled: cfg.RetentionSweepEnabled,
		MetricsRetentionDays:  cfg.MetricsRetentionDays,
		RateLimitRPS:          cfg.RateLimitRPS,
		RateLimitBurst:        cfg.RateLimitBurst,
		TrustedProxyDepth:     cfg.RateLimitTrustedProxyDepth,
		MaxRequestBytes:       cfg.MaxRequestBytes,
		LogLevel:              cfg.LogLevel,
		WebhookURL:            "",
		RequireConfigListener: cfg.RequireConfigListener,
	}
}

// applyLogLevel parses a validated slog level name and applies it to lv, so a
// log_level PATCH retunes the shared handler live (a bad value is validated out
// upstream; UnmarshalText leaves lv unchanged on error).
func applyLogLevel(lv *slog.LevelVar, name string) {
	var l slog.Level
	if err := l.UnmarshalText([]byte(name)); err == nil {
		lv.Set(l)
	}
}

func main() {
	// --opts overrides MEMORY_DEFAULT_OPTS. Format:
	//   --opts duplicate_guard=false,cleanup_scan_enabled=false
	optsFlag := flag.String("opts", "", "tenant-toggle defaults (key=value,...): duplicate_guard, cleanup_scan_enabled")
	flag.Parse()

	cfg, err := config.Load()
	if err != nil {
		slog.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	// CLI flag wins over env var.
	if *optsFlag != "" {
		td, err := config.ParseTenantDefaults(*optsFlag)
		if err != nil {
			slog.Error("invalid --opts", "error", err)
			os.Exit(1)
		}
		cfg.TenantDefaults = td
	}

	// Shared LevelVar so a log_level config PATCH can retune the running handler.
	logLevel := new(slog.LevelVar)
	applyLogLevel(logLevel, cfg.LogLevel)
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: logLevel})))

	db, err := database.Connect(cfg.DatabaseURL)
	if err != nil {
		slog.Error("failed to connect to database", "error", err)
		os.Exit(1)
	}

	if err := database.Migrate(db, cfg.EmbeddingProvider, cfg.EmbeddingModel(), cfg.EmbeddingDimensions, database.TenantColumnDefaults{
		DuplicateGuard:     cfg.TenantDefaults.DuplicateGuard,
		CleanupScanEnabled: cfg.TenantDefaults.CleanupScanEnabled,
	}, globalConfigSeed(cfg)); err != nil {
		slog.Error("failed to run migrations", "error", err)
		os.Exit(1)
	}

	// Repositories
	docRepo := repository.NewDocumentRepository(db)
	sectionRepo := repository.NewSectionRepository(db)
	tenantRepo := repository.NewTenantRepository(db)
	keyRepo := repository.NewAPIKeyRepository(db)
	lintRepo := repository.NewLintRepository(db)
	overrideRepo := repository.NewOverrideLogRepository(db)
	cleanupRepo := repository.NewCleanupQueueRepository(db)
	instanceConfigRepo := repository.NewInstanceConfigRepository(db)
	mutationHistoryRepo := repository.NewMutationHistoryRepository(db)
	importJobRepo := repository.NewImportJobRepository(db)
	edgeRepo := repository.NewEdgeRepository(db)
	retentionRepo := repository.NewRetentionRepository(db)
	metricEventRepo := repository.NewMetricEventRepository(db)

	// rootCtx is cancelled on SIGINT/SIGTERM and only starts the shutdown. Background
	// work runs on bgCtx and the listener on its own context, so each stops in the
	// order main's shutdown steps set, after HTTP has drained.
	rootCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	bgCtx, bgCancel := context.WithCancel(context.WithoutCancel(rootCtx))
	defer bgCancel()
	var bgWG sync.WaitGroup

	// Global runtime config + doc-type policy store: atomic snapshots loaded at
	// boot and recomputed on write. Shared by the service + server layers.
	globalCfg := globalconfig.New(instanceConfigRepo)
	// Subscribe before the boot Load so a change landing during startup is not missed.
	scannerChanged, deadKeyChanged, logLevelChanged := globalCfg.Subscribe(), globalCfg.Subscribe(), globalCfg.Subscribe()
	policyStore := staleness.NewPolicyStore(db)

	// Read-only metrics aggregator behind GET /api/admin/metrics: event-log
	// counters + live flagged/soon/archived gauges (policyStore supplies the grace).
	metricsSvc := service.NewMetricsService(metricEventRepo, sectionRepo, policyStore)

	// Embedding provider
	embedder, err := service.NewEmbeddingProvider(cfg.EmbeddingProvider, cfg.EmbeddingCfg())
	if err != nil {
		slog.Error("failed to create embedding provider", "error", err)
		os.Exit(1)
	}
	slog.Info("embedding provider active", "provider", cfg.EmbeddingProvider, "model", cfg.EmbeddingModel(), "dimensions", cfg.EmbeddingDimensions)

	// Authorization: relation-tuple store + Check engine — the single gate for
	// admin split, tenant_id override, and cross-tenant/common-pool access.
	authzStore := authz.NewPostgresStore(db)
	authzEngine := authz.NewEngine(authzStore)

	// Services
	memorySvc := service.NewMemoryService(db, docRepo, sectionRepo, embedder, tenantRepo, keyRepo, lintRepo, policyStore, overrideRepo, cleanupRepo, instanceConfigRepo, mutationHistoryRepo, authzStore, service.WithMMRLambda(cfg.MMRLambda), service.WithSnippetChars(cfg.SnippetChars), service.WithCandidatePool(cfg.CandidatePool), service.WithFallbackThreshold(cfg.FallbackThreshold), service.WithEdgeRepository(edgeRepo), service.WithGlobalConfig(globalCfg), service.WithMetricEventRepository(metricEventRepo))
	// Admin-email seeding (design D4) is only meaningful when OAuth logins resolve.
	memorySvc.OAuthConfigured = cfg.AuthletEnabled()
	// Toggle defaults stamped onto every tenant created through the service.
	memorySvc.TenantDefaults = cfg.TenantDefaults
	// Global default self-service policy; per-tenant overrides resolve against it.
	memorySvc.SelfServicePolicyDefault = cfg.SelfServicePolicy

	// Async document-import worker (design D7): wakes on NOTIFY when a job is queued,
	// with a long fallback poll, and honours IMPORT_WORKER_CONCURRENCY.
	importWorker := service.NewImportWorker(
		importJobRepo, memorySvc.ImportDocuments,
		cfg.ImportWorkerConcurrency, 0, slog.Default(),
	)

	// Config-invalidation listener: LISTEN must be established (both channels
	// registered) BEFORE the initial loads below, so a change committed during
	// startup is never missed. A start failure is logged, not fatal.
	sqlDB, err := db.DB()
	if err != nil {
		slog.Error("failed to get sql.DB for config listener", "error", err)
		os.Exit(1)
	}
	configListener := pgnotify.New(sqlDB, slog.Default())
	configListener.Register(models.InstanceConfigNotifyChannel, globalCfg.Load)
	configListener.Register(models.DocTypePoliciesNotifyChannel, policyStore.Recompute)
	// A reconnect reloads every channel, so a job queued while disconnected still wakes a worker.
	configListener.Register(models.ImportJobsNotifyChannel, func(context.Context) error {
		importWorker.Wake()
		return nil
	})
	if err := configListener.Start(context.WithoutCancel(rootCtx)); err != nil {
		slog.Warn("config invalidation listener failed to start; replica may serve stale config until it reconnects", "error", err)
	}

	if err := globalCfg.Load(context.Background()); err != nil {
		slog.Error("failed to load global config", "error", err)
		os.Exit(1)
	}
	// A stored log_level wins over the env bootstrap value used above.
	applyLogLevel(logLevel, globalCfg.LogLevel())

	// A bad policy row is fatal — fail fast, naming the doc_type and field.
	if err := policyStore.Load(context.Background()); err != nil {
		slog.Error("failed to load doc_type policies", "error", err)
		os.Exit(1)
	}

	// Admin email allowlist — bootstrap-only: read from DB global config (env-seeded,
	// admin-editable, applied at restart) to seed system:memory#admin tuples at
	// startup; never consulted per request (all decisions go through tuple Check).
	var allowedEmails []string
	if spec := globalCfg.AdminEmails(); spec != "" {
		allowedEmails = strings.Split(spec, ",")
	}
	for i := range allowedEmails {
		allowedEmails[i] = strings.TrimSpace(allowedEmails[i])
	}

	// Break-glass reset (task 6.1): runs BEFORE admin seeding and the bootstrap-token
	// check. It clears the admin set, so seeding first would re-create the admins it
	// is meant to remove, and HasAnyAdmin would read the pre-reset state. A reset
	// boot seeds no admin emails (adminSeedEmails), leaving bootstrap armed.
	if err := maybeResetBootstrap(rootCtx, cfg.MemoryReset, memorySvc, slog.Default()); err != nil {
		slog.Error("MEMORY_RESET: reset failed; refusing to start", "error", err)
		os.Exit(1)
	}
	allowedEmails = adminSeedEmails(cfg.MemoryReset, allowedEmails)

	// Bootstrap the admin allowlist into system:memory#admin tuples. Startup-only,
	// idempotent, skips emails with no tenant_user row.
	if err := authzseed.BootstrapAdmins(context.Background(), authzStore, db, allowedEmails, slog.Default(), authzseed.WithOAuthConfigured(cfg.AuthletEnabled())); err != nil {
		slog.Error("failed to bootstrap admin tuples", "error", err)
		os.Exit(1)
	}

	// Startup self-check (task 6.3): a seeded admin that fails an admin Check means
	// broken authz wiring / a lockout — refuse to serve. See selfCheckBootstrapAdmins.
	if !cfg.MemoryReset {
		if err := selfCheckBootstrapAdmins(context.Background(), authzEngine, db, allowedEmails, slog.Default()); err != nil {
			slog.Error("admin authorization self-check failed; refusing to serve", "error", err)
			os.Exit(1)
		}
	}

	// First-run provisioning (design D1): on an un-bootstrapped instance generate a
	// one-time bootstrap token and log it at WARN; when an admin already exists,
	// generate/log nothing and leave BootstrapToken empty so the HTTP path fails closed.
	hasAdmin, err := memorySvc.HasAnyAdmin(context.Background())
	if err != nil {
		slog.Error("failed to check bootstrap state", "error", err)
		os.Exit(1)
	}
	bootstrapToken, err := armBootstrapToken(hasAdmin, slog.Default())
	if err != nil {
		slog.Error("failed to arm bootstrap token", "error", err)
		os.Exit(1)
	}
	memorySvc.BootstrapToken = bootstrapToken

	// Cleanup pipeline — near-duplicate scan + webhook summary. The scanner reads
	// cleanup_enabled / interval / retention live from the accessor each cycle.
	cleanupNotifier := cleanup.NewNotifier(globalCfg)
	cleanupScanner := cleanup.NewScanner(
		lintRepo, tenantRepo, cleanupRepo, mutationHistoryRepo, retentionRepo, metricEventRepo, policyStore,
		globalCfg, cleanupNotifier, slog.Default(),
	)
	cleanupScanner.SetConfigChanged(scannerChanged)
	cleanupScanner.Start(bgCtx)

	// Dead-key sweep — hard-deletes API keys dead (revoked/expired) longer than
	// deadKeyTTLDays so retired keys stop cluttering listings. It follows the live
	// cleanup interval and sweeps once at startup.
	const deadKeyTTLDays = 7
	deadKeyTTL := time.Duration(deadKeyTTLDays) * 24 * time.Hour
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		deadKeySweepLoop(bgCtx, slog.Default(),
			func(ctx context.Context) (int64, error) { return memorySvc.PurgeDeadKeys(ctx, deadKeyTTL) },
			hoursInterval(globalCfg.CleanupIntervalHours), deadKeyChanged)
	}()

	// Every replica applies a log_level change, not only the one that served the PATCH.
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		for {
			select {
			case <-bgCtx.Done():
				return
			case <-logLevelChanged:
				applyLogLevel(logLevel, globalCfg.LogLevel())
			}
		}
	}()

	importWorker.Start(bgCtx)

	// MCP server — admin split resolves through the same Check engine.
	mcpServer := mcp.NewServer(memorySvc, authzEngine)

	// Auth
	keyValidator := auth.NewAPIKeyValidator(db)

	// authlet OAuth 2.1 / OIDC AS. Both Google envs set = opt-in: any Setup error
	// is fatal (silent downgrade masked deploy bugs). Unset = /mcp is API-key-only,
	// Setup skipped.
	var authletWiring *authletas.Wiring
	var authletDone <-chan struct{}
	if cfg.AuthletEnabled() {
		authletStore := authletstore.New(db)

		// Idempotently register the public PKCE OAuth client the /ui SPA
		// authenticates as, so no operator hand-inserts an oauth_clients row.
		// Safe here: database.Migrate (above) created the authlet tables. Logs
		// at INFO when it creates or updates the client (no secret — public).
		if err := authletstore.SeedUIClient(rootCtx, authletStore, cfg.UIClientID, cfg.PublicBaseURL, slog.Default()); err != nil {
			slog.Error("failed to seed UI OAuth client", "error", err)
			os.Exit(1)
		}

		authletWiring, err = authletas.Setup(
			rootCtx,
			db,
			authletStore,
			cfg.GoogleClientID,
			cfg.GoogleClientSecret,
			cfg.PublicBaseURL,
			slog.Default(),
		)
		if err != nil {
			slog.Error("authlet setup failed", "error", err)
			os.Exit(1)
		}
		// Self-serve signup: on a verified-email login with no tenant_users row,
		// auto-provision a personal tenant, gated by SIGNUP_ALLOWED_DOMAINS. The
		// service owns the gate + creation (leaf authletas can't reach it); we
		// translate its not-allowed sentinel into the authletas one so the
		// resolver maps it to a 403. hd is best-effort from Raw (idp.Claims has
		// no typed field); empty ⇒ email-domain match only.
		authletWiring.Resolver.Provision = func(ctx context.Context, c idp.Claims) (string, error) {
			hd, _ := c.Raw["hd"].(string)
			tid, provErr := memorySvc.ProvisionPersonalTenant(ctx, c.Email, c.Name, hd, config.ParseAllowedDomains(globalCfg.SignupDomains()), c.Issuer, c.Subject)
			if errors.Is(provErr, service.ErrSignupNotAllowed) {
				return "", authletas.ErrProvisionNotAllowed
			}
			return tid, provErr
		}
		// Loud operator safety net: an empty allow-list means ANY verified
		// identity can self-provision. A garbled restrictive value also
		// normalizes to empty, so warn rather than fail closed here.
		if len(cfg.SignupAllowedDomains) == 0 {
			slog.Warn("self-serve signup is PUBLIC: any verified OAuth identity can provision a tenant — set SIGNUP_ALLOWED_DOMAINS to restrict",
				"event", "signup.public")
		}
		// AS cleanup goroutine: expires codes/tokens/DCR clients, rotates signing
		// keys. The channel closes after bgCtx is cancelled; shutdown waits on it.
		authletDone = authletWiring.RunCleanup(bgCtx)
	}

	handler := server.NewHandler(server.Deps{
		DB:            db,
		MCPServer:     mcpServer,
		KeyValidator:  keyValidator,
		AuthletWiring: authletWiring,
		Memory:        memorySvc,
		UIClientID:    cfg.UIClientID,
		PublicBaseURL: cfg.PublicBaseURL,

		ImportJobs:           importJobRepo,
		ImportMaxUploadBytes: cfg.ImportMaxUploadBytes,

		InstanceConfig: instanceConfigRepo,
		GlobalConfig:   globalCfg,
		ConfigListener: configListener,
		SetLogLevel:    func(name string) { applyLogLevel(logLevel, name) },
		Metrics:        metricsSvc,
	})

	srv := &http.Server{
		Addr:         cfg.ServerAddr,
		Handler:      handler,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 60 * time.Second,
	}

	serveErr := make(chan error, 1)
	go func() {
		defer panicguard.Recover(slog.Default(), "http server goroutine")
		slog.Info("memory-mcp listening", "addr", cfg.ServerAddr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()

	failed := false
	select {
	case <-rootCtx.Done():
		slog.Info("shutting down...")
	case err := <-serveErr:
		failed = true
		slog.Error("server error; shutting down", "error", err)
	}

	// Ordered shutdown under one deadline: stop taking requests, then stop the
	// background workers and drain what they hold, then the config listener, and
	// close the database pool last.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	runShutdown(shutdownCtx, slog.Default(), []shutdownStep{
		{"http server", capped(10*time.Second, srv.Shutdown)},
		{"background workers", func(ctx context.Context) error {
			bgCancel()
			waiters := []func(context.Context) error{cleanupScanner.Wait, func(ctx context.Context) error {
				done := make(chan struct{})
				go func() { bgWG.Wait(); close(done) }()
				return waitChan(done)(ctx)
			}}
			if authletDone != nil {
				waiters = append(waiters, waitChan(authletDone))
			}
			return waitAll(ctx, waiters...)
		}},
		// The pool must outlive the worker's requeue write, so wait on it with its own
		// budget even if the overall deadline has passed.
		{"import worker", ownBudget(10*time.Second, importWorker.Wait)},
		{"memory service queue", memorySvc.Shutdown},
		{"config listener", func(context.Context) error { configListener.Stop(); return nil }},
		{"database", func(context.Context) error { return sqlDB.Close() }},
	})
	if failed {
		os.Exit(1)
	}
}
