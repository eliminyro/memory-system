// Package cleanup runs the server-side near-duplicate scanner and its webhook
// notifier: on the configured interval, walk every tenant, upsert pending entries.
// Merging happens client-side in a scheduled agent — this package calls no LLMs.
package cleanup

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/eliminyro/memory-system/internal/models"
	"github.com/eliminyro/memory-system/internal/panicguard"
	"github.com/eliminyro/memory-system/internal/periodic"
	"github.com/eliminyro/memory-system/internal/repository"
)

// ScanStats summarises one sweep across all tenants.
type ScanStats struct {
	TenantsScanned int
	PairsFound     int
	PairsInserted  int
	PairsSkipped   int // already enqueued
	Errors         int
	HistoryPruned  int
	MetricsPruned  int // metric_events rows past metrics_retention_days
	DocsEvicted    int // retention-sweep hard deletes
	DocsArchived   int // archive-on-grace: non-prunable docs archived, content kept
}

// GlobalConfig is the live global-config slice the cleanup pipeline reads each
// cycle; *globalconfig.Accessor satisfies it.
type GlobalConfig interface {
	CleanupEnabled() bool
	CleanupIntervalHours() int
	HistoryRetentionDays() int
	RetentionSweepEnabled() bool
	MetricsRetentionDays() int
	WebhookURL() string
}

// PolicySource supplies the doc_types the scanner skips (cleanup_scan=false) and
// the full effective set for retention windows; *staleness.PolicyStore satisfies it.
type PolicySource interface {
	DocTypesWhere(func(models.EffectivePolicy) bool) []string
	All() map[string]models.EffectivePolicy
}

// firstScanDelay is how long after Start the first sweep runs.
const firstScanDelay = 5 * time.Minute

// Scanner runs the near-duplicate scan and keeps cleanup_queue populated.
type Scanner struct {
	lint      *repository.LintRepository
	tenants   *repository.TenantRepository
	queue     *repository.CleanupQueueRepository
	history   *repository.MutationHistoryRepository
	retention *repository.RetentionRepository
	metrics   *repository.MetricEventRepository
	policies  PolicySource
	gc        GlobalConfig
	notifier  *Notifier
	logger    *slog.Logger

	// runMu serialises RunOnce so an overlapping ticker fire can't cause
	// concurrent upserts (which, absent a partial unique index, duplicate rows).
	runMu sync.Mutex

	wg      sync.WaitGroup
	changed <-chan struct{}

	// scanOne scans one tenant; a field so tests can inject a failing tenant.
	scanOne func(ctx context.Context, tenantID uuid.UUID, stats *ScanStats) error
}

// SetConfigChanged makes the loop re-read the interval when ch signals, so a
// changed cleanup_interval_hours applies at once. Call before Start.
func (s *Scanner) SetConfigChanged(ch <-chan struct{}) { s.changed = ch }

// Wait blocks until the scan loop has exited (after ctx cancel) or ctx expires.
func (s *Scanner) Wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// NewScanner constructs the scanner. gc supplies the live windows, interval, and
// enabled flags; a nil notifier means silent scans.
func NewScanner(
	lint *repository.LintRepository,
	tenants *repository.TenantRepository,
	queue *repository.CleanupQueueRepository,
	history *repository.MutationHistoryRepository,
	retention *repository.RetentionRepository,
	metrics *repository.MetricEventRepository,
	policies PolicySource,
	gc GlobalConfig,
	notifier *Notifier,
	logger *slog.Logger,
) *Scanner {
	s := &Scanner{
		lint:      lint,
		tenants:   tenants,
		queue:     queue,
		history:   history,
		retention: retention,
		metrics:   metrics,
		policies:  policies,
		gc:        gc,
		notifier:  notifier,
		logger:    logger,
	}
	s.scanOne = s.scanTenant
	return s
}

// scanExcluded returns the doc_types the scanner skips (cleanup_scan=false).
func (s *Scanner) scanExcluded() []string {
	if s.policies == nil {
		return nil
	}
	return s.policies.DocTypesWhere(func(p models.EffectivePolicy) bool { return !p.CleanupScan })
}

