package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	icrypto "github.com/blurt/team-server/internal/crypto"
	"github.com/blurt/team-server/internal/httpx"
)

// MCPTokenInfo represents metadata for a user's personal MCP Bearer token.
type MCPTokenInfo struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	TokenPrefix string     `json:"token_prefix"`
	LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
}

// CreateMCPToken mints a new `blt_mcp_...` personal API token and stores its SHA-256 hash.
func (s *Service) CreateMCPToken(ctx context.Context, userID uuid.UUID, name string, ttlDays int) (string, *MCPTokenInfo, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Default Agent"
	}
	raw, err := icrypto.RandomToken(32)
	if err != nil {
		return "", nil, err
	}
	plain := "blt_mcp_" + raw
	prefix := plain[:16]
	hash := icrypto.SHA256Hex(plain)
	id := httpx.NewULID()

	var exp *time.Time
	if ttlDays > 0 {
		t := time.Now().UTC().Add(time.Duration(ttlDays) * 24 * time.Hour)
		exp = &t
	}

	var info MCPTokenInfo
	err = s.pool.QueryRow(ctx, `
		INSERT INTO mcp_tokens (id, user_id, name, token_prefix, token_hash, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id, name, token_prefix, last_used_at, expires_at, revoked_at, created_at
	`, id, userID, name, prefix, hash, exp).Scan(
		&info.ID, &info.Name, &info.TokenPrefix, &info.LastUsedAt, &info.ExpiresAt, &info.RevokedAt, &info.CreatedAt,
	)
	if err != nil {
		return "", nil, fmt.Errorf("create mcp token: %w", err)
	}
	return plain, &info, nil
}

// ListMCPTokens returns all active/revoked MCP tokens owned by userID.
func (s *Service) ListMCPTokens(ctx context.Context, userID uuid.UUID) ([]MCPTokenInfo, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, name, token_prefix, last_used_at, expires_at, revoked_at, created_at
		FROM mcp_tokens
		WHERE user_id = $1 AND revoked_at IS NULL
		ORDER BY created_at DESC
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]MCPTokenInfo, 0)
	for rows.Next() {
		var it MCPTokenInfo
		if err := rows.Scan(&it.ID, &it.Name, &it.TokenPrefix, &it.LastUsedAt, &it.ExpiresAt, &it.RevokedAt, &it.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// RevokeMCPToken revokes one token owned by userID.
func (s *Service) RevokeMCPToken(ctx context.Context, userID uuid.UUID, tokenID string) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE mcp_tokens SET revoked_at = now() WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL`,
		tokenID, userID,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errors.New("mcp token not found")
	}
	return nil
}

// AuthenticateMCPToken validates a `blt_mcp_...` bearer token and returns the owning Principal.
func (s *Service) AuthenticateMCPToken(ctx context.Context, plain string) (*Principal, error) {
	plain = strings.TrimSpace(plain)
	if !strings.HasPrefix(plain, "blt_mcp_") {
		return nil, errors.New("invalid mcp token format")
	}
	hash := icrypto.SHA256Hex(plain)
	var tokenID string
	var expiresAt *time.Time
	var revokedAt *time.Time
	var u Principal
	err := s.pool.QueryRow(ctx, `
		SELECT t.id, t.expires_at, t.revoked_at,
		       u.id, u.oidc_issuer, u.oidc_sub, u.email, u.display_name, u.avatar_url, u.role, u.status
		FROM mcp_tokens t
		JOIN users u ON u.id = t.user_id
		WHERE t.token_hash = $1
	`, hash).Scan(
		&tokenID, &expiresAt, &revokedAt,
		&u.UserID, &u.OIDCIssuer, &u.OIDCSub, &u.Email, &u.DisplayName, &u.AvatarURL, &u.Role, &u.Status,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errors.New("invalid mcp token")
	}
	if err != nil {
		return nil, err
	}
	if revokedAt != nil || (expiresAt != nil && time.Now().UTC().After(*expiresAt)) {
		return nil, errors.New("mcp token expired or revoked")
	}
	if u.Status != "active" {
		return nil, errors.New("user account is disabled")
	}
	_, _ = s.pool.Exec(ctx, `UPDATE mcp_tokens SET last_used_at = now() WHERE id = $1`, tokenID)
	return &u, nil
}
