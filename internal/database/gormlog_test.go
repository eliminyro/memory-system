package database

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

func newTestGormLogger(buf *bytes.Buffer) *slogGormLogger {
	return newSlogGormLogger(slog.New(slog.NewTextHandler(buf, nil))).(*slogGormLogger)
}

func TestGormLogger_ErrorsAndSlowQueriesGoThroughSlog(t *testing.T) {
	var buf bytes.Buffer
	l := newTestGormLogger(&buf)
	fc := func() (string, int64) { return "SELECT 1", 1 }

	l.Trace(context.Background(), time.Now(), fc, errors.New("boom"))
	if out := buf.String(); !strings.Contains(out, "level=ERROR") || !strings.Contains(out, "query failed") || strings.Contains(out, "\x1b[") {
		t.Fatalf("error line = %q", out)
	}

	buf.Reset()
	l.Trace(context.Background(), time.Now().Add(-time.Second), fc, nil)
	if out := buf.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, "slow query") {
		t.Fatalf("slow line = %q", out)
	}
}

func TestGormLogger_IgnoresRecordNotFoundAndFastQueries(t *testing.T) {
	var buf bytes.Buffer
	l := newTestGormLogger(&buf)
	fc := func() (string, int64) { return "SELECT 1", 0 }

	l.Trace(context.Background(), time.Now(), fc, gorm.ErrRecordNotFound)
	l.Trace(context.Background(), time.Now(), fc, nil)
	if buf.Len() != 0 {
		t.Fatalf("expected no output, got %q", buf.String())
	}
}

func TestGormLogger_ParamsFilterDropsBoundValues(t *testing.T) {
	var buf bytes.Buffer
	sql, vars := newTestGormLogger(&buf).ParamsFilter(context.Background(), "SELECT * FROM api_keys WHERE hash = $1", "secret-hash")
	if sql != "SELECT * FROM api_keys WHERE hash = $1" || vars != nil {
		t.Fatalf("got %q %v, want placeholders only", sql, vars)
	}
}
