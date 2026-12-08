package auth

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	icrypto "github.com/blurt/team-server/internal/crypto"
	"github.com/blurt/team-server/internal/httpx"
)

// RegisterPublicRoutes registers OIDC entry/callback and token exchange endpoints.
func (s *Service) RegisterPublicRoutes(r chi.Router) {
	// Registered on EAT Portal as loginUrl and redirectUri
	r.Get("/auth/login", s.handleOIDCLogin)
	r.Get("/auth/callback", s.handleOIDCCallback)

	r.Get("/api/v1/auth/providers", s.handleProviders)
	r.Post("/api/v1/auth/desktop/exchange", s.handleDesktopExchange)
	r.Post("/api/v1/auth/refresh", s.handleRefresh)
	r.Post("/api/v1/auth/logout", s.handleLogout)
	r.Post("/api/v1/auth/dev-login", s.handleDevLogin)
}

// RegisterProtectedRoutes registers authenticated user, MCP token, and hand-off token endpoints.
func (s *Service) RegisterProtectedRoutes(r chi.Router) {
	r.Get("/api/v1/auth/me", s.handleMe)
	r.Get("/api/v1/auth/mcp-tokens", s.handleListMCPTokens)
	r.Post("/api/v1/auth/mcp-tokens", s.handleCreateMCPToken)
	r.Delete("/api/v1/auth/mcp-tokens/{id}", s.handleRevokeMCPToken)
	r.Get("/api/v1/auth/handoff-tokens", s.handleListHandoffTokens)
	r.Delete("/api/v1/auth/handoff-tokens/{id}", s.handleRevokeHandoffToken)
}

func (s *Service) handleProviders(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"oidc_enabled":   s.cfg.OIDCConfigured(),
		"oidc_login_url": s.cfg.PublicBaseURL + "/auth/login",
		"dev_local_auth": s.cfg.DevLocalAuth,
	})
}

func (s *Service) handleOIDCLogin(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	authURL, state, err := s.StartOIDC(
		r.Context(),
		q.Get("return_to"),
		q.Get("desktop_callback"),
		q.Get("desktop_challenge"),
		q.Get("desktop_state"),
	)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "oidc_start_failed", err.Error())
		return
	}
	secure := strings.HasPrefix(s.cfg.PublicBaseURL, "https://")
	http.SetCookie(w, &http.Cookie{
		Name:     OIDCSessionCookie,
		Value:    state,
		Path:     "/auth/callback",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   600,
	})
	http.Redirect(w, r, authURL, http.StatusFound)
}

func (s *Service) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if errCode := q.Get("error"); errCode != "" {
		desc := q.Get("error_description")
		httpx.WriteError(w, http.StatusBadRequest, "oidc_denied", fmt.Sprintf("%s: %s", errCode, desc))
		return
	}
	var cookieState string
	if c, err := r.Cookie(OIDCSessionCookie); err == nil {
		cookieState = c.Value
	}
	// Always clear the temporary OIDC flow cookie
	http.SetCookie(w, &http.Cookie{
		Name:     OIDCSessionCookie,
		Value:    "",
		Path:     "/auth/callback",
		HttpOnly: true,
		MaxAge:   -1,
	})

	u, entry, err := s.HandleOIDCCallback(r.Context(), q.Get("state"), cookieState, q.Get("code"))
	if err != nil {
		httpx.WriteError(w, http.StatusUnauthorized, "oidc_callback_failed", err.Error())
		return
	}

	if entry.DesktopCallback != "" {
		code, err := s.IssueDesktopCode(u.UserID, entry.DesktopChallenge)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "desktop_code_failed", err.Error())
			return
		}
		cbURL, _ := url.Parse(entry.DesktopCallback)
		qs := cbURL.Query()
		qs.Set("code", code)
		if entry.DesktopState != "" {
			qs.Set("state", entry.DesktopState)
		}
		cbURL.RawQuery = qs.Encode()
		http.Redirect(w, r, cbURL.String(), http.StatusFound)
		return
	}

	if err := s.startWebSession(r.Context(), w, u.UserID); err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "session_failed", err.Error())
		return
	}
	http.Redirect(w, r, entry.ReturnTo, http.StatusFound)
}

// DevLoginRequest is the JSON request body for POST /api/v1/auth/dev-login.
type DevLoginRequest struct {
	Email       string `json:"email"`
	DisplayName string `json:"display_name,omitempty"`
	DeviceName  string `json:"device_name,omitempty"`
	WebCookie   bool   `json:"web_cookie,omitempty"`
}

// TokenAuthResponse is the JSON payload returned by token-issuing auth endpoints
// (/api/v1/auth/dev-login, /api/v1/auth/refresh, /api/v1/auth/desktop/exchange).
type TokenAuthResponse struct {
	OK     bool       `json:"ok"`
	Tokens *TokenPair `json:"tokens"`
	User   *Principal `json:"user"`
}

