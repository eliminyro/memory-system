package service_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/paging"
	"github.com/eliminyro/memory-system/internal/service"
)

func p[T any](v T) *T { return &v }

func TestValidateListOptions_Defaults(t *testing.T) {
	o, err := service.ValidateListOptions(nil, nil, nil, nil, nil, nil)
	require.NoError(t, err)
	require.Equal(t, service.ListOptions{Order: "asc"}, o)
}

func TestValidateListOptions_EscapesSlugPrefix(t *testing.T) {
	o, err := service.ValidateListOptions(p(`100%_x`), nil, nil, nil, nil, nil)
	require.NoError(t, err)
	require.Equal(t, `100\%\_x`, o.SlugPrefix)

	o, err = service.ValidateListOptions(p(`a\b`), nil, nil, nil, nil, nil)
	require.NoError(t, err)
	require.Equal(t, `a\\b`, o.SlugPrefix)
}

func TestValidateListOptions_SubcategoryPrefix(t *testing.T) {
	// A valid multi-segment prefix with no LIKE metacharacters passes through.
	o, err := service.ValidateListOptions(nil, p("a11s/platform"), nil, nil, nil, nil)
	require.NoError(t, err)
	require.Equal(t, "a11s/platform", o.SubcategoryPrefix)

	// An underscore is a legal segment char but a LIKE metacharacter, so it is escaped.
	o, err = service.ValidateListOptions(nil, p("a11s_x"), nil, nil, nil, nil)
	require.NoError(t, err)
	require.Equal(t, `a11s\_x`, o.SubcategoryPrefix)

	// A malformed prefix (empty segment) is rejected.
	_, err = service.ValidateListOptions(nil, p("a11s//x"), nil, nil, nil, nil)
	require.EqualError(t, err, `subcategory "a11s//x" has an invalid segment ""`)
}

func TestValidateListOptions_Accepted(t *testing.T) {
	for _, f := range []string{"slug", "created_at", "updated_at", "title"} {
		t.Run("order_by "+f, func(t *testing.T) {
			o, err := service.ValidateListOptions(nil, nil, p(f), p("desc"), nil, nil)
			require.NoError(t, err)
			require.Equal(t, service.ListOptions{OrderBy: f, Order: "desc"}, o)
		})
	}
	t.Run("offset with limit", func(t *testing.T) {
		o, err := service.ValidateListOptions(nil, nil, nil, nil, p(10), p(5))
		require.NoError(t, err)
		require.Equal(t, service.ListOptions{Order: "asc", Limit: 10, Offset: 5}, o)
	})
}

func TestValidateListOptions_Rejections(t *testing.T) {
	cases := []struct {
		name                 string
		slug, orderBy, order *string
		limit, offset        *int
		want                 string
	}{
		{name: "order_by outside allowlist", orderBy: p("name"), want: `invalid order_by "name": must be one of slug, created_at, updated_at, title`},
		{name: "order_by carrying SQL", orderBy: p("slug; DROP TABLE documents"), want: `invalid order_by "slug; DROP TABLE documents": must be one of slug, created_at, updated_at, title`},
		{name: "order not asc/desc", order: p("up"), want: `invalid order "up": must be asc or desc`},
		{name: "negative limit", limit: p(-1), want: "limit must be >= 0"},
		{name: "negative offset", offset: p(-3), want: "offset must be >= 0"},
		{name: "offset without limit", offset: p(5), want: "offset requires limit"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o, err := service.ValidateListOptions(c.slug, nil, c.orderBy, c.order, c.limit, c.offset)
			require.EqualError(t, err, c.want)
			require.Equal(t, service.ListOptions{}, o, "no partial options escape a rejected call")
		})
	}
}

func TestValidateListOptions_LimitClampedToSharedMax(t *testing.T) {
	o, err := service.ValidateListOptions(nil, nil, nil, nil, p(paging.Max+500), nil)
	require.NoError(t, err)
	require.Equal(t, paging.Max, o.Limit)

	o, err = service.ValidateListOptions(nil, nil, nil, nil, p(0), nil)
	require.NoError(t, err)
	require.Equal(t, 0, o.Limit, "0 keeps the unbounded MCP default")
}
