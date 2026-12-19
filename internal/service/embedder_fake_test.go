package service_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/service"
)

func TestFakeEmbedder(t *testing.T) {
	embed := func(t *testing.T, e *service.FakeEmbedder, in string) []float32 {
		t.Helper()
		v, err := e.Embed(context.Background(), in)
		require.NoError(t, err)
		return v.Slice()
	}

	t.Run("same input same vector", func(t *testing.T) {
		e := service.NewFakeEmbedder(768)
		assert.Equal(t, embed(t, e, "hello world"), embed(t, e, "hello world"))
	})
	t.Run("different inputs different vectors", func(t *testing.T) {
		e := service.NewFakeEmbedder(768)
		assert.NotEqual(t, embed(t, e, "hello"), embed(t, e, "world"))
	})
	t.Run("respects dimensions", func(t *testing.T) {
		e := service.NewFakeEmbedder(256)
		assert.Len(t, embed(t, e, "x"), 256)
		assert.Equal(t, 256, e.Dimensions())
	})
}
