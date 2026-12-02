package auth

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/oauth2"

	"github.com/blurt/team-server/internal/config"
	icrypto "github.com/blurt/team-server/internal/crypto"
)

// OIDCStateEntry holds ephemeral server-side state for one OIDC authorization handshake.
type OIDCStateEntry struct {
	State            string
	Nonce            string
	UpstreamVerifier string
	ReturnTo         string
	DesktopCallback  string
	DesktopChallenge string
	DesktopState     string
	ExpiresAt        time.Time
}

// DesktopCodeEntry holds a 60-second single-use PKCE-bound code handed to the desktop loopback server.
type DesktopCodeEntry struct {
	Code      string
	UserID    uuid.UUID
	Challenge string
	ExpiresAt time.Time
}

// Service manages OIDC login, JWT/refresh sessions, dev login, and personal MCP tokens.
type Service struct {
	cfg  *config.Config
	pool *pgxpool.Pool

	oidcMu       sync.Mutex
	oidcProvider *oidc.Provider
	oidcVerifier *oidc.IDTokenVerifier
	oauth2Cfg    *oauth2.Config

	stateMu      sync.Mutex
	oidcStates   map[string]OIDCStateEntry
	desktopCodes map[string]DesktopCodeEntry
}

// NewService creates an auth service. OIDC discovery is performed lazily so startup never blocks on network.
func NewService(cfg *config.Config, pool *pgxpool.Pool) *Service {
	return &Service{
		cfg:          cfg,
		pool:         pool,
		oidcStates:   make(map[string]OIDCStateEntry),
		desktopCodes: make(map[string]DesktopCodeEntry),
	}
}

func (s *Service) ensureOIDC(ctx context.Context) (*oidc.IDTokenVerifier, *oauth2.Config, error) {
	if !s.cfg.OIDCConfigured() {
		return nil, nil, errors.New("OIDC is not configured on this server")
	}
	s.oidcMu.Lock()
	defer s.oidcMu.Unlock()
	if s.oidcProvider != nil && s.oidcVerifier != nil && s.oauth2Cfg != nil {
		return s.oidcVerifier, s.oauth2Cfg, nil
	}
	provider, err := oidc.NewProvider(ctx, s.cfg.OIDCIssuerURL)
	if err != nil {
		return nil, nil, fmt.Errorf("oidc discovery (%s): %w", s.cfg.OIDCIssuerURL, err)
	}
	verifier := provider.Verifier(&oidc.Config{
		ClientID: s.cfg.OIDCClientID,
	})
	scopes := s.cfg.OIDCScopes
	if len(scopes) == 0 {
		scopes = []string{oidc.ScopeOpenID, "profile", "email"}
	}
	oauthCfg := &oauth2.Config{
		ClientID:     s.cfg.OIDCClientID,
		ClientSecret: s.cfg.OIDCClientSecret,
		Endpoint:     provider.Endpoint(),
		RedirectURL:  s.cfg.PublicBaseURL + "/auth/callback",
		Scopes:       scopes,
	}
	s.oidcProvider = provider
	s.oidcVerifier = verifier
	s.oauth2Cfg = oauthCfg
	return verifier, oauthCfg, nil
}

// ValidateDesktopCallback ensures a desktop redirect URI points strictly to localhost/127.0.0.1 HTTP.
func ValidateDesktopCallback(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("invalid desktop_callback URL")
	}
	if u.Scheme != "http" {
		return errors.New("desktop_callback must use http://127.0.0.1 or http://localhost")
	}
	host := u.Hostname()
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return errors.New("desktop_callback host must be loopback")
	}
	if u.Port() == "" {
		return errors.New("desktop_callback must specify an explicit port")
	}
	return nil
}

