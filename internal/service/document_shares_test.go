package service

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/authz"
)

// TestGroupDocumentShares guards the owner's share chip count: a grantee holding
// both viewer and editor counts once at editor, and a subject with no email never
// inflates the count; the folded row keeps every relation so Revoke removes all.
func TestGroupDocumentShares(t *testing.T) {
	doc, other := uuid.New(), uuid.New()
	rows := []shareRow{
		{ID: doc, Slug: "a", SubjectID: "u1", Relation: authz.RelViewer},
		{ID: doc, Slug: "a", SubjectID: "u1", Relation: authz.RelEditor},
		{ID: doc, Slug: "a", SubjectID: "u2", Relation: authz.RelViewer},
		{ID: doc, Slug: "a", SubjectID: "svc:x", Relation: authz.RelViewer},
		{ID: other, Slug: "b", SubjectID: "u2", Relation: authz.RelViewer},
	}
	got := groupDocumentShares(rows, map[string]string{"u1": "b@x.io", "u2": "a@x.io"})
	require.Len(t, got, 2)
	require.Equal(t, []ShareGrant{
		{Grant: Grant{Email: "a@x.io", SubjectID: "u2", Relation: authz.RelViewer}, Relations: []string{authz.RelViewer}},
		{Grant: Grant{Email: "b@x.io", SubjectID: "u1", Relation: authz.RelEditor}, Relations: []string{authz.RelViewer, authz.RelEditor}},
	}, got[0].Grants)
	require.Len(t, got[1].Grants, 1)
}
