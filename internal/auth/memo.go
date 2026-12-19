package auth

import (
	"context"
	"sync"
)

// RequestMemo holds authorization lookups for one request, bound to the subject
// it was created for. Poison drops it for the rest of the request.
type RequestMemo struct {
	subject  Subject
	mu       sync.Mutex
	values   map[any]any
	poisoned bool
}

type memoContextKey struct{}

// WithRequestMemo attaches a fresh memo for the context's subject. Only network
// entry points call it; tests and background jobs are never memoised.
func WithRequestMemo(ctx context.Context) context.Context {
	s, ok := SubjectFromContext(ctx)
	if !ok {
		return ctx
	}
	return context.WithValue(ctx, memoContextKey{}, &RequestMemo{subject: s, values: map[any]any{}})
}

// MemoFromContext returns the request memo, or nil when there is none or the
// context's subject changed after it was created.
func MemoFromContext(ctx context.Context) *RequestMemo {
	m, _ := ctx.Value(memoContextKey{}).(*RequestMemo)
	if m == nil {
		return nil
	}
	if s, ok := SubjectFromContext(ctx); !ok || s != m.subject {
		return nil
	}
	return m
}

// Load returns the value stored under key.
func (m *RequestMemo) Load(key any) (any, bool) {
	if m == nil {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.poisoned {
		return nil, false
	}
	v, ok := m.values[key]
	return v, ok
}

// Store keeps value under key unless the memo was poisoned.
func (m *RequestMemo) Store(key, value any) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.poisoned {
		m.values[key] = value
	}
}

// Poison drops every stored value and stops memoising for the rest of the request.
func (m *RequestMemo) Poison() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.poisoned = true
	m.values = nil
}

// PoisonRequestMemo poisons the memo on the context whatever its subject, so a
// write under a re-bound context cannot leave the original memo stale.
func PoisonRequestMemo(ctx context.Context) {
	m, _ := ctx.Value(memoContextKey{}).(*RequestMemo)
	m.Poison()
}
