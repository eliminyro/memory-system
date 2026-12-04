package repository

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// TestGetByPath_RanksHomeTenantFirst: the generated query must order by the
// home-tenant rank before id; gorm drops a gorm.Expr passed to Order, and First
// would override the ORDER BY with the primary key.
func TestGetByPath_RanksHomeTenantFirst(t *testing.T) {
	db, err := gorm.Open(postgres.New(postgres.Config{DSN: "host=127.0.0.1 dbname=x"}),
		&gorm.Config{DryRun: true, DisableAutomaticPing: true})
	if err != nil {
		t.Fatal(err)
	}
	var sqls []string
	if err := db.Callback().Query().After("gorm:query").Register("capture", func(tx *gorm.DB) {
		sqls = append(sqls, tx.Statement.SQL.String())
	}); err != nil {
		t.Fatal(err)
	}

	home := uuid.New()
	_, _ = NewDocumentRepository(db).GetByPath(context.Background(), []uuid.UUID{home}, home, "learnings", nil, "s")
	if len(sqls) == 0 {
		t.Fatal("no query captured")
	}
	q := sqls[0]
	rank := strings.Index(q, "ORDER BY CASE WHEN tenant_id = ")
	id := strings.Index(q, "ELSE 2 END, id")
	if rank < 0 || id < rank {
		t.Fatalf("home-tenant rank missing from ORDER BY: %s", q)
	}
	if strings.Count(q, "ORDER BY") != 1 {
		t.Fatalf("expected a single ORDER BY: %s", q)
	}
}
