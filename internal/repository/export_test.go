package repository

// ArchiveOne exposes archiveOne so tests can run it against a candidate that went
// stale after selection.
var ArchiveOne = (*RetentionRepository).archiveOne
