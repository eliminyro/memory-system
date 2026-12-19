package mcp

import (
	"context"
	"slices"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func toolNames(t *testing.T, srv *mcpsdk.Server) (names []string, instructions string) {
	t.Helper()
	ctx := context.Background()
	st, ct := mcpsdk.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	for tool, err := range cs.Tools(ctx, nil) {
		if err != nil {
			t.Fatalf("list tools: %v", err)
		}
		names = append(names, tool.Name)
	}
	return names, cs.InitializeResult().Instructions
}

// The admin instructions must name exactly the tools only the admin surface has.
func TestAdminInstructionsListEveryAdminTool(t *testing.T) {
	s := NewServer(nil, nil)
	regular, _ := toolNames(t, s.mcp)
	admin, instructions := toolNames(t, s.adminMcp)

	var adminOnly []string
	for _, n := range admin {
		if !slices.Contains(regular, n) {
			adminOnly = append(adminOnly, n)
		}
	}
	if len(adminOnly) == 0 {
		t.Fatal("admin surface has no admin-only tools")
	}

	_, list, ok := strings.Cut(instructions, "Admin tools: ")
	if !ok {
		t.Fatalf("admin instructions have no tool list: %q", instructions)
	}
	listed := strings.Split(strings.TrimSuffix(strings.TrimSpace(list), "."), ", ")
	slices.Sort(listed)
	slices.Sort(adminOnly)
	if !slices.Equal(listed, adminOnly) {
		t.Fatalf("instructions list %v, registered admin tools %v", listed, adminOnly)
	}
}
