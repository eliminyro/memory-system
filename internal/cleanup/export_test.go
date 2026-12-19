package cleanup

import (
	"context"

	"github.com/google/uuid"
)

// SetScanOne replaces the per-tenant scan so tests can inject a failure.
func SetScanOne(s *Scanner, f func(ctx context.Context, tenantID uuid.UUID, stats *ScanStats) error) {
	s.scanOne = f
}
