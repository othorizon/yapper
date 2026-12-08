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

const (
	HandoffTokenPrefix = "blt_ho_"
	MinHandoffTokenTTL = time.Minute
	MaxHandoffTokenTTL = 7 * 24 * time.Hour
)

// HandoffTokenInfo represents metadata for a scoped temporary hand-off API token.
type HandoffTokenInfo struct {
	ID          string     `json:"id"`
	HandoffID   string     `json:"handoff_id"`
	TokenPrefix string     `json:"token_prefix"`
	ItemIDs     []string   `json:"item_ids"`
	AllowWrite  bool       `json:"allow_write"`
	Lang        string     `json:"lang,omitempty"`
	LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt   time.Time  `json:"expires_at"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
}

// HandoffPrincipal represents the authenticated scoped hand-off token context on an agent API request.
type HandoffPrincipal struct {
	TokenID    string
	HandoffID  string
	User       Principal
	ItemIDs    []string
	ItemSet    map[string]struct{}
	AllowWrite bool
	Lang       string
	ExpiresAt  time.Time
}

// HasItem reports whether itemID is in this scoped token's whitelist.
func (h *HandoffPrincipal) HasItem(itemID string) bool {
	if h == nil {
		return false
	}
	_, ok := h.ItemSet[strings.TrimSpace(itemID)]
	return ok
}

// NormalizeHandoffLang normalizes a handoff language tag to "zh" or "en".
func NormalizeHandoffLang(raw string) string {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), "zh") {
		return "zh"
	}
	return "en"
}

// CreateHandoffToken mints a scoped `blt_ho_...` temporary token bound to specific item IDs
// and stores only its SHA-256 hash in PostgreSQL.
func (s *Service) CreateHandoffToken(
	ctx context.Context,
	userID uuid.UUID,
	handoffID string,
	itemIDs []string,
	allowWrite bool,
	lang string,
	ttl time.Duration,
) (string, *HandoffTokenInfo, error) {
	handoffID = strings.TrimSpace(handoffID)
	if handoffID == "" {
		return "", nil, errors.New("handoff_id is required")
	}
	cleanIDs := make([]string, 0, len(itemIDs))
	seen := make(map[string]struct{}, len(itemIDs))
	for _, raw := range itemIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		cleanIDs = append(cleanIDs, id)
	}
	if len(cleanIDs) == 0 {
		return "", nil, errors.New("item_ids is required")
	}

	if ttl <= 0 {
		if s.cfg != nil && s.cfg.HandoffTokenTTL > 0 {
			ttl = s.cfg.HandoffTokenTTL
		} else {
			ttl = 24 * time.Hour
		}
	}
	if ttl < MinHandoffTokenTTL {
		ttl = MinHandoffTokenTTL
	}
	if ttl > MaxHandoffTokenTTL {
		ttl = MaxHandoffTokenTTL
	}

	raw, err := icrypto.RandomToken(24)
	if err != nil {
		return "", nil, err
	}
	plain := HandoffTokenPrefix + raw
	prefix := plain
	if len(prefix) > 15 {
		prefix = prefix[:15]
	}
	hash := icrypto.SHA256Hex(plain)
	id := httpx.NewULID()
	exp := time.Now().UTC().Truncate(time.Second).Add(ttl)

	lang = NormalizeHandoffLang(lang)

	var info HandoffTokenInfo
	err = s.pool.QueryRow(ctx, `
		INSERT INTO handoff_tokens (id, handoff_id, user_id, token_prefix, token_hash, item_ids, allow_write, lang, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING id, handoff_id, token_prefix, item_ids, allow_write, lang, last_used_at, expires_at, revoked_at, created_at
	`, id, handoffID, userID, prefix, hash, cleanIDs, allowWrite, lang, exp).Scan(
		&info.ID, &info.HandoffID, &info.TokenPrefix, &info.ItemIDs, &info.AllowWrite, &info.Lang,
		&info.LastUsedAt, &info.ExpiresAt, &info.RevokedAt, &info.CreatedAt,
	)
	if err != nil {
		return "", nil, fmt.Errorf("create handoff token: %w", err)
	}
	return plain, &info, nil
}

// ListHandoffTokens returns active (non-revoked, non-expired) scoped hand-off tokens issued by userID.
func (s *Service) ListHandoffTokens(ctx context.Context, userID uuid.UUID) ([]HandoffTokenInfo, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, handoff_id, token_prefix, item_ids, allow_write, lang, last_used_at, expires_at, revoked_at, created_at
		FROM handoff_tokens
		WHERE user_id = $1 AND revoked_at IS NULL AND expires_at > now()
		ORDER BY created_at DESC
		LIMIT 100
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]HandoffTokenInfo, 0)
	for rows.Next() {
		var it HandoffTokenInfo
		if err := rows.Scan(
			&it.ID, &it.HandoffID, &it.TokenPrefix, &it.ItemIDs, &it.AllowWrite, &it.Lang,
			&it.LastUsedAt, &it.ExpiresAt, &it.RevokedAt, &it.CreatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// RevokeHandoffToken revokes a hand-off token owned by userID (matched by token id or handoff_id).
func (s *Service) RevokeHandoffToken(ctx context.Context, userID uuid.UUID, tokenOrHandoffID string) error {
	target := strings.TrimSpace(tokenOrHandoffID)
	if target == "" {
		return errors.New("handoff token id is required")
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE handoff_tokens
		SET revoked_at = now()
		WHERE (id = $1 OR handoff_id = $1) AND user_id = $2 AND revoked_at IS NULL
	`, target, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errors.New("handoff token not found")
	}
	return nil
}