// StartOIDC creates a state/nonce/PKCE entry and returns the Casdoor authorization URL.
func (s *Service) StartOIDC(ctx context.Context, returnTo, desktopCallback, desktopChallenge, desktopState string) (string, string, error) {
	if err := ValidateDesktopCallback(desktopCallback); err != nil {
		return "", "", err
	}
	if desktopCallback != "" && len(desktopChallenge) < 32 {
		return "", "", errors.New("desktop_challenge (PKCE S256) is required for desktop login")
	}
	_, oauthCfg, err := s.ensureOIDC(ctx)
	if err != nil {
		return "", "", err
	}

	state, err := icrypto.RandomToken(24)
	if err != nil {
		return "", "", err
	}
	nonce, err := icrypto.RandomToken(24)
	if err != nil {
		return "", "", err
	}
	upstreamVerifier, err := icrypto.RandomToken(32)
	if err != nil {
		return "", "", err
	}

	entry := OIDCStateEntry{
		State:            state,
		Nonce:            nonce,
		UpstreamVerifier: upstreamVerifier,
		ReturnTo:         sanitizeReturnTo(returnTo),
		DesktopCallback:  desktopCallback,
		DesktopChallenge: desktopChallenge,
		DesktopState:     desktopState,
		ExpiresAt:        time.Now().UTC().Add(10 * time.Minute),
	}

	s.stateMu.Lock()
	s.pruneLocked()
	s.oidcStates[state] = entry
	s.stateMu.Unlock()

	authURL := oauthCfg.AuthCodeURL(
		state,
		oidc.Nonce(nonce),
		oauth2.SetAuthURLParam("code_challenge", icrypto.PKCES256Challenge(upstreamVerifier)),
		oauth2.SetAuthURLParam("code_challenge_method", "S256"),
	)
	return authURL, state, nil
}

// HandleOIDCCallback verifies state, exchanges the upstream code, verifies the ID token & nonce, and upserts the user.
func (s *Service) HandleOIDCCallback(ctx context.Context, state, cookieState, code string) (*Principal, *OIDCStateEntry, error) {
	if state == "" || code == "" {
		return nil, nil, errors.New("missing state or authorization code")
	}
	if cookieState != "" && cookieState != state {
		return nil, nil, errors.New("OIDC state mismatch with browser session")
	}

	s.stateMu.Lock()
	entry, ok := s.oidcStates[state]
	if ok {
		delete(s.oidcStates, state)
	}
	s.stateMu.Unlock()

	if !ok || time.Now().UTC().After(entry.ExpiresAt) {
		return nil, nil, errors.New("OIDC login session expired or unknown")
	}

	verifier, oauthCfg, err := s.ensureOIDC(ctx)
	if err != nil {
		return nil, nil, err
	}

	tok, err := oauthCfg.Exchange(
		ctx,
		code,
		oauth2.SetAuthURLParam("code_verifier", entry.UpstreamVerifier),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("exchange authorization code: %w", err)
	}

	rawIDToken, ok := tok.Extra("id_token").(string)
	if !ok || rawIDToken == "" {
		return nil, nil, errors.New("OIDC provider did not return an id_token")
	}

	idToken, err := verifier.Verify(ctx, rawIDToken)
	if err != nil {
		return nil, nil, fmt.Errorf("verify id_token: %w", err)
	}
	if idToken.Nonce != entry.Nonce {
		return nil, nil, errors.New("id_token nonce mismatch")
	}

	var claims struct {
		Sub               string `json:"sub"`
		Email             string `json:"email"`
		Name              string `json:"name"`
		PreferredUsername string `json:"preferred_username"`
		Picture           string `json:"picture"`
		Avatar            string `json:"avatar"`
	}
	if err := idToken.Claims(&claims); err != nil {
		return nil, nil, fmt.Errorf("parse id_token claims: %w", err)
	}
	sub := claims.Sub
	if sub == "" {
		sub = idToken.Subject
	}
	displayName := firstNonEmpty(claims.Name, claims.PreferredUsername, claims.Email, sub)
	avatar := firstNonEmpty(claims.Picture, claims.Avatar)

	u, err := s.UpsertOIDCUser(ctx, idToken.Issuer, sub, claims.Email, displayName, avatar)
	if err != nil {
		return nil, nil, err
	}
	return u, &entry, nil
}

