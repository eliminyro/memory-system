package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"gorm.io/datatypes"

	apperr "github.com/eliminyro/memory-system/internal/errors"
	"github.com/eliminyro/memory-system/internal/models"
	"github.com/eliminyro/memory-system/internal/service"
	"github.com/eliminyro/memory-system/internal/wire"
)

const maxAdminFieldLen = 200

// --- Input types ---

type ListTenantsInput struct{}

type CreateTenantInput struct {
	Name       string `json:"name" jsonschema:"Tenant name (required, max 200 chars)"`
	OwnerEmail string `json:"owner_email,omitempty" jsonschema:"Owner email for a personal tenant; provisions its owner mapping. Ignored for shared."`
	Type       string `json:"type,omitempty" jsonschema:"Display-only type: personal or shared (default shared)"`
}

type UpdateTenantInput struct {
	TenantID           string   `json:"tenant_id" jsonschema:"Tenant UUID to update"`
	Name               *string  `json:"name,omitempty" jsonschema:"New tenant name (max 200 chars)"`
	Type               *string  `json:"type,omitempty" jsonschema:"Display-only type: personal or shared"`
	DuplicateGuard     *bool    `json:"duplicate_guard,omitempty" jsonschema:"Refuse store_memory on near-duplicate content (default false)"`
	DuplicateThreshold *float64 `json:"duplicate_threshold,omitempty" jsonschema:"Near-duplicate cutoff override, 0<v<=1; omit to inherit the global default"`
	CleanupScanEnabled *bool    `json:"cleanup_scan_enabled,omitempty" jsonschema:"Include this tenant in the nightly near-duplicate scan (default false)"`
	SelfServicePolicy  *string  `json:"self_service_policy,omitempty" jsonschema:"Self-service lock: open, admin_only, or inherit (clear the per-tenant override to the global default)"`
}

type DeleteTenantInput struct {
	TenantID string `json:"tenant_id" jsonschema:"Tenant UUID to delete"`
}

type CreateAPIKeyInput struct {
	TenantID      string  `json:"tenant_id" jsonschema:"Tenant UUID to create key for"`
	Label         string  `json:"label" jsonschema:"Key label (required, max 200 chars)"`
	SubjectID     *string `json:"subject_id,omitempty" jsonschema:"Optional user (tenant_users id) to bind the key to; must be a member of the tenant. Omit to use the tenant's single owner; a tenant with zero or several owners needs it. Non-admins always get their own user."`
	ExpiresInDays *int    `json:"expires_in_days,omitempty" jsonschema:"Optional TTL in days; omit for a key that never expires"`
}

type ListAPIKeysInput struct {
	TenantID string `json:"tenant_id" jsonschema:"Tenant UUID to list keys for"`
}

type RevokeAPIKeyInput struct {
	KeyID string `json:"key_id" jsonschema:"API key UUID to revoke"`
}

type RotateAPIKeyInput struct {
	KeyID      string `json:"key_id" jsonschema:"API key UUID to rotate; a replacement is issued and this one retired"`
	GraceHours *int   `json:"grace_hours,omitempty" jsonschema:"Optional grace window in hours during which the old key stays valid; omit to revoke it immediately"`
}

type GrantUserInput struct {
	Email    string `json:"email" jsonschema:"User email to grant tenant access to"`
	TenantID string `json:"tenant_id" jsonschema:"Tenant UUID to grant access on"`
	Role     string `json:"role,omitempty" jsonschema:"Role: member (default) or admin"`
}

type ListUsersInput struct {
	TenantID string `json:"tenant_id" jsonschema:"Tenant UUID to list user mappings for"`
}

type UpdateUserRoleInput struct {
	Email string `json:"email" jsonschema:"User email whose role to change"`
	Role  string `json:"role" jsonschema:"New role: member or admin"`
}

type RevokeUserInput struct {
	Email string `json:"email" jsonschema:"User email whose tenant access to revoke"`
}

type GetDocTypePoliciesInput struct{}

