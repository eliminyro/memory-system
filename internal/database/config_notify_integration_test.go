//go:build integration

package database_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/eliminyro/memory-system/internal/models"
	"github.com/eliminyro/memory-system/internal/testdb/pgtest"
)

func openNotifyPG(t *testing.T) *gorm.DB {
	t.Helper()
	return pgtest.Open(t)
}

// listenConn opens a dedicated pgx connection LISTENing on the instance_config
// channel, cleaned up with the test.
func listenConn(t *testing.T) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), pgtest.DSN(t))
	require.NoError(t, err)
	_, err = conn.Exec(context.Background(), "LISTEN "+models.InstanceConfigNotifyChannel)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// gotNotify reports whether a notification on the config channel arrives within d.
func gotNotify(t *testing.T, conn *pgx.Conn, d time.Duration) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	n, err := conn.WaitForNotification(ctx)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return false
		}
		t.Fatalf("wait for notification: %v", err)
	}
	return n.Channel == models.InstanceConfigNotifyChannel
}

// bumpConfig fires an UPDATE that changes nothing meaningful (only updated_at),
// so the AFTER trigger runs without perturbing values other tests assert on.
func bumpConfig(tx *gorm.DB) error {
	return tx.Exec("UPDATE instance_config SET updated_at = now() WHERE id = ?",
		models.InstanceConfigSingletonID).Error
}

func TestInstanceConfigTrigger_CommitEmitsAtCommit(t *testing.T) {
	db := openNotifyPG(t)
	conn := listenConn(t)

	tx := db.Begin()
	require.NoError(t, tx.Error)
	require.NoError(t, bumpConfig(tx))
	require.False(t, gotNotify(t, conn, 400*time.Millisecond), "notification delivered before commit")
	require.NoError(t, tx.Commit().Error)
	require.True(t, gotNotify(t, conn, 3*time.Second), "no notification after commit")
}

func TestInstanceConfigTrigger_RollbackEmitsNothing(t *testing.T) {
	db := openNotifyPG(t)
	conn := listenConn(t)

	tx := db.Begin()
	require.NoError(t, tx.Error)
	require.NoError(t, bumpConfig(tx))
	require.NoError(t, tx.Rollback().Error)
	require.False(t, gotNotify(t, conn, 500*time.Millisecond), "notification delivered on rollback")
}
