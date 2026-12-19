package config

import (
	"bytes"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/eliminyro/memory-system/internal/models"
)

// TestMain drops every variable Load reads (plus any MEMORY_* or EMBEDDING_* ones)
// so a runner's exported settings cannot change the "unset" default rows.
func TestMain(m *testing.M) {
	for _, k := range []string{
		"ADMIN_ALLOWED_EMAILS", "AUTHLET_MASTER_KEY", "AWS_EMBEDDING_MODEL", "AWS_REGION",
		"CLEANUP_ENABLED", "CLEANUP_INTERVAL_HOURS", "DATABASE_URL", "GCP_EMBEDDING_MODEL",
		"GCP_LOCATION", "GCP_PROJECT", "IMPORT_MAX_UPLOAD_BYTES", "IMPORT_WORKER_CONCURRENCY",
		"LOG_LEVEL", "MAX_REQUEST_BYTES", "METRICS_RETENTION_DAYS", "OLLAMA_MODEL", "OLLAMA_URL",
		"OPENAI_API_KEY", "OPENAI_BASE_URL", "OPENAI_EMBEDDING_MODEL", "PUBLIC_BASE_URL",
		"RATE_LIMIT_BURST", "RATE_LIMIT_RPS", "RATE_LIMIT_TRUSTED_PROXY_DEPTH",
		"REQUIRE_CONFIG_LISTENER", "RETENTION_SWEEP_ENABLED", "SERVER_ADDR", "SIGNUP_ALLOWED_DOMAINS",
	} {
		_ = os.Unsetenv(k)
	}
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "MEMORY_") || strings.HasPrefix(k, "EMBEDDING_") {
			_ = os.Unsetenv(k)
		}
	}
	os.Exit(m.Run())
}

func TestParseTenantDefaults(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    models.TenantDefaults
		wantErr string
	}{
		{
			name:  "empty string yields safe bundle",
			input: "",
			want:  models.TenantDefaults{DuplicateGuard: true, CleanupScanEnabled: true},
		},
		{
			name:  "both toggles off",
			input: "duplicate_guard=false,cleanup_scan_enabled=false",
			want:  models.TenantDefaults{DuplicateGuard: false, CleanupScanEnabled: false},
		},
		{
			name:  "partial: duplicate_guard off, rest keep bundle",
			input: "duplicate_guard=false",
			want:  models.TenantDefaults{DuplicateGuard: false, CleanupScanEnabled: true},
		},
		{
			name:  "whitespace tolerated around tokens",
			input: "  duplicate_guard = false ",
			want:  models.TenantDefaults{DuplicateGuard: false, CleanupScanEnabled: true},
		},
		{
			name:  "bool accepts true/false case-insensitive",
			input: "duplicate_guard=FALSE,cleanup_scan_enabled=False",
			want:  models.TenantDefaults{DuplicateGuard: false, CleanupScanEnabled: false},
		},
		{
			name:  "bool accepts 1 and 0",
			input: "duplicate_guard=0,cleanup_scan_enabled=0",
			want:  models.TenantDefaults{DuplicateGuard: false, CleanupScanEnabled: false},
		},
		{
			name:    "unknown key fails",
			input:   "foo=bar",
			wantErr: `unknown key "foo"`,
		},
		{
			name:    "retired staleness key fails",
			input:   "staleness=hard",
			wantErr: `unknown key "staleness"`,
		},
		{
			name:    "invalid bool value fails",
			input:   "duplicate_guard=maybe",
			wantErr: `invalid duplicate_guard value "maybe"`,
		},
		{
			name:    "missing equals fails",
			input:   "duplicate_guard",
			wantErr: `expected key=value`,
		},
		{
			name:    "empty key fails",
			input:   "=off",
			wantErr: `expected key=value`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseTenantDefaults(tc.input)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("want error containing %q, got nil", tc.wantErr)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got %q", tc.wantErr, err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestLoadRequiresBothGoogleEnvsOrNeither(t *testing.T) {
	cases := []struct {
		name        string
		clientID    string
		clientSec   string
		baseURL     string
		wantErr     string
		wantEnabled bool
	}{
		{name: "neither set: ok, authlet disabled", wantEnabled: false},
		{name: "both set: ok, authlet enabled", clientID: "id", clientSec: "sec", baseURL: "https://mem.example.org", wantEnabled: true},
		{name: "only id set fails", clientID: "id", wantErr: "MEMORY_MCP_GOOGLE_CLIENT"},
		{name: "only secret set fails", clientSec: "sec", wantErr: "MEMORY_MCP_GOOGLE_CLIENT"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MEMORY_MCP_GOOGLE_CLIENT_ID", tc.clientID)
			t.Setenv("MEMORY_MCP_GOOGLE_CLIENT_SECRET", tc.clientSec)
			t.Setenv("PUBLIC_BASE_URL", tc.baseURL)
			cfg, err := Load()
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("want error containing %q, got nil", tc.wantErr)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got %q", tc.wantErr, err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := cfg.AuthletEnabled(); got != tc.wantEnabled {
				t.Fatalf("AuthletEnabled=%v want %v", got, tc.wantEnabled)
			}
		})
	}
}