// UpsertOIDCUser binds or updates a team member using the unique (oidc_issuer, oidc_sub) identity pair.
func (s *Service) UpsertOIDCUser(ctx context.Context, issuer, sub, email, displayName, avatar string) (*Principal, error) {
	if issuer == "" || sub == "" {
		return nil, errors.New("missing issuer or subject")
	}
	role := "member"
	if s.cfg.IsInitialAdmin(email, sub) {
		role = "admin"
	}

	var u Principal
	err := s.pool.QueryRow(ctx, `
		INSERT INTO users (id, oidc_issuer, oidc_sub, email, display_name, avatar_url, role, token_limit, asr_seconds_limit)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (oidc_issuer, oidc_sub) DO UPDATE SET
			email = CASE WHEN EXCLUDED.email <> '' THEN EXCLUDED.email ELSE users.email END,
			display_name = CASE WHEN EXCLUDED.display_name <> '' THEN EXCLUDED.display_name ELSE users.display_name END,
			avatar_url = CASE WHEN EXCLUDED.avatar_url <> '' THEN EXCLUDED.avatar_url ELSE users.avatar_url END,
			role = CASE WHEN EXCLUDED.role = 'admin' THEN 'admin' ELSE users.role END,
			updated_at = now()
		RETURNING id, oidc_issuer, oidc_sub, email, display_name, avatar_url, role, status
	`,
		uuid.New(), issuer, sub, strings.TrimSpace(email), strings.TrimSpace(displayName), strings.TrimSpace(avatar),
		role, s.cfg.DefaultTokenLimit, s.cfg.DefaultASRSecondsLimit,
	).Scan(&u.UserID, &u.OIDCIssuer, &u.OIDCSub, &u.Email, &u.DisplayName, &u.AvatarURL, &u.Role, &u.Status)
	if err != nil {
		return nil, fmt.Errorf("upsert user: %w", err)
	}
	if u.Status != "active" {
		return nil, errors.New("user account is disabled")
	}
	return &u, nil
}

// IssueDesktopCode creates a 60-second single-use PKCE-bound code for desktop loopback handoff.
func (s *Service) IssueDesktopCode(userID uuid.UUID, challenge string) (string, error) {
	raw, err := icrypto.RandomToken(24)
	if err != nil {
		return "", err
	}
	code := "blt_dc_" + raw
	s.stateMu.Lock()
	s.pruneLocked()
	s.desktopCodes[code] = DesktopCodeEntry{
		Code:      code,
		UserID:    userID,
		Challenge: challenge,
		ExpiresAt: time.Now().UTC().Add(s.cfg.DesktopCodeTTL),
	}
	s.stateMu.Unlock()
	return code, nil
}

// ExchangeDesktopCode validates a one-time desktop code + PKCE verifier and issues a TokenPair.
func (s *Service) ExchangeDesktopCode(ctx context.Context, code, verifier, deviceName string) (*TokenPair, *Principal, error) {
	s.stateMu.Lock()
	entry, ok := s.desktopCodes[code]
	if ok {
		delete(s.desktopCodes, code)
	}
	s.stateMu.Unlock()

	if !ok || time.Now().UTC().After(entry.ExpiresAt) {
		return nil, nil, errors.New("desktop login code expired or invalid")
	}
	if !icrypto.VerifyPKCES256(verifier, entry.Challenge) {
		return nil, nil, errors.New("PKCE code_verifier mismatch")
	}

	u, err := s.GetUserByID(ctx, entry.UserID)
	if err != nil {
		return nil, nil, err
	}
	if u.Status != "active" {
		return nil, nil, errors.New("user account is disabled")
	}
	pair, err := IssueTokenPair(ctx, s.pool, s.cfg, *u, deviceName)
	if err != nil {
		return nil, nil, err
	}
	return pair, u, nil
}

// GetUserByID fetches an active/existing Principal from PostgreSQL.
func (s *Service) GetUserByID(ctx context.Context, userID uuid.UUID) (*Principal, error) {
	var u Principal
	err := s.pool.QueryRow(ctx,
		`SELECT id, oidc_issuer, oidc_sub, email, display_name, avatar_url, role, status FROM users WHERE id = $1`,
		userID,
	).Scan(&u.UserID, &u.OIDCIssuer, &u.OIDCSub, &u.Email, &u.DisplayName, &u.AvatarURL, &u.Role, &u.Status)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (s *Service) pruneLocked() {
	now := time.Now().UTC()
	for k, v := range s.oidcStates {
		if now.After(v.ExpiresAt) {
			delete(s.oidcStates, k)
		}
	}
	for k, v := range s.desktopCodes {
		if now.After(v.ExpiresAt) {
			delete(s.desktopCodes, k)
		}
	}
}

func sanitizeReturnTo(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return "/"
	}
	return raw
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
