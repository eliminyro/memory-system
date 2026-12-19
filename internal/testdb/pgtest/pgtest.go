// Package pgtest opens integration-test databases cloned from a template that
// holds the fully migrated schema (fake embedder, 768 dimensions).
package pgtest

import (
	"testing"

	"gorm.io/gorm"

	"github.com/eliminyro/memory-system/internal/database"
	"github.com/eliminyro/memory-system/internal/testdb"
)

const template = "fake768"

func migrate(dsn string) error {
	db, err := database.Connect(dsn)
	if err != nil {
		return err
	}
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	defer func() { _ = sqlDB.Close() }()
	return database.Migrate(db, "fake", "fake", 768, database.TenantColumnDefaults{}, database.BaselineGlobalConfigDefaults())
}

// DSN is the URL of this process's migrated database.
func DSN(t testing.TB) string {
	t.Helper()
	return testdb.DSN(t, template, migrate)
}

// Open returns a pool on this process's migrated database, closed with the test.
func Open(t testing.TB) *gorm.DB {
	t.Helper()
	db, err := database.Connect(DSN(t))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return db
}
