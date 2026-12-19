package authletas

import (
	"strings"
	"testing"
)

func TestParseMasterKey_MissingEnvErrors(t *testing.T) {
	if _, err := parseMasterKey(""); err == nil {
		t.Fatal("expected error for empty AUTHLET_MASTER_KEY")
	} else if !strings.Contains(err.Error(), "AUTHLET_MASTER_KEY") {
		t.Fatalf("err should reference env var, got: %v", err)
	}
}

func TestParseMasterKey_BadHexErrors(t *testing.T) {
	// "zz" is not valid hex.
	if _, err := parseMasterKey("zz"); err == nil {
		t.Fatal("expected error for malformed hex")
	} else if !strings.Contains(err.Error(), "hex") {
		t.Fatalf("err should mention hex, got: %v", err)
	}
}

func TestParseMasterKey_WrongSizeErrors(t *testing.T) {
	// "deadbeef" decodes to 4 bytes, not 32.
	if _, err := parseMasterKey("deadbeef"); err == nil {
		t.Fatal("expected error for 4-byte decoded key")
	} else if !strings.Contains(err.Error(), "32 bytes") {
		t.Fatalf("err should mention 32-byte requirement, got: %v", err)
	}
}

func TestParseMasterKey_AcceptsValidKey(t *testing.T) {
	// 32 bytes of 0x41 ('A') hex-encoded — "41" × 32 = 64 hex chars.
	k, err := parseMasterKey(strings.Repeat("41", 32))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(k) != 32 {
		t.Fatalf("got %d bytes, want 32", len(k))
	}
}
