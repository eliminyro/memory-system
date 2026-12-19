package globalconfig

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/models"
)

type fakeLoader struct{ cfg models.InstanceConfig }

func (f *fakeLoader) Get(context.Context) (*models.InstanceConfig, error) {
	c := f.cfg
	return &c, nil
}

func received(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// A replica that only re-reads an unchanged row (reconnect reload, its own write
// echoed back) must not wake subscribers; a real change must reach each of them.
func TestSubscribe_SignalsOnlyOnChange(t *testing.T) {
	l := &fakeLoader{cfg: models.InstanceConfig{LogLevel: "info"}}
	a := New(l)
	require.NoError(t, a.Load(context.Background()))

	s1, s2 := a.Subscribe(), a.Subscribe()

	require.NoError(t, a.Load(context.Background()))
	require.False(t, received(s1), "unchanged reload must not signal")

	l.cfg.LogLevel = "debug"
	require.NoError(t, a.Load(context.Background()))
	require.True(t, received(s1), "change must signal subscriber 1")
	require.True(t, received(s2), "change must signal subscriber 2")

	l.cfg.CleanupIntervalHours = 3
	l.cfg.LogLevel = "warn"
	require.NoError(t, a.Load(context.Background()))
	require.NoError(t, a.Load(context.Background()))
	require.True(t, received(s1))
	require.False(t, received(s1), "signals coalesce into one pending token")
}