type SetDocTypePolicyInput struct {
	DocType           string          `json:"doc_type" jsonschema:"doc_type to edit (one of the fixed set: reference, project_state, audit, learning, preference, tool, journal, handoff)"`
	ExpirationAgeDays *int            `json:"expiration_age_days,omitempty" jsonschema:"Grace window in days before a prunable doc is swept (or a flagged doc archived); 0/null disables"`
	DuplicateGuard    *bool           `json:"duplicate_guard,omitempty" jsonschema:"Write-time near-duplicate check (requires write_mode=replace)"`
	CleanupScan       *bool           `json:"cleanup_scan,omitempty" jsonschema:"Include in the near-duplicate scanner"`
	LintStaleCheck    *bool           `json:"lint_stale_check,omitempty" jsonschema:"Report as stale in lint_memory"`
	Embed             *bool           `json:"embed,omitempty" jsonschema:"Generate embeddings on write"`
	DefaultSearch     *bool           `json:"default_search,omitempty" jsonschema:"Appear in unfiltered search (requires embed)"`
	Prunable          *bool           `json:"prunable,omitempty" jsonschema:"Retention may remove documents of this type"`
	WriteMode         *string         `json:"write_mode,omitempty" jsonschema:"replace | merge_sections | append_only"`
	SlugFormat        *string         `json:"slug_format,omitempty" jsonschema:"any | date | datetime | kebab"`
	Subcategory       *string         `json:"subcategory,omitempty" jsonschema:"optional | required | forbidden"`
	Rules             json.RawMessage `json:"rules,omitempty" jsonschema:"Structured/experimental rules as a JSON object (e.g. chain_previous)"`
}

// --- Registration ---

// toolSet registers admin tools on srv and records their names. A nil srv only
// collects the names, so the instructions can be built before the server exists.
type toolSet struct {
	srv   *mcpsdk.Server
	names []string
}

func addTool[In, Out any](ts *toolSet, t *mcpsdk.Tool, h mcpsdk.ToolHandlerFor[In, Out]) {
	ts.names = append(ts.names, t.Name)
	if ts.srv != nil {
		mcpsdk.AddTool(ts.srv, t, h)
	}
}

func (s *Server) registerAdminTools(ts *toolSet) {
	addTool(ts, &mcpsdk.Tool{
		Name:        "list_tenants",
		Description: "List all tenants. Admin only.",
	}, s.ListTenants)

	addTool(ts, &mcpsdk.Tool{
		Name:        "create_tenant",
		Description: "Create a new tenant. Admin only.",
	}, s.CreateTenant)

	addTool(ts, &mcpsdk.Tool{
		Name:        "update_tenant",
		Description: "Update an existing tenant: name, type (personal/shared), the feature toggles (duplicate_guard, cleanup_scan_enabled), and self_service_policy (open/admin_only/inherit). Admin only.",
	}, s.UpdateTenant)

	addTool(ts, &mcpsdk.Tool{
		Name:        "get_doc_type_policies",
		Description: "List the per-doc_type policy rows and their resolved effective values (NULLs on a row mark inherited values). Instance admin only.",
	}, s.GetDocTypePolicies)

	addTool(ts, &mcpsdk.Tool{
		Name:        "set_doc_type_policy",
		Description: "Write one doc_type policy row (curation, embed/search, write_mode, identity rules). NULL fields inherit from reference. Validated against the merged result; applies instance-wide immediately. Instance admin only.",
	}, s.SetDocTypePolicy)

	addTool(ts, &mcpsdk.Tool{
		Name:        "delete_tenant",
		Description: "Delete a tenant. Cannot delete the bootstrap tenant. Admin only.",
	}, s.DeleteTenant)

	addTool(ts, &mcpsdk.Tool{
		Name:        "create_api_key",
		Description: "Create an API key for a tenant. Returns the plaintext key (shown only once). Admin only.",
	}, s.CreateAPIKey)

	addTool(ts, &mcpsdk.Tool{
		Name:        "list_api_keys",
		Description: "List API keys for a tenant. Admin only.",
	}, s.ListAPIKeys)

	addTool(ts, &mcpsdk.Tool{
		Name:        "revoke_api_key",
		Description: "Revoke an API key. Admin only.",
	}, s.RevokeAPIKey)

	addTool(ts, &mcpsdk.Tool{
		Name:        "rotate_api_key",
		Description: "Rotate an API key: issue a replacement and retire the predecessor (immediately, or after an optional grace window). Returns the new plaintext key once. Admin only.",
	}, s.RotateAPIKey)

	addTool(ts, &mcpsdk.Tool{
		Name:        "grant_user",
		Description: "Grant a human email access to a tenant with a role (member/admin). Admin only.",
	}, s.GrantUser)

	addTool(ts, &mcpsdk.Tool{
		Name:        "list_users",
		Description: "List the email->tenant user mappings for a tenant. Admin only.",
	}, s.ListUsers)

	addTool(ts, &mcpsdk.Tool{
		Name:        "update_user_role",
		Description: "Change a user's role (member/admin). Admin only.",
	}, s.UpdateUserRole)

	addTool(ts, &mcpsdk.Tool{
		Name:        "revoke_user",
		Description: "Revoke a user's tenant access by email. Admin only.",
	}, s.RevokeUser)
}

