package auth

import (
	"context"
	"errors"
	"net/http"
	"time"

	icrypto "github.com/blurt/team-server/internal/crypto"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Browser sessions have their own revocable credential. Parallel tabs share it.
const webSessionPrefix = "blt_ws_"

func (s *Service) startWebSession(ctx context.Context, w http.ResponseWriter, userID uuid.UUID) error {
	random, err := icrypto.RandomToken(32)
	if err != nil {
		return err
	}
	raw := webSessionPrefix + random
	_, err = s.pool.Exec(ctx, `
        WITH expired AS (DELETE FROM web_sessions WHERE expires_at <= now())
        INSERT INTO web_sessions (token_hash, user_id, expires_at) VALUES ($1, $2, $3)`,
		icrypto.SHA256Hex(raw), userID, time.Now().Add(s.cfg.RefreshTokenTTL))
	if err != nil {
		return err
	}
	SetWebSessionCookie(w, s.cfg, raw, s.cfg.RefreshTokenTTL)
	return nil
}

func (s *Service) webSessionUser(ctx context.Context, w http.ResponseWriter, raw string) (*Principal, *AuthError) {
	hash := icrypto.SHA256Hex(raw)
	var u Principal
	var expires time.Time
	err := s.pool.QueryRow(ctx, `
        SELECT u.id, u.oidc_issuer, u.oidc_sub, u.email, u.display_name, u.avatar_url, u.role, u.status, s.expires_at
        FROM web_sessions s JOIN users u ON u.id = s.user_id
        WHERE s.token_hash = $1 AND s.expires_at > now()`, hash).
		Scan(&u.UserID, &u.OIDCIssuer, &u.OIDCSub, &u.Email, &u.DisplayName, &u.AvatarURL, &u.Role, &u.Status, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, &AuthError{http.StatusUnauthorized, "auth_expired", "session expired"}
	}
	if err != nil {
		return nil, &AuthError{http.StatusServiceUnavailable, "session_unavailable", "session unavailable"}
	}
	if u.Status != "active" {
		return nil, &AuthError{http.StatusForbidden, "account_disabled", "user account is disabled"}
	}

	ttl := s.cfg.RefreshTokenTTL
	if w != nil && time.Until(expires) < ttl/2 {
		updated, err := s.pool.Exec(ctx, `
            UPDATE web_sessions SET expires_at = GREATEST(expires_at, $2)
            WHERE token_hash = $1 AND expires_at > now()`, hash, time.Now().Add(ttl))
		if err != nil {
			return nil, &AuthError{http.StatusServiceUnavailable, "session_unavailable", "session unavailable"}
		}
		if updated.RowsAffected() == 0 {
			return nil, &AuthError{http.StatusUnauthorized, "auth_expired", "session expired"}
		}
		SetWebSessionCookie(w, s.cfg, raw, ttl)
	}
	return &u, nil
}
