package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blurt/team-server/internal/config"
	icrypto "github.com/blurt/team-server/internal/crypto"
)

const (
	WebSessionCookieName = "blurt_session"
	OIDCSessionCookie    = "blurt_oidc_flow"
)

// Principal represents the authenticated team member on a request.
type Principal struct {
	UserID      uuid.UUID `json:"id"`
	OIDCIssuer  string    `json:"oidc_issuer"`
	OIDCSub     string    `json:"oidc_sub"`
	Email       string    `json:"email"`
	DisplayName string    `json:"display_name"`
	AvatarURL   string    `json:"avatar_url"`
	Role        string    `json:"role"`
	Status      string    `json:"status"`
}

// AccessClaims are stored inside short-lived Blurt JWT access tokens.
type AccessClaims struct {
	Email       string `json:"email,omitempty"`
	DisplayName string `json:"name,omitempty"`
	Role        string `json:"role"`
	jwt.RegisteredClaims
}

// TokenPair is returned to desktop clients on login and refresh.
type TokenPair struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	ExpiresAt    time.Time `json:"expires_at"`
	TokenType    string    `json:"token_type"`
}

// SignAccessToken mints a signed HS256 JWT for the given user.
func SignAccessToken(cfg *config.Config, u Principal) (string, time.Time, error) {
	now := time.Now().UTC()
	exp := now.Add(cfg.AccessTokenTTL)
	claims := AccessClaims{
		Email:       u.Email,
		DisplayName: u.DisplayName,
		Role:        u.Role,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    cfg.PublicBaseURL,
			Subject:   u.UserID.String(),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(exp),
			ID:        uuid.NewString(),
		},
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := tok.SignedString([]byte(cfg.JWTSigningKey))
	if err != nil {
		return "", time.Time{}, err
	}
	return signed, exp, nil
}

// ParseAccessToken verifies a JWT signature and expiry and returns its claims.
func ParseAccessToken(cfg *config.Config, raw string) (*AccessClaims, error) {
	var claims AccessClaims
	tok, err := jwt.ParseWithClaims(raw, &claims, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return []byte(cfg.JWTSigningKey), nil
	}, jwt.WithLeeway(5*time.Second))
	if err != nil || !tok.Valid {
		return nil, errors.New("invalid or expired access token")
	}
	if claims.Subject == "" {
		return nil, errors.New("token missing subject")
	}
	return &claims, nil
}

// IssueTokenPair creates an access token and persists a new hashed refresh token.
func IssueTokenPair(ctx context.Context, pool *pgxpool.Pool, cfg *config.Config, u Principal, deviceName string) (*TokenPair, error) {
	access, exp, err := SignAccessToken(cfg, u)
	if err != nil {
		return nil, err
	}
	rawRefresh, err := icrypto.RandomToken(32)
	if err != nil {
		return nil, err
	}
	refresh := "blt_rt_" + rawRefresh
	hash := icrypto.SHA256Hex(refresh)
	refreshExp := time.Now().UTC().Add(cfg.RefreshTokenTTL)

	_, err = pool.Exec(ctx,
		`INSERT INTO refresh_tokens (id, user_id, token_hash, device_name, expires_at) VALUES ($1, $2, $3, $4, $5)`,
		uuid.New(), u.UserID, hash, strings.TrimSpace(deviceName), refreshExp,
	)
	if err != nil {
		return nil, fmt.Errorf("store refresh token: %w", err)
	}
	return &TokenPair{
		AccessToken:  access,
		RefreshToken: refresh,
		ExpiresAt:    exp,
		TokenType:    "Bearer",
	}, nil
}

// RotateRefreshToken revokes the old refresh token and mints a fresh TokenPair.
func RotateRefreshToken(ctx context.Context, pool *pgxpool.Pool, cfg *config.Config, rawRefresh, deviceName string) (*TokenPair, *Principal, error) {
	hash := icrypto.SHA256Hex(strings.TrimSpace(rawRefresh))
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var tokenID uuid.UUID
	var userID uuid.UUID
	var expiresAt time.Time
	var revokedAt *time.Time
	var prevDevice string
	err = tx.QueryRow(ctx,
		`SELECT id, user_id, expires_at, revoked_at, device_name FROM refresh_tokens WHERE token_hash = $1 FOR UPDATE`,
		hash,
	).Scan(&tokenID, &userID, &expiresAt, &revokedAt, &prevDevice)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, errors.New("invalid refresh token")
	}
	if err != nil {
		return nil, nil, err
	}
	if revokedAt != nil || time.Now().UTC().After(expiresAt) {
		return nil, nil, errors.New("refresh token expired or revoked")
	}

	if _, err := tx.Exec(ctx, `UPDATE refresh_tokens SET revoked_at = now() WHERE id = $1`, tokenID); err != nil {
		return nil, nil, err
	}

	var u Principal
	err = tx.QueryRow(ctx,
		`SELECT id, oidc_issuer, oidc_sub, email, display_name, avatar_url, role, status FROM users WHERE id = $1`,
		userID,
	).Scan(&u.UserID, &u.OIDCIssuer, &u.OIDCSub, &u.Email, &u.DisplayName, &u.AvatarURL, &u.Role, &u.Status)
	if err != nil {
		return nil, nil, err
	}
	if u.Status != "active" {
		return nil, nil, errors.New("user account is disabled")
	}

	if deviceName == "" {
		deviceName = prevDevice
	}
	access, exp, err := SignAccessToken(cfg, u)
	if err != nil {
		return nil, nil, err
	}
	newRaw, err := icrypto.RandomToken(32)
	if err != nil {
		return nil, nil, err
	}
	newRefresh := "blt_rt_" + newRaw
	newHash := icrypto.SHA256Hex(newRefresh)
	newExp := time.Now().UTC().Add(cfg.RefreshTokenTTL)

	if _, err := tx.Exec(ctx,
		`INSERT INTO refresh_tokens (id, user_id, token_hash, device_name, expires_at) VALUES ($1, $2, $3, $4, $5)`,
		uuid.New(), u.UserID, newHash, deviceName, newExp,
	); err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	return &TokenPair{
		AccessToken:  access,
		RefreshToken: newRefresh,
		ExpiresAt:    exp,
		TokenType:    "Bearer",
	}, &u, nil
}

// SetWebSessionCookie attaches an HttpOnly session cookie storing a signed JWT.
func SetWebSessionCookie(w http.ResponseWriter, cfg *config.Config, token string, maxAge time.Duration) {
	secure := strings.HasPrefix(cfg.PublicBaseURL, "https://")
	http.SetCookie(w, &http.Cookie{
		Name:     WebSessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(maxAge.Seconds()),
	})
}

// ClearWebSessionCookie deletes the web session cookie.
func ClearWebSessionCookie(w http.ResponseWriter, cfg *config.Config) {
	secure := strings.HasPrefix(cfg.PublicBaseURL, "https://")
	http.SetCookie(w, &http.Cookie{
		Name:     WebSessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}