func TestLoadPublicBaseURL(t *testing.T) {
	cases := []struct {
		name        string
		authlet     bool // set both Google envs -> AuthletEnabled
		baseURL     string
		wantErr     string
		wantBaseURL string // expected normalized value when no error
	}{
		{name: "authlet on, valid https", authlet: true, baseURL: "https://mem.example.org", wantBaseURL: "https://mem.example.org"},
		{name: "authlet on, trailing slash trimmed", authlet: true, baseURL: "https://mem.example.org/", wantBaseURL: "https://mem.example.org"},
		{name: "authlet on, http allowed", authlet: true, baseURL: "http://localhost:8080", wantBaseURL: "http://localhost:8080"},
		{name: "authlet on, empty rejected", authlet: true, baseURL: "", wantErr: "PUBLIC_BASE_URL is required"},
		{name: "authlet on, bad scheme rejected", authlet: true, baseURL: "ftp://mem.example.org", wantErr: "http or https"},
		{name: "authlet on, path rejected", authlet: true, baseURL: "https://mem.example.org/base", wantErr: "must not include a path"},
		{name: "authlet off, empty ok", authlet: false, baseURL: "", wantBaseURL: ""},
		{name: "authlet off, no validation but still normalized", authlet: false, baseURL: "https://mem.example.org/", wantBaseURL: "https://mem.example.org"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.authlet {
				t.Setenv("MEMORY_MCP_GOOGLE_CLIENT_ID", "id")
				t.Setenv("MEMORY_MCP_GOOGLE_CLIENT_SECRET", "sec")
			} else {
				t.Setenv("MEMORY_MCP_GOOGLE_CLIENT_ID", "")
				t.Setenv("MEMORY_MCP_GOOGLE_CLIENT_SECRET", "")
			}
			t.Setenv("PUBLIC_BASE_URL", tc.baseURL)

			cfg, err := Load()
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("want error containing %q, got nil", tc.wantErr)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got %q", tc.wantErr, err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if cfg.PublicBaseURL != tc.wantBaseURL {
				t.Fatalf("PublicBaseURL = %q, want %q", cfg.PublicBaseURL, tc.wantBaseURL)
			}
		})
	}
}

func TestLoadDefaultsUIClientID(t *testing.T) {
	cases := []struct {
		name     string
		authlet  bool
		envValue string
		want     string
	}{
		{name: "authlet on, unset -> defaulted", authlet: true, envValue: "", want: DefaultUIClientID},
		{name: "authlet on, explicit value kept", authlet: true, envValue: "custom-ui", want: "custom-ui"},
		{name: "authlet off, unset stays empty", authlet: false, envValue: "", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.authlet {
				t.Setenv("MEMORY_MCP_GOOGLE_CLIENT_ID", "id")
				t.Setenv("MEMORY_MCP_GOOGLE_CLIENT_SECRET", "sec")
				t.Setenv("PUBLIC_BASE_URL", "https://mem.example.org")
			} else {
				t.Setenv("MEMORY_MCP_GOOGLE_CLIENT_ID", "")
				t.Setenv("MEMORY_MCP_GOOGLE_CLIENT_SECRET", "")
			}
			t.Setenv("MEMORY_UI_CLIENT_ID", tc.envValue)

			cfg, err := Load()
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if cfg.UIClientID != tc.want {
				t.Fatalf("UIClientID = %q, want %q", cfg.UIClientID, tc.want)
			}
		})
	}
}

