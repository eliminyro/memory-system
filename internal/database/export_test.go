package database

import "gorm.io/gorm"

// ProbeCorpusDim exposes probeCorpusDim to the integration tests.
func ProbeCorpusDim(tx *gorm.DB) (int, error) { return probeCorpusDim(tx) }
