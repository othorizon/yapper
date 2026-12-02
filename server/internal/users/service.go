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
)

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
	Provider      string        `json:"provider"`
	BaseURL       string        `json:"base_url"`
	APIKey        string        `json:"-"` // decrypted in memory only
	HasAPIKey     bool          `json:"has_api_key"`
	DefaultASR    string        `json:"default_asr"`
	DefaultText   string        `json:"default_text"`
	DefaultVision string        `json:"default_vision"`
	Models        []ModelOption `json:"models"`
	UpdatedAt     time.Time     `json:"updated_at"`
}

type storedModelsJSON struct {
	DefaultASR    string        `json:"default_asr"`
	DefaultText   string        `json:"default_text"`
	DefaultVision string        `json:"default_vision"`
	Models        []ModelOption `json:"models"`
}

// UsageLedgerRow represents one metered model invocation.
type UsageLedgerRow struct {
	ID               string    `json:"id"`
	UserID           uuid.UUID `json:"user_id"`
	UserEmail        string    `json:"user_email,omitempty"`
	UserDisplayName  string    `json:"user_display_name,omitempty"`
	Model            string    `json:"model"`
	JobType          string    `json:"job_type"`
	PromptTokens     int64     `json:"prompt_tokens"`
	CompletionTokens int64     `json:"completion_tokens"`
	TotalTokens      int64     `json:"total_tokens"`
	ASRSeconds       int64     `json:"asr_seconds"`
	TakeID           string    `json:"take_id"`
	CreatedAt        time.Time `json:"created_at"`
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

// GetUser fetches a user with quota balances.
func (s *Service) GetUser(ctx context.Context, id uuid.UUID) (*UserRow, error) {
	var u UserRow
	err := s.pool.QueryRow(ctx, `
		SELECT id, oidc_issuer, oidc_sub, email, display_name, avatar_url, role, status,
		       token_limit, token_used, asr_seconds_limit, asr_seconds_used, created_at, updated_at
		FROM users WHERE id = $1
	`, id).Scan(
		&u.ID, &u.OIDCIssuer, &u.OIDCSub, &u.Email, &u.DisplayName, &u.AvatarURL, &u.Role, &u.Status,
		&u.TokenLimit, &u.TokenUsed, &u.ASRSecondsLimit, &u.ASRSecondsUsed, &u.CreatedAt, &u.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// ListUsers lists all users for the admin portal.
func (s *Service) ListUsers(ctx context.Context) ([]UserRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, oidc_issuer, oidc_sub, email, display_name, avatar_url, role, status,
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
			&u.ID, &u.OIDCIssuer, &u.OIDCSub, &u.Email, &u.DisplayName, &u.AvatarURL, &u.Role, &u.Status,
			&u.TokenLimit, &u.TokenUsed, &u.ASRSecondsLimit, &u.ASRSecondsUsed, &u.CreatedAt, &u.UpdatedAt,
		); err != nil {
			return nil, err
		}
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
	return &ProviderSettings{
		Provider:      "dashscope",
		BaseURL:       s.cfg.DashScopeBaseURL,
		APIKey:        s.cfg.DashScopeAPIKey,
		HasAPIKey:     s.cfg.DashScopeAPIKey != "",
		DefaultASR:    s.cfg.DefaultASRModel,
		DefaultText:   s.cfg.DefaultTextModel,
		DefaultVision: s.cfg.DefaultVisionModel,
		Models: []ModelOption{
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
			{
				ID:           s.cfg.DefaultVisionModel,
				Name:         "Qwen3.6 Flash (Vision)",
				Capabilities: []string{"vision"},
				DefaultFor:   []string{"vision"},
			},
		},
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
	BaseURL       string        `json:"base_url"`
	APIKey        *string       `json:"api_key,omitempty"` // nil = keep existing
	DefaultASR    string        `json:"default_asr"`
	DefaultText   string        `json:"default_text"`
	DefaultVision string        `json:"default_vision"`
	Models        []ModelOption `json:"models,omitempty"`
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
		DefaultASR:    firstOr(in.DefaultASR, cur.DefaultASR),
		DefaultText:   firstOr(in.DefaultText, cur.DefaultText),
		DefaultVision: firstOr(in.DefaultVision, cur.DefaultVision),
		Models:        cur.Models,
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
	if model == p.DefaultASR || model == p.DefaultText || model == p.DefaultVision {
		return true
	}
	for _, m := range p.Models {
		if m.ID == model {
			return true
		}
	}
	return false
}

// ListUsageLedger returns recent usage ledger entries.
func (s *Service) ListUsageLedger(ctx context.Context, userID *uuid.UUID, limit int) ([]UsageLedgerRow, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var rows pgx.Rows
	var err error
	if userID != nil {
		rows, err = s.pool.Query(ctx, `
			SELECT l.id, l.user_id, u.email, u.display_name, l.model, l.job_type,
			       l.prompt_tokens, l.completion_tokens, l.total_tokens, l.asr_seconds, l.take_id, l.created_at
			FROM usage_ledger l JOIN users u ON u.id = l.user_id
			WHERE l.user_id = $1
			ORDER BY l.created_at DESC LIMIT $2
		`, *userID, limit)
	} else {
		rows, err = s.pool.Query(ctx, `
			SELECT l.id, l.user_id, u.email, u.display_name, l.model, l.job_type,
			       l.prompt_tokens, l.completion_tokens, l.total_tokens, l.asr_seconds, l.take_id, l.created_at
			FROM usage_ledger l JOIN users u ON u.id = l.user_id
			ORDER BY l.created_at DESC LIMIT $1
		`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UsageLedgerRow, 0)
	for rows.Next() {
		var r UsageLedgerRow
		if err := rows.Scan(
			&r.ID, &r.UserID, &r.UserEmail, &r.UserDisplayName, &r.Model, &r.JobType,
			&r.PromptTokens, &r.CompletionTokens, &r.TotalTokens, &r.ASRSeconds, &r.TakeID, &r.CreatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func firstOr(v, fallback string) string {
	if t := strings.TrimSpace(v); t != "" {
		return t
	}
	return fallback
}