// RunOnce performs a single sweep. Returns stats even on partial failure;
// per-tenant errors are counted, not fatal.
func (s *Scanner) RunOnce(ctx context.Context) (ScanStats, error) {
	s.runMu.Lock()
	defer s.runMu.Unlock()

	stats := ScanStats{}

	allTenants, err := s.tenants.List(ctx)
	if err != nil {
		return stats, fmt.Errorf("list tenants: %w", err)
	}

	// Near-dup self-gates on cleanup_enabled so a retention-only cycle (prunes +
	// eviction) still runs without enqueuing dup pairs.
	if s.gc.CleanupEnabled() {
		for _, tenant := range allTenants {
			if tenant.CleanupScanEnabled {
				stats.TenantsScanned++
				if err := s.scanTenantSafe(ctx, tenant.ID, &stats); err != nil {
					s.logger.Warn("cleanup scan: tenant failed", "tenant_id", tenant.ID, "error", err)
					stats.Errors++
				}
			}
		}
	}

	// Destructive eviction is a separate deliberate opt-in from near-dup cleanup;
	// the same toggle gates archive-on-grace (one lifecycle switch).
	if s.gc.RetentionSweepEnabled() {
		s.retentionSweep(ctx, allTenants, &stats)
		s.archiveSweep(ctx, allTenants, &stats)
	}

	// Prune mutation_history past its live retention window (global, not per-tenant).
	if days := s.gc.HistoryRetentionDays(); s.history != nil && days > 0 {
		cutoff := time.Now().AddDate(0, 0, -days)
		if pruned, err := s.history.PruneOlderThan(ctx, cutoff); err != nil {
			s.logger.Warn("history prune failed", "error", err)
			stats.Errors++
		} else {
			stats.HistoryPruned += int(pruned)
		}
	}
	// Prune metric_events past metrics_retention_days, whenever the cycle runs.
	if days := s.gc.MetricsRetentionDays(); s.metrics != nil && days > 0 {
		cutoff := time.Now().AddDate(0, 0, -days)
		if pruned, err := s.metrics.PruneOlderThan(ctx, cutoff); err != nil {
			s.logger.Warn("metric_events prune failed", "error", err)
			stats.Errors++
		} else {
			stats.MetricsPruned += int(pruned)
		}
	}

	if s.notifier != nil {
		if err := s.notifier.SendScanSummary(ctx, stats); err != nil {
			s.logger.Warn("cleanup scan: notifier failed", "error", err)
		}
	}

	return stats, nil
}

// scanTenantSafe turns a panic in one tenant's scan into an error, so the
// cycle continues with the next tenant.
func (s *Scanner) scanTenantSafe(ctx context.Context, tenantID uuid.UUID, stats *ScanStats) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, debug.Stack())
		}
	}()
	return s.scanOne(ctx, tenantID, stats)
}

func (s *Scanner) scanTenant(ctx context.Context, tenantID uuid.UUID, stats *ScanStats) error {
	pairs, err := s.lint.FindNearDuplicatePairs(ctx, tenantID, models.ScanThreshold, s.scanExcluded())
	if err != nil {
		return err
	}
	entries := make([]*models.CleanupQueue, 0, len(pairs))
	for _, p := range pairs {
		entries = append(entries, &models.CleanupQueue{
			TenantID:   tenantID,
			DocAID:     p.DocAID,
			DocBID:     p.DocBID,
			Similarity: p.Similarity,
		})
	}
	stats.PairsFound += len(entries)
	inserted, failed, err := s.queue.UpsertBatch(ctx, entries)
	stats.PairsInserted += inserted
	stats.PairsSkipped += len(entries) - inserted
	if err != nil {
		s.logger.Warn("cleanup scan: upsert failed", "tenant_id", tenantID, "pairs_failed", failed, "error", err)
		stats.Errors++
	}
	return nil
}

