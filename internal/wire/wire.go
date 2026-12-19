// Package wire holds helpers that keep the REST and MCP JSON shapes identical.
package wire

// List returns s, or an empty non-nil slice when s is nil, so a list always
// marshals to [] and never null.
func List[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
