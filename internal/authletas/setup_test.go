package authletas

import (
	"bytes"
	"strings"
	"testing"
)

func TestParseMasterKey(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		wantErr string // substring; empty means valid
	}{
		{"empty", "", "AUTHLET_MASTER_KEY"},
		{"bad hex", "zz", "hex"},
		{"4 bytes", "deadbeef", "32 bytes"},
		{"31 bytes", strings.Repeat("41", 31), "32 bytes"},
		{"33 bytes", strings.Repeat("41", 33), "32 bytes"},
		{"32 bytes", strings.Repeat("41", 32), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			k, err := parseMasterKey(c.in)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("err = %v, want it to contain %q", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !bytes.Equal(k, bytes.Repeat([]byte{0x41}, 32)) {
				t.Fatalf("decoded key = %x, want 32 bytes of 0x41", k)
			}
		})
	}
}
