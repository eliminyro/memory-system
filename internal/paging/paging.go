// Package paging defines the single limit rule shared by repositories, REST
// and MCP: a limit <= 0 means "use the default", a limit above Max is clamped
// to Max. Offsets are never negative.
package paging

const (
	// Max is the largest page any list or search call returns.
	Max = 100
	// DefaultList is the page size for document, history and queue listings.
	DefaultList = 50
	// DefaultSearch is the result count for search calls.
	DefaultSearch = 10
	// DefaultRelated is the result count for related-section calls.
	DefaultRelated = 5
)

// Clamp applies the shared rule: n <= 0 becomes def, n > Max becomes Max.
func Clamp(n, def int) int {
	if n <= 0 {
		n = def
	}
	if n > Max {
		return Max
	}
	return n
}