func TestLoadProviderRequiredFields(t *testing.T) {
	cases := []struct {
		name     string
		provider string
		openaiM  string
		awsReg   string
		awsM     string
		gcpProj  string
		wantErr  string
	}{
		{name: "ollama default needs nothing", provider: "ollama"},
		{name: "openai with model ok", provider: "openai", openaiM: "text-embedding-3-small"},
		{name: "openai without model rejected", provider: "openai", wantErr: "OPENAI_EMBEDDING_MODEL is required"},
		{name: "aws with region+model ok", provider: "aws", awsReg: "us-east-1", awsM: "amazon.titan-embed-text-v2:0"},
		{name: "aws without region rejected", provider: "aws", awsM: "amazon.titan-embed-text-v2:0", wantErr: "AWS_REGION and AWS_EMBEDDING_MODEL"},
		{name: "aws without model rejected", provider: "aws", awsReg: "us-east-1", wantErr: "AWS_REGION and AWS_EMBEDDING_MODEL"},
		{name: "gcp with project ok", provider: "gcp", gcpProj: "my-project"},
		{name: "gcp without project rejected", provider: "gcp", wantErr: "GCP_PROJECT is required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("EMBEDDING_PROVIDER", tc.provider)
			t.Setenv("OPENAI_EMBEDDING_MODEL", tc.openaiM)
			t.Setenv("AWS_REGION", tc.awsReg)
			t.Setenv("AWS_EMBEDDING_MODEL", tc.awsM)
			t.Setenv("GCP_PROJECT", tc.gcpProj)

			_, err := Load()
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

// RG4: rate limiting on with trusted-proxy depth 0 warns but must NOT fail the
// load — the default is spoof-safe when there is no proxy in front.
func TestLoadRateLimitDefaultProxyDepthWarnsNotFails(t *testing.T) {
	t.Setenv("RATE_LIMIT_RPS", "20")
	t.Setenv("RATE_LIMIT_TRUSTED_PROXY_DEPTH", "0")

	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.RateLimitTrustedProxyDepth != 0 {
		t.Fatalf("RateLimitTrustedProxyDepth = %d, want 0", cfg.RateLimitTrustedProxyDepth)
	}
	if out := logs.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, "RATE_LIMIT_TRUSTED_PROXY_DEPTH=0") {
		t.Fatalf("expected the proxy-depth warning, got log output %q", out)
	}
}

func TestLoadSelfServicePolicy(t *testing.T) {
	cases := []struct {
		name    string
		value   string // "" means leave unset (exercise the envDefault)
		set     bool
		want    string
		wantErr string
	}{
		{name: "default is open", set: false, want: "open"},
		{name: "explicit open", value: "open", set: true, want: "open"},
		{name: "explicit admin_only", value: "admin_only", set: true, want: "admin_only"},
		{name: "unknown rejected", value: "locked", set: true, wantErr: "MEMORY_SELF_SERVICE_POLICY must be open or admin_only"},
		{name: "empty falls back to default open", value: "", set: true, want: "open"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.set {
				t.Setenv("MEMORY_SELF_SERVICE_POLICY", tc.value)
			}
			cfg, err := Load()
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if cfg.SelfServicePolicy != tc.want {
				t.Fatalf("SelfServicePolicy = %q, want %q", cfg.SelfServicePolicy, tc.want)
			}
		})
	}
}

// TestLoadTenantDefaultsBundle guards design decision 6: the built-in
// MEMORY_DEFAULT_OPTS default is the safe retention bundle, and an operator
// override via the env var still wins.
func TestLoadTenantDefaultsBundle(t *testing.T) {
	t.Run("built-in default is the safe bundle when unset", func(t *testing.T) {
		t.Setenv("MEMORY_DEFAULT_OPTS", "")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		want := models.TenantDefaults{DuplicateGuard: true, CleanupScanEnabled: true}
		if cfg.TenantDefaults != want {
			t.Fatalf("TenantDefaults = %+v, want %+v", cfg.TenantDefaults, want)
		}
	})

	t.Run("env override wins", func(t *testing.T) {
		t.Setenv("MEMORY_DEFAULT_OPTS", "duplicate_guard=false,cleanup_scan_enabled=false")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		want := models.TenantDefaults{DuplicateGuard: false, CleanupScanEnabled: false}
		if cfg.TenantDefaults != want {
			t.Fatalf("TenantDefaults = %+v, want %+v", cfg.TenantDefaults, want)
		}
	})
}

func TestParseAllowedDomains(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  []string
	}{
		{"empty is public", "", nil},
		{"whitespace-only is public", "   ", nil},
		{"single domain", "example.com", []string{"example.com"}},
		{"multiple domains", "example.com,acme.org", []string{"example.com", "acme.org"}},
		{"mixed case lowercased", "Example.COM,ACME.org", []string{"example.com", "acme.org"}},
		{"whitespace trimmed per entry", "  example.com , acme.org  ", []string{"example.com", "acme.org"}},
		{"empty entries dropped", "example.com,,acme.org,", []string{"example.com", "acme.org"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseAllowedDomains(tc.input)
			if len(got) != len(tc.want) {
				t.Fatalf("ParseAllowedDomains(%q) = %v, want %v", tc.input, got, tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Fatalf("ParseAllowedDomains(%q)[%d] = %q, want %q", tc.input, i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestSignupIsPublic(t *testing.T) {
	for spec, want := range map[string]bool{"": true, " , ,": true, "example.com": false, " Acme.ORG , x.io": false} {
		if got := SignupIsPublic(spec); got != want {
			t.Errorf("SignupIsPublic(%q) = %v, want %v", spec, got, want)
		}
	}
}

// TestLoadDefaultEmbeddingDimensionsMatchesDefaultModel guards audit #12: a
// stock deploy uses the default ollama provider + nomic-embed-text (768-dim), so
// the default EMBEDDING_DIMENSIONS must be 768 or every write fails at insert.
func TestLoadDefaultEmbeddingDimensionsMatchesDefaultModel(t *testing.T) {
	orig, had := os.LookupEnv("EMBEDDING_DIMENSIONS")
	if err := os.Unsetenv("EMBEDDING_DIMENSIONS"); err != nil {
		t.Fatalf("unset env: %v", err)
	}
	t.Cleanup(func() {
		if had {
			_ = os.Setenv("EMBEDDING_DIMENSIONS", orig)
		}
	})
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.EmbeddingDimensions != 768 {
		t.Fatalf("default EMBEDDING_DIMENSIONS = %d, want 768 (nomic-embed-text)", cfg.EmbeddingDimensions)
	}
	if cfg.EmbeddingProvider != "ollama" {
		t.Fatalf("default EMBEDDING_PROVIDER = %q, want ollama", cfg.EmbeddingProvider)
	}
}

// TestLoadFailFastBounds guards the fail-fast contract of the numeric settings:
// an out-of-range value is rejected (no silent clamping), an in-range value is
// loaded unchanged, and an empty value falls back to the documented default.
func TestLoadFailFastBounds(t *testing.T) {
	cases := []struct {
		name    string
		env     string
		value   string // "" selects the default
		get     func(*Config) any
		want    any
		wantErr string
	}{
		{"mmr default", "MEMORY_MMR_LAMBDA", "", func(c *Config) any { return c.MMRLambda }, 0.5, ""},
		{"mmr 0.9", "MEMORY_MMR_LAMBDA", "0.9", func(c *Config) any { return c.MMRLambda }, 0.9, ""},
		{"mmr 1.0 disables MMR", "MEMORY_MMR_LAMBDA", "1.0", func(c *Config) any { return c.MMRLambda }, 1.0, ""},
		{"mmr zero", "MEMORY_MMR_LAMBDA", "0", nil, nil, "MEMORY_MMR_LAMBDA must be in (0, 1]"},
		{"mmr negative", "MEMORY_MMR_LAMBDA", "-0.5", nil, nil, "MEMORY_MMR_LAMBDA must be in (0, 1]"},
		{"mmr above 1", "MEMORY_MMR_LAMBDA", "1.5", nil, nil, "MEMORY_MMR_LAMBDA must be in (0, 1]"},

		{"snippet default", "MEMORY_SNIPPET_CHARS", "", func(c *Config) any { return c.SnippetChars }, 400, ""},
		{"snippet 800", "MEMORY_SNIPPET_CHARS", "800", func(c *Config) any { return c.SnippetChars }, 800, ""},
		{"snippet zero", "MEMORY_SNIPPET_CHARS", "0", nil, nil, "MEMORY_SNIPPET_CHARS must be > 0"},
		{"snippet negative", "MEMORY_SNIPPET_CHARS", "-1", nil, nil, "MEMORY_SNIPPET_CHARS must be > 0"},

		{"dimensions 1024", "EMBEDDING_DIMENSIONS", "1024", func(c *Config) any { return c.EmbeddingDimensions }, 1024, ""},
		{"dimensions zero", "EMBEDDING_DIMENSIONS", "0", nil, nil, "EMBEDDING_DIMENSIONS must be > 0"},
		{"dimensions negative", "EMBEDDING_DIMENSIONS", "-1", nil, nil, "EMBEDDING_DIMENSIONS must be > 0"},

		{"pool default", "MEMORY_CANDIDATE_POOL", "", func(c *Config) any { return c.CandidatePool }, 20, ""},
		{"pool min", "MEMORY_CANDIDATE_POOL", "1", func(c *Config) any { return c.CandidatePool }, 1, ""},
		{"pool max", "MEMORY_CANDIDATE_POOL", "1000", func(c *Config) any { return c.CandidatePool }, 1000, ""},
		{"pool zero", "MEMORY_CANDIDATE_POOL", "0", nil, nil, "MEMORY_CANDIDATE_POOL must be in [1, 1000]"},
		{"pool negative", "MEMORY_CANDIDATE_POOL", "-3", nil, nil, "MEMORY_CANDIDATE_POOL must be in [1, 1000]"},
		{"pool above max", "MEMORY_CANDIDATE_POOL", "100000", nil, nil, "MEMORY_CANDIDATE_POOL must be in [1, 1000]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(tc.env, tc.value) // empty value selects envDefault and masks ambient env
			cfg, err := Load()
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := tc.get(cfg); got != tc.want {
				t.Fatalf("%s loaded %v, want %v", tc.env, got, tc.want)
			}
		})
	}
}

// TestEmbeddingModelResolvesPerProvider verifies the model fingerprint used by
// the migration swap guard (audit #13/#16) tracks the active provider.
func TestEmbeddingModelResolvesPerProvider(t *testing.T) {
	cases := []struct {
		provider, want string
	}{
		{"ollama", "nomic-embed-text"},
		{"gcp", "text-embedding-005"},
		{"openai", "text-embedding-3-small"},
		{"aws", "amazon.titan-embed-text-v2:0"},
		{"fake", "fake"},
	}
	for _, tc := range cases {
		c := &Config{
			EmbeddingProvider: tc.provider,
			OllamaModel:       "nomic-embed-text",
			GCPModel:          "text-embedding-005",
			OpenAIModel:       "text-embedding-3-small",
			AWSModel:          "amazon.titan-embed-text-v2:0",
		}
		if got := c.EmbeddingModel(); got != tc.want {
			t.Errorf("provider %q: EmbeddingModel()=%q want %q", tc.provider, got, tc.want)
		}
	}
}

func TestLoadDBMaxOpenConns(t *testing.T) {
	t.Setenv("DB_MAX_OPEN_CONNS", "")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.DBMaxOpenConns != 10 {
		t.Fatalf("default pool = %d, want 10", cfg.DBMaxOpenConns)
	}

	t.Setenv("DB_MAX_OPEN_CONNS", "25")
	if cfg, err = Load(); err != nil || cfg.DBMaxOpenConns != 25 {
		t.Fatalf("pool = %v, err = %v, want 25", cfg, err)
	}

	t.Setenv("DB_MAX_OPEN_CONNS", "0")
	if _, err = Load(); err == nil {
		t.Fatal("expected error for DB_MAX_OPEN_CONNS=0")
	}
}
