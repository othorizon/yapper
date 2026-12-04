package auth

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/blurt/team-server/internal/httpx"
)

type ctxKey struct{}
type handoffCtxKey struct{}

// WithPrincipal attaches Principal to the request context.
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

// FromContext retrieves the authenticated Principal from ctx.
func FromContext(ctx context.Context) (*Principal, bool) {
	p, ok := ctx.Value(ctxKey{}).(*Principal)
	return p, ok && p != nil
}

// WithHandoffPrincipal attaches a scoped HandoffPrincipal to the request context.
func WithHandoffPrincipal(ctx context.Context, hp *HandoffPrincipal) context.Context {
	return context.WithValue(ctx, handoffCtxKey{}, hp)
}

// HandoffFromContext retrieves the authenticated HandoffPrincipal from ctx.
func HandoffFromContext(ctx context.Context) (*HandoffPrincipal, bool) {
	hp, ok := ctx.Value(handoffCtxKey{}).(*HandoffPrincipal)
	return hp, ok && hp != nil
}

// RequireUser authenticates via Bearer JWT or HttpOnly web session cookie.
func (s *Service) RequireUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := extractBearer(r)
		if raw == "" {
			if c, err := r.Cookie(WebSessionCookieName); err == nil {
				raw = strings.TrimSpace(c.Value)
			}
		}
		if raw == "" {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
			return
		}
		claims, err := ParseAccessToken(s.cfg, raw)
		if err != nil {
			httpx.WriteError(w, http.StatusUnauthorized, "auth_expired", err.Error())
			return
		}
		uid, err := uuid.Parse(claims.Subject)
		if err != nil {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "invalid user id in token")
			return
		}
		u, err := s.GetUserByID(r.Context(), uid)
		if err != nil {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "user not found")
			return
		}
		if u.Status != "active" {
			httpx.WriteError(w, http.StatusForbidden, "account_disabled", "user account is disabled")
			return
		}
		next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), u)))
	})
}

// RequireAdmin verifies the authenticated principal has role == "admin".
func RequireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := FromContext(r.Context())
		if !ok {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
			return
		}
		if p.Role != "admin" {
			httpx.WriteError(w, http.StatusForbidden, "forbidden", "admin role required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireMCPToken authenticates Streamable HTTP /mcp calls via personal `blt_mcp_...` Bearer token.
func (s *Service) RequireMCPToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := extractBearer(r)
		if raw == "" {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "missing MCP bearer token")
			return
		}
		u, err := s.AuthenticateMCPToken(r.Context(), raw)
		if err != nil {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", err.Error())
			return
		}
		next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), u)))
	})
}

// RequireHandoffToken authenticates scoped Agent HTTP API calls via temporary `blt_ho_...` Bearer token.
func (s *Service) RequireHandoffToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := extractBearer(r)
		if raw == "" {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "missing handoff bearer token")
			return
		}
		hp, err := s.AuthenticateHandoffToken(r.Context(), raw)
		if err != nil {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", err.Error())
			return
		}
		next.ServeHTTP(w, r.WithContext(WithHandoffPrincipal(r.Context(), hp)))
	})
}

func extractBearer(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(h) > 7 && strings.EqualFold(h[:7], "Bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}
