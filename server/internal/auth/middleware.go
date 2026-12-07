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

// AuthError says why a request failed user authentication, as RequireUser reports it.
type AuthError struct {
	Status  int
	Code    string
	Message string
}

func (e *AuthError) Error() string { return e.Message }

// Write sends the error as the standard JSON error body.
func (e *AuthError) Write(w http.ResponseWriter) {
	httpx.WriteError(w, e.Status, e.Code, e.Message)
}

// AuthenticateUser resolves the Bearer JWT or HttpOnly web session cookie on r to an
// active user. It is RequireUser without the middleware, for handlers that accept
// another credential as well (e.g. a release download ticket).
func (s *Service) AuthenticateUser(r *http.Request) (*Principal, *AuthError) {
	return s.authenticateUser(nil, r)
}

func (s *Service) authenticateUser(w http.ResponseWriter, r *http.Request) (*Principal, *AuthError) {
	raw := ExtractBearer(r)
	if raw == "" {
		if c, err := r.Cookie(WebSessionCookieName); err == nil {
			raw = strings.TrimSpace(c.Value)
			if strings.HasPrefix(raw, webSessionPrefix) {
				return s.webSessionUser(r.Context(), w, raw)
			}
			// Cookies issued before the migration remain valid until their JWT expires.
		}
	}
	if raw == "" {
		return nil, &AuthError{http.StatusUnauthorized, "unauthorized", "authentication required"}
	}
	claims, err := ParseAccessToken(s.cfg, raw)
	if err != nil {
		return nil, &AuthError{http.StatusUnauthorized, "auth_expired", err.Error()}
	}
	uid, err := uuid.Parse(claims.Subject)
	if err != nil {
		return nil, &AuthError{http.StatusUnauthorized, "unauthorized", "invalid user id in token"}
	}
	return s.ActiveUser(r.Context(), uid)
}

// ActiveUser loads a user and checks that the account is still active.
func (s *Service) ActiveUser(ctx context.Context, uid uuid.UUID) (*Principal, *AuthError) {
	u, err := s.GetUserByID(ctx, uid)
	if err != nil {
		return nil, &AuthError{http.StatusUnauthorized, "unauthorized", "user not found"}
	}
	if u.Status != "active" {
		return nil, &AuthError{http.StatusForbidden, "account_disabled", "user account is disabled"}
	}
	return u, nil
}

// RequireUser authenticates via Bearer JWT or HttpOnly web session cookie.
func (s *Service) RequireUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, aerr := s.authenticateUser(w, r)
		if aerr != nil {
			aerr.Write(w)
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
		raw := ExtractBearer(r)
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
		raw := ExtractBearer(r)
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

// ExtractBearer extracts the raw token from an Authorization: Bearer header.
func ExtractBearer(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(h) > 7 && strings.EqualFold(h[:7], "Bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}
