package auth

import (
	"strings"
	"testing"
)

// Catches: a key that stores or leaks the plaintext as its own hash, a wrong
// prefix, or two generated keys colliding.
func TestGenerateAPIKey_FormatAndHash(t *testing.T) {
	plain, hash, err := GenerateAPIKey()
	if err != nil {
		t.Fatalf("GenerateAPIKey: %v", err)
	}
	if !strings.HasPrefix(plain, "mmcp_") {
		t.Errorf("plaintext %q lacks the mmcp_ prefix", plain)
	}
	if len(plain) != len("mmcp_")+64 {
		t.Errorf("plaintext length = %d, want %d (32 random bytes hex-encoded)", len(plain), len("mmcp_")+64)
	}
	if hash == plain || strings.Contains(hash, plain) {
		t.Error("stored hash must not equal or contain the plaintext")
	}
	if len(hash) != 64 {
		t.Errorf("hash length = %d, want 64 (sha-256 hex)", len(hash))
	}
	if hash != HashAPIKey(plain) {
		t.Error("returned hash must verify against HashAPIKey(plaintext)")
	}

	plain2, hash2, err := GenerateAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	if plain2 == plain || hash2 == hash {
		t.Error("two generated keys must differ")
	}
}

// Catches: hashing that is not deterministic or that collides across inputs, which
// would break lookup or let a near-miss token validate.
func TestHashAPIKey_DeterministicAndDistinct(t *testing.T) {
	in := "mmcp_abc"
	first, second := HashAPIKey(in), HashAPIKey(in)
	if first != second {
		t.Error("same key must hash the same")
	}
	if HashAPIKey("mmcp_abc") == HashAPIKey("mmcp_abd") {
		t.Error("different keys must hash differently")
	}
	// Known sha-256("abc") pins the algorithm.
	const want = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if got := HashAPIKey("abc"); got != want {
		t.Errorf("HashAPIKey(abc) = %s, want %s", got, want)
	}
}

// Catches: a display prefix that is not the first 8 chars after mmcp_ (leaking more
// of the secret, or panicking on a short key).
func TestKeyPrefix(t *testing.T) {
	cases := []struct{ in, want string }{
		{"mmcp_0123456789abcdef", "01234567"},
		{"mmcp_01234567", "01234567"},
		{"mmcp_0123", "0123"},
		{"mmcp_", ""},
	}
	for _, c := range cases {
		if got := KeyPrefix(c.in); got != c.want {
			t.Errorf("KeyPrefix(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	plain, _, err := GenerateAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	if p := KeyPrefix(plain); len(p) != 8 || !strings.HasPrefix(plain, "mmcp_"+p) {
		t.Errorf("KeyPrefix of a generated key = %q", p)
	}
}
