package users

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blurt/team-server/internal/config"
	icrypto "github.com/blurt/team-server/internal/crypto"
	"github.com/blurt/team-server/internal/httpx"
)

// ErrInvalidPreference is returned when a user preference value fails validation.
var ErrInvalidPreference = errors.New("invalid preference")

// Structure quality tiers for structured dictation formatting (structure / structure_light).
const (
	StructureLevelStandard = "standard"
	StructureLevelHigh     = "high"

	defaultStructureHighModelFallback = "qwen3.8-max"
)

// ParseStructureLevel validates and normalizes an explicit structure_level input.
func ParseStructureLevel(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case StructureLevelStandard:
		return StructureLevelStandard, true
	case StructureLevelHigh:
		return StructureLevelHigh, true
	default:
		return "", false
	}
}

// NormalizeStructureLevel returns a valid structure_level, defaulting empty/unknown values to standard.
func NormalizeStructureLevel(raw string) string {
	if level, ok := ParseStructureLevel(raw); ok {
		return level
	}
	return StructureLevelStandard
}

// UserPreferences holds member-configurable dictation preferences stored on the users row.
type UserPreferences struct {
	StructureLevel string `json:"structure_level"`
}

// UpdateUserPreferencesInput updates member-configurable dictation preferences.
type UpdateUserPreferencesInput struct {
	StructureLevel *string `json:"structure_level"`
}

// UserRow is the full user record including quota usage.
type UserRow struct {
	ID              uuid.UUID `json:"id"`
	OIDCIssuer      string    `json:"oidc_issuer"`
	OIDCSub         string    `json:"oidc_sub"`
	Email           string    `json:"email"`
	DisplayName     string    `json:"display_name"`
	AvatarURL       string    `json:"avatar_url"`
	Role            string    `json:"role"`
	Status          string    `json:"status"`
	StructureLevel  string    `json:"structure_level"`
	TokenLimit      int64     `json:"token_limit"`
	TokenUsed       int64     `json:"token_used"`
	ASRSecondsLimit int64     `json:"asr_seconds_limit"`
	ASRSecondsUsed  int64     `json:"asr_seconds_used"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// TeamMember is the lightweight directory entry returned to all signed-in members.
type TeamMember struct {
	ID          uuid.UUID `json:"id"`
	Email       string    `json:"email"`
	DisplayName string    `json:"display_name"`
	AvatarURL   string    `json:"avatar_url"`
	Role        string    `json:"role"`
}

// ModelOption describes one server-approved Bailian model exposed to clients.
type ModelOption struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Capabilities []string `json:"capabilities"` // "asr", "polish", "translate", "vision"
	DefaultFor   []string `json:"default_for,omitempty"`
}

// ProviderSettings stores the Bailian (DashScope) provider configuration.
type ProviderSettings struct {
	Provider             string        `json:"provider"`
	BaseURL              string        `json:"base_url"`
	APIKey               string        `json:"-"` // decrypted in memory only
	HasAPIKey            bool          `json:"has_api_key"`
	DefaultASR           string        `json:"default_asr"`
	DefaultText          string        `json:"default_text"`
	DefaultStructureHigh string        `json:"default_structure_high"`
	DefaultVision        string        `json:"default_vision"`
	Models               []ModelOption `json:"models"`
	UpdatedAt            time.Time     `json:"updated_at"`
}

type storedModelsJSON struct {
	DefaultASR           string        `json:"default_asr"`
	DefaultText          string        `json:"default_text"`
	DefaultStructureHigh string        `json:"default_structure_high,omitempty"`
	DefaultVision        string        `json:"default_vision"`
	Models               []ModelOption `json:"models"`
}

// UsageLedgerRow represents one metered model invocation (user_id is nil for background system jobs).
type UsageLedgerRow struct {
	ID               string     `json:"id"`
	UserID           *uuid.UUID `json:"user_id,omitempty"`
	UserEmail        string     `json:"user_email,omitempty"`
	UserDisplayName  string     `json:"user_display_name,omitempty"`
	Model            string     `json:"model"`
	JobType          string     `json:"job_type"`
	PromptTokens     int64      `json:"prompt_tokens"`
	CompletionTokens int64      `json:"completion_tokens"`
	TotalTokens      int64      `json:"total_tokens"`
	ASRSeconds       int64      `json:"asr_seconds"`
	TakeID           string     `json:"take_id"`
	CreatedAt        time.Time  `json:"created_at"`
}

// UsageLedgerFilter defines pagination and filtering parameters for admin usage queries.
type UsageLedgerFilter struct {
	Page       int
	PageSize   int
	UserID     *uuid.UUID
	SystemOnly bool
	JobType    string
	Model      string
	From       *time.Time
	To         *time.Time
}

// Service manages users, quotas, Bailian provider settings, and usage reporting.
type Service struct {
	cfg  *config.Config
	pool *pgxpool.Pool
}

// NewService creates a users service.
func NewService(cfg *config.Config, pool *pgxpool.Pool) *Service {
	return &Service{cfg: cfg, pool: pool}
}

// GetUser fetches a user with quota balances and dictation preferences.
func (s *Service) GetUser(ctx context.Context, id uuid.UUID) (*UserRow, error) {
	var u UserRow
	err := s.pool.QueryRow(ctx, `
		SELECT id, oidc_issuer, oidc_sub, email, display_name, avatar_url, role, status, structure_level,
		       token_limit, token_used, asr_seconds_limit, asr_seconds_used, created_at, updated_at
		FROM users WHERE id = $1
	`, id).Scan(
		&u.ID, &u.OIDCIssuer, &u.OIDCSub, &u.Email, &u.DisplayName, &u.AvatarURL, &u.Role, &u.Status, &u.StructureLevel,
		&u.TokenLimit, &u.TokenUsed, &u.ASRSecondsLimit, &u.ASRSecondsUsed, &u.CreatedAt, &u.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	u.StructureLevel = NormalizeStructureLevel(u.StructureLevel)
	return &u, nil
}

// UpdateUserPreferences updates a member's personal dictation preferences.
func (s *Service) UpdateUserPreferences(ctx context.Context, id uuid.UUID, in UpdateUserPreferencesInput) (*UserPreferences, error) {
	if in.StructureLevel == nil {
		return nil, fmt.Errorf("%w: structure_level is required", ErrInvalidPreference)
	}
	level, ok := ParseStructureLevel(*in.StructureLevel)
	if !ok {
		return nil, fmt.Errorf("%w: structure_level must be standard or high", ErrInvalidPreference)
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE users
		SET structure_level = $2, updated_at = now()
		WHERE id = $1
	`, id, level)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, pgx.ErrNoRows
	}
	return &UserPreferences{StructureLevel: level}, nil
}

