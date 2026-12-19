package service

import (
	"context"
	"errors"
	"testing"

	"github.com/eliminyro/memory-system/internal/auth"
	"github.com/eliminyro/memory-system/internal/authz"
	apperr "github.com/eliminyro/memory-system/internal/errors"
)

// Setup needs a real admin email: the setup key belongs to that user. Anything
// that is not an address is refused as an input error before any provisioning.
func TestNormalizeAdminEmail(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"admin@example.test", "admin@example.test", false},
		{"  admin@example.test ", "admin@example.test", false},
		{"Admin@Example.TEST", "admin@example.test", false},
		{"Alice <Alice@Example.test>", "alice@example.test", false},
		{"", "", true},
		{"   ", "", true},
		{"no-at-sign", "", true},
		{"a@@example.test", "", true},
		{"a@b@example.test", "", true},
		{"a b@example.test", "", true},
		{"ädmin@example.test", "", true},
		{"admin@exämple.test", "", true},
		{"@example.test", "", true},
		{"admin@", "", true},
	}
	for _, c := range cases {
		got, err := normalizeAdminEmail(c.in)
		if c.wantErr {
			if !errors.Is(err, apperr.ErrInvalidInput) {
				t.Errorf("normalizeAdminEmail(%q) err = %v, want ErrInvalidInput", c.in, err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("normalizeAdminEmail(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
}

// Bootstrap without an email is refused before it touches the database (the
// service has no DB wired, so any provisioning attempt would panic).
func TestBootstrap_RefusesWithoutAdminEmail(t *testing.T) {
	svc := &MemoryService{authz: authz.NewMemoryStore()}
	_, key, err := svc.Bootstrap(auth.WithLocalAdmin(context.Background()), "", BootstrapSpec{TenantName: "x"})
	if !errors.Is(err, apperr.ErrInvalidInput) {
		t.Fatalf("err = %v, want ErrInvalidInput", err)
	}
	if key != nil {
		t.Fatalf("no key may be issued, got %+v", key)
	}
}