// --- Handlers ---

func (s *Server) ListTenants(ctx context.Context, _ *mcpsdk.CallToolRequest, _ ListTenantsInput) (*mcpsdk.CallToolResult, any, error) {
	tenants, err := s.memory.ListTenants(ctx)
	if err != nil {
		return handleAdminError(err)
	}
	return jsonResult(wire.List(tenants)), nil, nil
}

func (s *Server) CreateTenant(ctx context.Context, _ *mcpsdk.CallToolRequest, input CreateTenantInput) (*mcpsdk.CallToolResult, any, error) {
	if input.Name == "" || len(input.Name) > maxAdminFieldLen {
		return errorResult("name is required and must be <= 200 characters"), nil, nil
	}
	if input.Type == models.TenantTypePersonal && input.OwnerEmail == "" {
		return errorResult("owner_email is required for a personal tenant"), nil, nil
	}
	// input.Type is passed unconditionally; the service treats "" as the default
	// (shared) and owns type validation — nothing is reimplemented here.
	tenant, err := s.memory.CreateTenant(ctx, input.Name, input.OwnerEmail, input.Type)
	if err != nil {
		return handleAdminError(err)
	}
	return jsonResult(tenant), nil, nil
}

func (s *Server) UpdateTenant(ctx context.Context, _ *mcpsdk.CallToolRequest, input UpdateTenantInput) (*mcpsdk.CallToolResult, any, error) {
	id, err := uuid.Parse(input.TenantID)
	if err != nil {
		return errorResult("invalid tenant_id: " + err.Error()), nil, nil
	}
	if input.Name != nil && len(*input.Name) > maxAdminFieldLen {
		return errorResult("name must be <= 200 characters"), nil, nil
	}
	tenant, err := s.memory.UpdateTenant(ctx, id, service.UpdateTenantFields{
		Name:               input.Name,
		Type:               input.Type,
		DuplicateGuard:     input.DuplicateGuard,
		DuplicateThreshold: input.DuplicateThreshold,
		CleanupScanEnabled: input.CleanupScanEnabled,
		SelfServicePolicy:  input.SelfServicePolicy,
	})
	if err != nil {
		return handleAdminError(err)
	}
	return jsonResult(tenant), nil, nil
}

func (s *Server) DeleteTenant(ctx context.Context, _ *mcpsdk.CallToolRequest, input DeleteTenantInput) (*mcpsdk.CallToolResult, any, error) {
	id, err := uuid.Parse(input.TenantID)
	if err != nil {
		return errorResult("invalid tenant_id: " + err.Error()), nil, nil
	}
	if err := s.memory.DeleteTenant(ctx, id); err != nil {
		return handleAdminError(err)
	}
	return jsonResult(map[string]string{"status": "deleted"}), nil, nil
}

func (s *Server) CreateAPIKey(ctx context.Context, _ *mcpsdk.CallToolRequest, input CreateAPIKeyInput) (*mcpsdk.CallToolResult, any, error) {
	tenantID, err := uuid.Parse(input.TenantID)
	if err != nil {
		return errorResult("invalid tenant_id: " + err.Error()), nil, nil
	}
	if input.Label == "" || len(input.Label) > maxAdminFieldLen {
		return errorResult("label is required and must be <= 200 characters"), nil, nil
	}
	var expiresAt *time.Time
	if input.ExpiresInDays != nil {
		if *input.ExpiresInDays <= 0 {
			return errorResult("expires_in_days must be > 0 when set"), nil, nil
		}
		t := time.Now().Add(time.Duration(*input.ExpiresInDays) * 24 * time.Hour)
		expiresAt = &t
	}
	plaintext, key, err := s.memory.CreateAPIKey(ctx, tenantID, input.Label, input.SubjectID, expiresAt)
	if err != nil {
		return handleAdminError(err)
	}
	return keyIssueResult(plaintext, key), nil, nil
}