// AuthenticateHandoffToken validates a `blt_ho_...` bearer token and returns its scoped HandoffPrincipal.
func (s *Service) AuthenticateHandoffToken(ctx context.Context, plain string) (*HandoffPrincipal, error) {
	plain = strings.TrimSpace(plain)
	if !strings.HasPrefix(plain, HandoffTokenPrefix) {
		return nil, errors.New("invalid handoff token format")
	}
	hash := icrypto.SHA256Hex(plain)

	var hp HandoffPrincipal
	var revokedAt *time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT t.id, t.handoff_id, t.item_ids, t.allow_write, t.lang, t.expires_at, t.revoked_at,
		       u.id, u.oidc_issuer, u.oidc_sub, u.email, u.display_name, u.avatar_url, u.role, u.status
		FROM handoff_tokens t
		JOIN users u ON u.id = t.user_id
		WHERE t.token_hash = $1
	`, hash).Scan(
		&hp.TokenID, &hp.HandoffID, &hp.ItemIDs, &hp.AllowWrite, &hp.Lang, &hp.ExpiresAt, &revokedAt,
		&hp.User.UserID, &hp.User.OIDCIssuer, &hp.User.OIDCSub, &hp.User.Email,
		&hp.User.DisplayName, &hp.User.AvatarURL, &hp.User.Role, &hp.User.Status,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errors.New("invalid handoff token")
	}
	if err != nil {
		return nil, err
	}
	if revokedAt != nil || time.Now().UTC().After(hp.ExpiresAt) {
		return nil, errors.New("handoff token expired or revoked")
	}
	if hp.User.Status != "active" {
		return nil, errors.New("user account is disabled")
	}
	hp.Lang = NormalizeHandoffLang(hp.Lang)
	hp.ItemSet = make(map[string]struct{}, len(hp.ItemIDs))
	for _, id := range hp.ItemIDs {
		hp.ItemSet[id] = struct{}{}
	}
	_, _ = s.pool.Exec(ctx, `UPDATE handoff_tokens SET last_used_at = now() WHERE id = $1`, hp.TokenID)
	return &hp, nil
}
