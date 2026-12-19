package service_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/eliminyro/memory-system/internal/service"
)

// Catches: an archive entry with ../ or a backslash/drive path becoming a stored
// document (a path-traversal identifier). The nil-dependency service would panic
// if any entry reached StoreDocument, so reaching it fails the test loudly.
func TestImportDocuments_TraversalPathsSkipped(t *testing.T) {
	svc := newImportUnitSvc()
	paths := []string{
		"../etc/passwd.md",
		"learnings/../../secret.md",
		"learnings/go/../../../x.md",
		`..\win\path.md`,
		`C:\windows\x.md`,
	}
	src := func(emit func(path string, content []byte) error) error {
		for _, p := range paths {
			if err := emit(p, []byte("body")); err != nil {
				return err
			}
		}
		return nil
	}

	result, err := svc.ImportDocuments(context.Background(), uuid.New(), src)
	require.NoError(t, err)
	require.Equal(t, service.ImportResult{Skipped: len(paths)}, result)
}