// retentionSweep evicts expired, unpinned docs for every non-bootstrap tenant,
// using each doc_type's expiration_age_days window.
func (s *Scanner) retentionSweep(ctx context.Context, tenants []models.Tenant, stats *ScanStats) {
	if s.retention == nil || s.policies == nil {
		return
	}
	cutoffs := repository.BuildRetentionCutoffs(s.policies.All())
	if len(cutoffs) == 0 {
		return
	}
	for _, tenant := range tenants {
		if tenant.ID == models.BootstrapTenantID {
			continue
		}
		deleted, err := s.retention.DeleteExpiredCold(ctx, tenant.ID, cutoffs)
		if err != nil {
			s.logger.Warn("retention sweep: tenant failed", "tenant_id", tenant.ID, "error", err)
			stats.Errors++
		}
		stats.DocsEvicted += len(deleted)
		s.emitCleanupEvents(ctx, tenant, deleted)
	}
}

// archiveSweep archives non-prunable docs whose sections are all flagged past
// grace, for every non-bootstrap tenant, using each doc_type's expiration_age_days.
// The archived gauge surfaces the count, so no per-doc metric event is emitted.
func (s *Scanner) archiveSweep(ctx context.Context, tenants []models.Tenant, stats *ScanStats) {
	if s.retention == nil || s.policies == nil {
		return
	}
	cutoffs := repository.BuildArchiveCutoffs(s.policies.All())
	if len(cutoffs) == 0 {
		return
	}
	for _, tenant := range tenants {
		if tenant.ID == models.BootstrapTenantID {
			continue
		}
		archived, err := s.retention.ArchiveExpiredStale(ctx, tenant.ID, cutoffs)
		if err != nil {
			s.logger.Warn("archive sweep: tenant failed", "tenant_id", tenant.ID, "error", err)
			stats.Errors++
		}
		stats.DocsArchived += len(archived)
	}
}

// emitCleanupEvents appends one cleanup metric event per evicted doc in one batch, best-effort
// and only for a metrics-enabled tenant — an append error never affects the sweep.
func (s *Scanner) emitCleanupEvents(ctx context.Context, tenant models.Tenant, deleted []repository.RetentionDeletion) {
	if s.metrics == nil || !tenant.MetricsEnabled {
		return
	}
	evs := make([]*models.MetricEvent, 0, len(deleted))
	for _, d := range deleted {
		id := d.ID
		evs = append(evs, &models.MetricEvent{
			EventType: models.MetricEventCleanup,
			TenantID:  tenant.ID,
			DocID:     &id,
			DocType:   d.DocType,
		})
	}
	if err := s.metrics.AppendBatch(ctx, evs); err != nil {
		s.logger.Warn("retention sweep: cleanup metric append failed", "tenant_id", tenant.ID, "error", err)
	}
}

// Start launches the scan loop until ctx is cancelled. The interval is read live,
// and a config change resets the timer to the new interval. The first sweep fires now.
func (s *Scanner) Start(ctx context.Context) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		// Recover per sweep so one panicking scan logs + the loop continues,
		// rather than the whole goroutine (and the scan cadence) dying.
		tick := func() {
			defer panicguard.Recover(s.logger, "cleanup scan")
			if !s.gc.CleanupEnabled() && !s.gc.RetentionSweepEnabled() {
				return
			}
			s.runAndLog(ctx)
		}
		// The first sweep waits until server startup has settled: run at once it
		// competes with startup for database CPU and timed out on large tenants.
		select {
		case <-ctx.Done():
			return
		case <-time.After(firstScanDelay):
		}
		periodic.Run(ctx, s.interval, s.changed, tick)
	}()
}

func (s *Scanner) interval() time.Duration {
	d := time.Duration(s.gc.CleanupIntervalHours()) * time.Hour
	if d <= 0 {
		d = 24 * time.Hour
	}
	return d
}

func (s *Scanner) runAndLog(ctx context.Context) {
	stats, err := s.RunOnce(ctx)
	if err != nil {
		s.logger.Error("cleanup scan failed", "error", err)
		return
	}
	s.logger.Info("cleanup scan complete",
		"tenants", stats.TenantsScanned,
		"pairs_found", stats.PairsFound,
		"pairs_inserted", stats.PairsInserted,
		"pairs_skipped", stats.PairsSkipped,
		"errors", stats.Errors,
		"history_pruned", stats.HistoryPruned,
		"metrics_pruned", stats.MetricsPruned,
		"docs_evicted", stats.DocsEvicted,
		"docs_archived", stats.DocsArchived,
	)
}