func (s *Server) ListAPIKeys(ctx context.Context, _ *mcpsdk.CallToolRequest, input ListAPIKeysInput) (*mcpsdk.CallToolResult, any, error) {
	tenantID, err := uuid.Parse(input.TenantID)
	if err != nil {
		return errorResult("invalid tenant_id: " + err.Error()), nil, nil
	}
	keys, err := s.memory.ListAPIKeys(ctx, tenantID)
	if err != nil {
		return handleAdminError(err)
	}
	return jsonResult(wire.List(keys)), nil, nil
}

func (s *Server) RevokeAPIKey(ctx context.Context, _ *mcpsdk.CallToolRequest, input RevokeAPIKeyInput) (*mcpsdk.CallToolResult, any, error) {
	id, err := uuid.Parse(input.KeyID)
	if err != nil {
		return errorResult("invalid key_id: " + err.Error()), nil, nil
	}
	if err := s.memory.RevokeAPIKey(ctx, id); err != nil {
		return handleAdminError(err)
	}
	return jsonResult(map[string]string{"status": "revoked"}), nil, nil
}

func (s *Server) RotateAPIKey(ctx context.Context, _ *mcpsdk.CallToolRequest, input RotateAPIKeyInput) (*mcpsdk.CallToolResult, any, error) {
	id, err := uuid.Parse(input.KeyID)
	if err != nil {
		return errorResult("invalid key_id: " + err.Error()), nil, nil
	}
	var grace time.Duration
	if input.GraceHours != nil {
		if *input.GraceHours < 0 {
			return errorResult("grace_hours must be >= 0"), nil, nil
		}
		grace = time.Duration(*input.GraceHours) * time.Hour
	}
	plaintext, key, err := s.memory.RotateAPIKey(ctx, id, grace)
	if err != nil {
		return handleAdminError(err)
	}
	return keyIssueResult(plaintext, key), nil, nil
}

func (s *Server) GrantUser(ctx context.Context, _ *mcpsdk.CallToolRequest, input GrantUserInput) (*mcpsdk.CallToolResult, any, error) {
	tenantID, err := uuid.Parse(input.TenantID)
	if err != nil {
		return errorResult("invalid tenant_id: " + err.Error()), nil, nil
	}
	if input.Email == "" || len(input.Email) > maxAdminFieldLen {
		return errorResult("email is required and must be <= 200 characters"), nil, nil
	}
	tu, err := s.memory.GrantTenantUser(ctx, input.Email, tenantID, input.Role)
	if err != nil {
		return handleAdminError(err)
	}
	return jsonResult(tu), nil, nil
}

func (s *Server) ListUsers(ctx context.Context, _ *mcpsdk.CallToolRequest, input ListUsersInput) (*mcpsdk.CallToolResult, any, error) {
	tenantID, err := uuid.Parse(input.TenantID)
	if err != nil {
		return errorResult("invalid tenant_id: " + err.Error()), nil, nil
	}
	users, err := s.memory.ListTenantUsers(ctx, tenantID)
	if err != nil {
		return handleAdminError(err)
	}
	return jsonResult(wire.List(users)), nil, nil
}

func (s *Server) UpdateUserRole(ctx context.Context, _ *mcpsdk.CallToolRequest, input UpdateUserRoleInput) (*mcpsdk.CallToolResult, any, error) {
	if input.Email == "" {
		return errorResult("email is required"), nil, nil
	}
	tu, err := s.memory.UpdateTenantUserRole(ctx, input.Email, input.Role)
	if err != nil {
		return handleAdminError(err)
	}
	return jsonResult(tu), nil, nil
}

func (s *Server) RevokeUser(ctx context.Context, _ *mcpsdk.CallToolRequest, input RevokeUserInput) (*mcpsdk.CallToolResult, any, error) {
	if input.Email == "" {
		return errorResult("email is required"), nil, nil
	}
	if err := s.memory.RevokeTenantUser(ctx, input.Email); err != nil {
		return handleAdminError(err)
	}
	return jsonResult(map[string]string{"status": "revoked"}), nil, nil
}