func (s *Service) handleDesktopExchange(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code         string `json:"code"`
		CodeVerifier string `json:"code_verifier"`
		DeviceName   string `json:"device_name"`
	}
	if err := httpx.DecodeJSON(r, &req, 64<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	pair, u, err := s.ExchangeDesktopCode(r.Context(), req.Code, req.CodeVerifier, req.DeviceName)
	if err != nil {
		httpx.WriteError(w, http.StatusUnauthorized, "exchange_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, TokenAuthResponse{
		OK:     true,
		Tokens: pair,
		User:   u,
	})
}

func (s *Service) handleRefresh(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RefreshToken string `json:"refresh_token"`
		DeviceName   string `json:"device_name"`
	}
	if err := httpx.DecodeJSON(r, &req, 64<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	pair, u, err := RotateRefreshToken(r.Context(), s.pool, s.cfg, req.RefreshToken, req.DeviceName)
	if err != nil {
		httpx.WriteError(w, http.StatusUnauthorized, "refresh_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, TokenAuthResponse{
		OK:     true,
		Tokens: pair,
		User:   u,
	})
}

func (s *Service) handleLogout(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RefreshToken string `json:"refresh_token"`
	}
	_ = httpx.DecodeJSON(r, &req, 64<<10)
	if strings.TrimSpace(req.RefreshToken) != "" {
		hash := icrypto.SHA256Hex(strings.TrimSpace(req.RefreshToken))
		_, _ = s.pool.Exec(r.Context(), `UPDATE refresh_tokens SET revoked_at = now() WHERE token_hash = $1`, hash)
	}
	if c, err := r.Cookie(WebSessionCookieName); err == nil && strings.HasPrefix(c.Value, webSessionPrefix) {
		if _, err := s.pool.Exec(r.Context(), `DELETE FROM web_sessions WHERE token_hash = $1`, icrypto.SHA256Hex(c.Value)); err != nil {
			httpx.WriteError(w, http.StatusServiceUnavailable, "session_unavailable", "session unavailable")
			return
		}
	}
	ClearWebSessionCookie(w, s.cfg)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleDevLogin(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.DevLocalAuth {
		httpx.WriteError(w, http.StatusNotFound, "not_found", "local dev login is disabled")
		return
	}
	var req DevLoginRequest
	if err := httpx.DecodeJSON(r, &req, 64<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if email == "" {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "email is required")
		return
	}
	name := strings.TrimSpace(req.DisplayName)
	if name == "" {
		name = strings.Split(email, "@")[0]
	}
	u, err := s.UpsertOIDCUser(r.Context(), "dev://local", email, email, name, "")
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "dev_login_failed", err.Error())
		return
	}
	pair, err := IssueTokenPair(r.Context(), s.pool, s.cfg, *u, req.DeviceName)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "token_failed", err.Error())
		return
	}
	if req.WebCookie {
		if err := s.startWebSession(r.Context(), w, u.UserID); err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "session_failed", err.Error())
			return
		}
	}
	httpx.WriteJSON(w, http.StatusOK, TokenAuthResponse{
		OK:     true,
		Tokens: pair,
		User:   u,
	})
}

func (s *Service) handleMe(w http.ResponseWriter, r *http.Request) {
	p, _ := FromContext(r.Context())
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "user": p})
}

func (s *Service) handleListMCPTokens(w http.ResponseWriter, r *http.Request) {
	p, _ := FromContext(r.Context())
	tokens, err := s.ListMCPTokens(r.Context(), p.UserID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "list_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"mcp_endpoint": s.cfg.PublicBaseURL + "/mcp",
		"tokens":       tokens,
	})
}

func (s *Service) handleCreateMCPToken(w http.ResponseWriter, r *http.Request) {
	p, _ := FromContext(r.Context())
	var req struct {
		Name    string `json:"name"`
		TTLDays int    `json:"ttl_days"`
	}
	_ = httpx.DecodeJSON(r, &req, 32<<10)
	plain, info, err := s.CreateMCPToken(r.Context(), p.UserID, req.Name, req.TTLDays)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "create_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"ok":           true,
		"token":        plain,
		"token_info":   info,
		"mcp_endpoint": s.cfg.PublicBaseURL + "/mcp",
	})
}

func (s *Service) handleRevokeMCPToken(w http.ResponseWriter, r *http.Request) {
	p, _ := FromContext(r.Context())
	id := chi.URLParam(r, "id")
	if err := s.RevokeMCPToken(r.Context(), p.UserID, id); err != nil {
		httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleListHandoffTokens(w http.ResponseWriter, r *http.Request) {
	p, _ := FromContext(r.Context())
	tokens, err := s.ListHandoffTokens(r.Context(), p.UserID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "list_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"api_base_url": s.cfg.PublicBaseURL,
		"tokens":       tokens,
	})
}

func (s *Service) handleRevokeHandoffToken(w http.ResponseWriter, r *http.Request) {
	p, _ := FromContext(r.Context())
	id := chi.URLParam(r, "id")
	if err := s.RevokeHandoffToken(r.Context(), p.UserID, id); err != nil {
		httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}
