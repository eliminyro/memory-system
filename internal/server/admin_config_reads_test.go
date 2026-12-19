package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/eliminyro/memory-system/internal/models"
)

type countingConfigStore struct {
	gets, updates, reloads int
	cfg                    models.InstanceConfig
}

func (s *countingConfigStore) Get(context.Context) (*models.InstanceConfig, error) {
	s.gets++
	c := s.cfg
	return &c, nil
}

func (s *countingConfigStore) Update(context.Context, models.InstanceConfigPatch) error {
	s.updates++
	return nil
}

func (s *countingConfigStore) Reload(ctx context.Context) (*models.InstanceConfig, error) {
	s.reloads++
	return s.Get(ctx)
}

// A PATCH writes once and reads the row once (the reload that also feeds the
// response), instead of a refresh read followed by a second read.
func TestPatchConfig_ReadsRowOnce(t *testing.T) {
	store := &countingConfigStore{cfg: models.InstanceConfig{CandidatePool: 30, LogLevel: "debug"}}
	var level string
	h := &adminAPIHandler{instanceConfig: store, globalCfg: store, setLogLevel: func(l string) { level = l }}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPatch, "/admin/config", strings.NewReader(`{"candidate_pool":30}`))
	h.patchConfig(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if store.updates != 1 || store.reloads != 1 || store.gets != 1 {
		t.Fatalf("updates=%d reloads=%d gets=%d, want 1/1/1", store.updates, store.reloads, store.gets)
	}
	if level != "debug" || !strings.Contains(rec.Body.String(), `"candidate_pool":30`) {
		t.Fatalf("response and log level must come from the reloaded row: level=%q body=%s", level, rec.Body.String())
	}
}