// toolErr maps a service error to an MCP tool result: the safe sentinels
// (ErrNotFound / ErrForbidden / ErrInvalidInput) become a clean errorResult
// (isError tool result; the message starts "not found", "forbidden" or
// "invalid input", mirroring the HTTP surface's writeErr 404/403/400). Anything else is
// logged server-side and returned as a generic "<prefix>: internal error"
// isError result — never a returned Go error carrying the raw message. This
// mirrors HTTP writeErr's {"error":"internal error"}: because the go-sdk
// surfaces a handler's returned error by marshaling err.Error() into the tool
// result's TextContent (with a nil transport error), returning a Go error here
// would leak the wrapped internal message (SQL/driver/endpoint text) to the
// client. Returning a generic errorResult keeps the raw message off the wire
// regardless of SDK surfacing.
func toolErr(prefix string, err error) (*mcpsdk.CallToolResult, any, error) {
	if errors.Is(err, apperr.ErrInvalidInput) || errors.Is(err, apperr.ErrNotFound) || errors.Is(err, apperr.ErrForbidden) {
		return errorResult(err.Error()), nil, nil
	}
	slog.Default().Error("mcp tool internal error", "prefix", prefix, "error", err)
	return errorResult(prefix + ": internal error"), nil, nil
}

func (s *Server) GetDocTypePolicies(ctx context.Context, _ *mcpsdk.CallToolRequest, _ GetDocTypePoliciesInput) (*mcpsdk.CallToolResult, any, error) {
	rows, eff, err := s.memory.ListDocTypePolicies(ctx)
	if err != nil {
		return handleAdminError(err)
	}
	return jsonResult(map[string]any{"rows": wire.List(rows), "effective": eff}), nil, nil
}

func (s *Server) SetDocTypePolicy(ctx context.Context, _ *mcpsdk.CallToolRequest, input SetDocTypePolicyInput) (*mcpsdk.CallToolResult, any, error) {
	row := models.DocTypePolicy{
		DocType:           input.DocType,
		ExpirationAgeDays: input.ExpirationAgeDays,
		DuplicateGuard:    input.DuplicateGuard,
		CleanupScan:       input.CleanupScan,
		LintStaleCheck:    input.LintStaleCheck,
		Embed:             input.Embed,
		DefaultSearch:     input.DefaultSearch,
		Prunable:          input.Prunable,
		WriteMode:         writeModePtr(input.WriteMode),
		SlugFormat:        slugFormatPtr(input.SlugFormat),
		Subcategory:       subcategoryPtr(input.Subcategory),
	}
	if len(input.Rules) > 0 {
		row.Rules = datatypes.JSON(input.Rules)
	}
	if err := s.memory.SetDocTypePolicy(ctx, row); err != nil {
		return handleAdminError(err)
	}
	return jsonResult(map[string]any{"status": "ok", "doc_type": input.DocType}), nil, nil
}

func writeModePtr(s *string) *models.WriteMode {
	if s == nil {
		return nil
	}
	w := models.WriteMode(*s)
	return &w
}

func slugFormatPtr(s *string) *models.SlugFormat {
	if s == nil {
		return nil
	}
	f := models.SlugFormat(*s)
	return &f
}

func subcategoryPtr(s *string) *models.SubcategoryRule {
	if s == nil {
		return nil
	}
	r := models.SubcategoryRule(*s)
	return &r
}

// handleAdminError is the admin/ACL handlers' error mapper: toolErr under the
// shared "admin operation" prefix.
func handleAdminError(err error) (*mcpsdk.CallToolResult, any, error) {
	return toolErr("admin operation", err)
}

// keyIssueResult is the one-time key-issue MCP payload shared by CreateAPIKey
// and RotateAPIKey: plaintext (shown once) plus non-secret metadata, including
// expires_at. Single projection so the two handlers can't drift (R19). Mirrors
// the HTTP keyIssueResponse shape.
func keyIssueResult(plaintext string, key *models.APIKey) *mcpsdk.CallToolResult {
	return jsonResult(map[string]any{
		"id":         key.ID,
		"tenant_id":  key.TenantID,
		"label":      key.Label,
		"prefix":     key.Prefix,
		"key":        plaintext,
		"expires_at": key.ExpiresAt,
	})
}
