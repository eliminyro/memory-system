// Package testdb gives each integration-test process its own Postgres database,
// cloned from a template that is migrated once per `go test` run.
package testdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver
)

const (
	// lockClass is the first key of the advisory lock that serializes template
	// builds, clones and sweeps across the package processes of one run.
	lockClass = 0x6d656d74
	// templateTTL bounds template reuse so a recycled parent pid never serves an
	// old schema; staleAfter is when the sweep drops leftovers of dead runs.
	templateTTL = 20 * time.Minute
	staleAfter  = 2 * time.Hour
)

type clone struct {
	dsn string
	err error
}

var (
	mu     sync.Mutex
	clones = map[string]clone{}
)

// DSN returns the URL of a database private to this test process, cloned from
// the named template; build migrates the template (nil: only the vector
// extension). Skips without TEST_DATABASE_URL. A later run's sweep drops it.
func DSN(t testing.TB, template string, build func(dsn string) error) string {
	t.Helper()
	adminURL := os.Getenv("TEST_DATABASE_URL")
	if adminURL == "" {
		t.Skip("TEST_DATABASE_URL not set; Postgres integration test skipped")
	}
	mu.Lock()
	defer mu.Unlock()
	c, ok := clones[template]
	if !ok {
		c.dsn, c.err = makeClone(adminURL, template, build)
		clones[template] = c
	}
	if c.err != nil {
		t.Fatalf("test database %q: %v", template, c.err)
	}
	return c.dsn
}

func makeClone(adminURL, template string, build func(dsn string) error) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	admin, err := sql.Open("pgx", adminURL)
	if err != nil {
		return "", err
	}
	defer func() { _ = admin.Close() }()
	// Session advisory locks belong to one connection, so pin it.
	conn, err := admin.Conn(ctx)
	if err != nil {
		return "", fmt.Errorf("connect to the test server: %w", err)
	}
	defer func() { _ = conn.Close() }()

	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1::int, 1)`, lockClass); err != nil {
		return "", err
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1::int, 1)`, lockClass)
	}()

	sweep(ctx, conn)

	tpl := fmt.Sprintf("memtpl_%d_%s", os.Getppid(), template)
	if err := ensureTemplate(ctx, conn, adminURL, tpl, build); err != nil {
		return "", fmt.Errorf("template: %w", err)
	}
	name := fmt.Sprintf("memtest_%d_%d_%s", time.Now().Unix(), os.Getpid(), template)
	if err := createDB(ctx, conn, name, tpl); err != nil {
		return "", fmt.Errorf("clone: %w", err)
	}
	return dsnFor(adminURL, name)
}

func ensureTemplate(ctx context.Context, conn *sql.Conn, adminURL, tpl string, build func(string) error) error {
	var comment sql.NullString
	err := conn.QueryRowContext(ctx,
		`SELECT shobj_description(oid, 'pg_database') FROM pg_database WHERE datname = $1`, tpl).Scan(&comment)
	switch {
	case err == nil:
		if age, ok := ageOf(comment.String); ok && age < templateTTL {
			return nil
		}
		if _, err := conn.ExecContext(ctx, `DROP DATABASE `+quote(tpl)); err != nil {
			return err
		}
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}

	if err := createDB(ctx, conn, tpl, "template0"); err != nil {
		return err
	}
	if err := buildTemplate(ctx, adminURL, tpl, build); err != nil {
		_, _ = conn.ExecContext(context.Background(), `DROP DATABASE IF EXISTS `+quote(tpl))
		return err
	}
	_, err = conn.ExecContext(ctx, fmt.Sprintf(`COMMENT ON DATABASE %s IS '%d'`, quote(tpl), time.Now().Unix()))
	return err
}

func buildTemplate(ctx context.Context, adminURL, tpl string, build func(string) error) error {
	dsn, err := dsnFor(adminURL, tpl)
	if err != nil {
		return err
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `CREATE EXTENSION IF NOT EXISTS vector`)
	_ = db.Close()
	if err != nil {
		return fmt.Errorf("create the vector extension: %w", err)
	}
	if build == nil {
		return nil
	}
	return build(dsn)
}

// createDB retries while the source database still has a closing session.
func createDB(ctx context.Context, conn *sql.Conn, name, template string) error {
	stmt := fmt.Sprintf(`CREATE DATABASE %s TEMPLATE %s`, quote(name), quote(template))
	var err error
	for range 50 {
		if _, err = conn.ExecContext(ctx, stmt); err == nil {
			return nil
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55006" {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return err
}

// sweep drops clones and templates of runs that ended long ago. Failures only
// leave databases behind.
func sweep(ctx context.Context, conn *sql.Conn) {
	rows, err := conn.QueryContext(ctx, `SELECT datname, COALESCE(shobj_description(oid, 'pg_database'), '')
		FROM pg_database WHERE datname LIKE 'memtpl\_%' OR datname LIKE 'memtest\_%'`)
	if err != nil {
		return
	}
	var stale []string
	for rows.Next() {
		var name, comment string
		if rows.Scan(&name, &comment) != nil {
			continue
		}
		stamp := comment
		if parts := strings.SplitN(name, "_", 3); parts[0] == "memtest" && len(parts) == 3 {
			stamp = parts[1]
		}
		if age, ok := ageOf(stamp); !ok || age > staleAfter {
			stale = append(stale, name)
		}
	}
	_ = rows.Close()
	for _, name := range stale {
		_, _ = conn.ExecContext(ctx, `DROP DATABASE IF EXISTS `+quote(name))
	}
}

func ageOf(unix string) (time.Duration, bool) {
	sec, err := strconv.ParseInt(unix, 10, 64)
	if err != nil {
		return 0, false
	}
	return time.Since(time.Unix(sec, 0)), true
}

func quote(ident string) string { return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"` }

func dsnFor(adminURL, dbname string) (string, error) {
	u, err := url.Parse(adminURL)
	if err != nil {
		return "", fmt.Errorf("parse TEST_DATABASE_URL: %w", err)
	}
	u.Path = "/" + dbname
	return u.String(), nil
}