// ListUsers lists all users for the admin portal.
func (s *Service) ListUsers(ctx context.Context) ([]UserRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, oidc_issuer, oidc_sub, email, display_name, avatar_url, role, status, structure_level,
		       token_limit, token_used, asr_seconds_limit, asr_seconds_used, created_at, updated_at
		FROM users ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UserRow, 0)
	for rows.Next() {
		var u UserRow
		if err := rows.Scan(
			&u.ID, &u.OIDCIssuer, &u.OIDCSub, &u.Email, &u.DisplayName, &u.AvatarURL, &u.Role, &u.Status, &u.StructureLevel,
			&u.TokenLimit, &u.TokenUsed, &u.ASRSecondsLimit, &u.ASRSecondsUsed, &u.CreatedAt, &u.UpdatedAt,
		); err != nil {
			return nil, err
		}
		u.StructureLevel = NormalizeStructureLevel(u.StructureLevel)
		out = append(out, u)
	}
	return out, rows.Err()
}

// ListTeamMembers returns active members for share pickers.
func (s *Service) ListTeamMembers(ctx context.Context) ([]TeamMember, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, email, display_name, avatar_url, role
		FROM users WHERE status = 'active'
		ORDER BY display_name ASC, email ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TeamMember, 0)
	for rows.Next() {
		var m TeamMember
		if err := rows.Scan(&m.ID, &m.Email, &m.DisplayName, &m.AvatarURL, &m.Role); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// AdminUpdateUserInput updates user role, status, or quota caps.
type AdminUpdateUserInput struct {
	Role            *string `json:"role,omitempty"`
	Status          *string `json:"status,omitempty"`
	TokenLimit      *int64  `json:"token_limit,omitempty"`
	ASRSecondsLimit *int64  `json:"asr_seconds_limit,omitempty"`
}

// UpdateUser applies admin updates to a user's role, status, or quotas.
func (s *Service) UpdateUser(ctx context.Context, id uuid.UUID, in AdminUpdateUserInput) (*UserRow, error) {
	u, err := s.GetUser(ctx, id)
	if err != nil {
		return nil, err
	}
	if in.Role != nil {
		if *in.Role != "admin" && *in.Role != "member" {
			return nil, errors.New("role must be admin or member")
		}
		u.Role = *in.Role
	}
	if in.Status != nil {
		if *in.Status != "active" && *in.Status != "disabled" {
			return nil, errors.New("status must be active or disabled")
		}
		u.Status = *in.Status
	}
	if in.TokenLimit != nil {
		if *in.TokenLimit < 0 {
			return nil, errors.New("token_limit must be >= 0")
		}
		u.TokenLimit = *in.TokenLimit
	}
	if in.ASRSecondsLimit != nil {
		if *in.ASRSecondsLimit < 0 {
			return nil, errors.New("asr_seconds_limit must be >= 0")
		}
		u.ASRSecondsLimit = *in.ASRSecondsLimit
	}

	_, err = s.pool.Exec(ctx, `
		UPDATE users
		SET role = $2, status = $3, token_limit = $4, asr_seconds_limit = $5, updated_at = now()
		WHERE id = $1
	`, u.ID, u.Role, u.Status, u.TokenLimit, u.ASRSecondsLimit)
	if err != nil {
		return nil, err
	}
	return s.GetUser(ctx, id)
}

// DefaultProviderSettings returns the out-of-the-box Bailian configuration from environment variables.
func (s *Service) DefaultProviderSettings() *ProviderSettings {
	structureHigh := firstOr(s.cfg.DefaultStructureHighModel, defaultStructureHighModelFallback)
	models := []ModelOption{
		{
			ID:           s.cfg.DefaultASRModel,
			Name:         "Qwen3-ASR Flash",
			Capabilities: []string{"asr"},
			DefaultFor:   []string{"asr"},
		},
		{
			ID:           s.cfg.DefaultTextModel,
			Name:         "DeepSeek V4.1 Flash",
			Capabilities: []string{"polish", "translate"},
			DefaultFor:   []string{"polish", "translate"},
		},
	}
	if structureHigh != "" && structureHigh != s.cfg.DefaultTextModel {
		models = append(models, ModelOption{
			ID:           structureHigh,
			Name:         "Qwen3.8 Max",
			Capabilities: []string{"polish"},
			DefaultFor:   []string{"structure_high"},
		})
	}
	models = append(models, ModelOption{
		ID:           s.cfg.DefaultVisionModel,
		Name:         "Qwen3.6 Flash (Vision)",
		Capabilities: []string{"vision"},
		DefaultFor:   []string{"vision"},
	})
	return &ProviderSettings{
		Provider:             "dashscope",
		BaseURL:              s.cfg.DashScopeBaseURL,
		APIKey:               s.cfg.DashScopeAPIKey,
		HasAPIKey:            s.cfg.DashScopeAPIKey != "",
		DefaultASR:           s.cfg.DefaultASRModel,
		DefaultText:          s.cfg.DefaultTextModel,
		DefaultStructureHigh: structureHigh,
		DefaultVision:        s.cfg.DefaultVisionModel,
		Models:               models,
	}
}

// GetProviderSettings loads the Bailian provider configuration from DB, falling back to env defaults.
func (s *Service) GetProviderSettings(ctx context.Context) (*ProviderSettings, error) {
	def := s.DefaultProviderSettings()
	var baseURL, encKey string
	var rawModels []byte
	var updatedAt time.Time

	err := s.pool.QueryRow(ctx, `
		SELECT base_url, api_key_encrypted, models_json, updated_at
		FROM provider_configs WHERE provider = 'dashscope'
	`).Scan(&baseURL, &encKey, &rawModels, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return def, nil
	}
	if err != nil {
		return nil, err
	}

	out := *def
	if strings.TrimSpace(baseURL) != "" {
		out.BaseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	}
	if encKey != "" {
		dec, err := icrypto.OpenBox(s.cfg.EncryptionKey, encKey)
		if err != nil {
			return nil, fmt.Errorf("decrypt dashscope api key: %w", err)
		}
		out.APIKey = dec
		out.HasAPIKey = dec != ""
	}
	if len(rawModels) > 0 {
		var m storedModelsJSON
		if err := json.Unmarshal(rawModels, &m); err == nil {
			if m.DefaultASR != "" {
				out.DefaultASR = m.DefaultASR
			}
			if m.DefaultText != "" {
				out.DefaultText = m.DefaultText
			}
			if m.DefaultStructureHigh != "" {
				out.DefaultStructureHigh = m.DefaultStructureHigh
			}
			if m.DefaultVision != "" {
				out.DefaultVision = m.DefaultVision
			}
			if len(m.Models) > 0 {
				out.Models = m.Models
			}
		}
	}
	out.UpdatedAt = updatedAt
	return &out, nil
}

// UpdateProviderInput updates the stored Bailian provider configuration.
type UpdateProviderInput struct {
	BaseURL              string        `json:"base_url"`
	APIKey               *string       `json:"api_key,omitempty"` // nil = keep existing
	DefaultASR           string        `json:"default_asr"`
	DefaultText          string        `json:"default_text"`
	DefaultStructureHigh string        `json:"default_structure_high"`
	DefaultVision        string        `json:"default_vision"`
	Models               []ModelOption `json:"models,omitempty"`
}

// UpdateProviderSettings saves updated Bailian provider settings with AES-256-GCM key encryption.
func (s *Service) UpdateProviderSettings(ctx context.Context, adminID uuid.UUID, in UpdateProviderInput) (*ProviderSettings, error) {
	cur, err := s.GetProviderSettings(ctx)
	if err != nil {
		return nil, err
	}
	baseURL := strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
	if baseURL == "" {
		baseURL = cur.BaseURL
	}
	apiKey := cur.APIKey
	if in.APIKey != nil && strings.TrimSpace(*in.APIKey) != "" {
		apiKey = strings.TrimSpace(*in.APIKey)
	}
	encKey, err := icrypto.SealBox(s.cfg.EncryptionKey, apiKey)
	if err != nil {
		return nil, err
	}
	models := storedModelsJSON{
		DefaultASR:           firstOr(in.DefaultASR, cur.DefaultASR),
		DefaultText:          firstOr(in.DefaultText, cur.DefaultText),
		DefaultStructureHigh: firstOr(in.DefaultStructureHigh, cur.DefaultStructureHigh),
		DefaultVision:        firstOr(in.DefaultVision, cur.DefaultVision),
		Models:               cur.Models,
	}
	if len(in.Models) > 0 {
		models.Models = in.Models
	}
	modelsBytes, err := json.Marshal(models)
	if err != nil {
		return nil, err
	}

	_, err = s.pool.Exec(ctx, `
		INSERT INTO provider_configs (provider, base_url, api_key_encrypted, models_json, updated_by, updated_at)
		VALUES ('dashscope', $1, $2, $3, $4, now())
		ON CONFLICT (provider) DO UPDATE SET
			base_url = EXCLUDED.base_url,
			api_key_encrypted = EXCLUDED.api_key_encrypted,
			models_json = EXCLUDED.models_json,
			updated_by = EXCLUDED.updated_by,
			updated_at = now()
	`, baseURL, encKey, modelsBytes, adminID)
	if err != nil {
		return nil, err
	}
	return s.GetProviderSettings(ctx)
}

// IsModelAllowed verifies a requested model ID is in the enabled Bailian catalog.
func (p *ProviderSettings) IsModelAllowed(model string) bool {
	if model == "" {
		return false
	}
	if model == p.DefaultASR || model == p.DefaultText || model == p.DefaultStructureHigh || model == p.DefaultVision {
		return true
	}
	for _, m := range p.Models {
		if m.ID == model {
			return true
		}
	}
	return false
}

// RecordSystemUsage logs background system model consumption without deducting any member's personal quota.
func (s *Service) RecordSystemUsage(ctx context.Context, userID *uuid.UUID, model, jobType, takeID string, promptTokens, completionTokens, totalTokens int64) error {
	if totalTokens == 0 && (promptTokens > 0 || completionTokens > 0) {
		totalTokens = promptTokens + completionTokens
	}
	if strings.TrimSpace(jobType) == "" {
		jobType = "memory"
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO usage_ledger (id, user_id, model, job_type, prompt_tokens, completion_tokens, total_tokens, asr_seconds, take_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 0, $8)
	`, httpx.NewULID(), userID, strings.TrimSpace(model), jobType, promptTokens, completionTokens, totalTokens, strings.TrimSpace(takeID))
	return err
}

// ListUsageLedger returns recent usage ledger entries.
func (s *Service) ListUsageLedger(ctx context.Context, userID *uuid.UUID, limit int) ([]UsageLedgerRow, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, _, err := s.ListUsageLedgerPaged(ctx, UsageLedgerFilter{
		Page:     1,
		PageSize: limit,
		UserID:   userID,
	})
	return rows, err
}

// ListUsageLedgerPaged returns paginated usage ledger rows and the total matching count.
func (s *Service) ListUsageLedgerPaged(ctx context.Context, f UsageLedgerFilter) ([]UsageLedgerRow, int64, error) {
	page := f.Page
	if page <= 0 {
		page = 1
	}
	pageSize := f.PageSize
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 500 {
		pageSize = 500
	}

	args := make([]any, 0, 8)
	conds := []string{"1=1"}
	if f.SystemOnly {
		conds = append(conds, "l.user_id IS NULL")
	} else if f.UserID != nil {
		args = append(args, *f.UserID)
		conds = append(conds, fmt.Sprintf("l.user_id = $%d", len(args)))
	}
	if jt := strings.TrimSpace(f.JobType); jt != "" {
		args = append(args, jt)
		conds = append(conds, fmt.Sprintf("l.job_type = $%d", len(args)))
	}
	if m := strings.TrimSpace(f.Model); m != "" {
		args = append(args, "%"+m+"%")
		conds = append(conds, fmt.Sprintf("l.model ILIKE $%d", len(args)))
	}
	if f.From != nil {
		args = append(args, *f.From)
		conds = append(conds, fmt.Sprintf("l.created_at >= $%d", len(args)))
	}
	if f.To != nil {
		args = append(args, *f.To)
		conds = append(conds, fmt.Sprintf("l.created_at <= $%d", len(args)))
	}
	whereClause := strings.Join(conds, " AND ")

	var total int64
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM usage_ledger l WHERE `+whereClause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	offset := (page - 1) * pageSize
	queryArgs := append(append([]any{}, args...), pageSize, offset)
	query := fmt.Sprintf(`
		SELECT l.id, l.user_id, COALESCE(u.email, ''), COALESCE(u.display_name, ''), l.model, l.job_type,
		       l.prompt_tokens, l.completion_tokens, l.total_tokens, l.asr_seconds, l.take_id, l.created_at
		FROM usage_ledger l
		LEFT JOIN users u ON u.id = l.user_id
		WHERE %s
		ORDER BY l.created_at DESC
		LIMIT $%d OFFSET $%d
	`, whereClause, len(args)+1, len(args)+2)

	rows, err := s.pool.Query(ctx, query, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]UsageLedgerRow, 0)
	for rows.Next() {
		var r UsageLedgerRow
		if err := rows.Scan(
			&r.ID, &r.UserID, &r.UserEmail, &r.UserDisplayName, &r.Model, &r.JobType,
			&r.PromptTokens, &r.CompletionTokens, &r.TotalTokens, &r.ASRSeconds, &r.TakeID, &r.CreatedAt,
		); err != nil {
			return nil, 0, err
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

func firstOr(v, fallback string) string {
	if t := strings.TrimSpace(v); t != "" {
		return t
	}
	return fallback
}
