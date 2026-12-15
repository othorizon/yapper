package users

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/httpx"
)

// RegisterMemberRoutes mounts bootstrap, preferences & team directory endpoints for authenticated users.
func (s *Service) RegisterMemberRoutes(r chi.Router) {
	r.Get("/api/v1/bootstrap", s.handleBootstrap)
	r.Get("/api/v1/me/preferences", s.handleGetPreferences)
	r.Patch("/api/v1/me/preferences", s.handleUpdatePreferences)
	r.Get("/api/v1/models", s.handleModels)
	r.Get("/api/v1/team/members", s.handleTeamMembers)
}

// RegisterAdminRoutes mounts admin management endpoints (caller must wrap with auth.RequireAdmin).
func (s *Service) RegisterAdminRoutes(r chi.Router) {
	r.Get("/api/v1/admin/users", s.handleAdminListUsers)
	r.Patch("/api/v1/admin/users/{id}", s.handleAdminUpdateUser)
	r.Get("/api/v1/admin/provider", s.handleAdminGetProvider)
	r.Put("/api/v1/admin/provider", s.handleAdminUpdateProvider)
	r.Get("/api/v1/admin/usage/ledger", s.handleAdminUsageLedger)
}

func (s *Service) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.FromContext(r.Context())
	u, err := s.GetUser(r.Context(), p.UserID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "user_load_failed", err.Error())
		return
	}
	prov, err := s.GetProviderSettings(r.Context())
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "provider_load_failed", err.Error())
		return
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"user": u,
		"preferences": UserPreferences{
			StructureLevel: NormalizeStructureLevel(u.StructureLevel),
		},
		"quota": map[string]any{
			"token_limit":           u.TokenLimit,
			"token_used":            u.TokenUsed,
			"token_remaining":       maxInt64(0, u.TokenLimit-u.TokenUsed),
			"asr_seconds_limit":     u.ASRSecondsLimit,
			"asr_seconds_used":      u.ASRSecondsUsed,
			"asr_seconds_remaining": maxInt64(0, u.ASRSecondsLimit-u.ASRSecondsUsed),
		},
		"models": map[string]any{
			"provider":        prov.Provider,
			"proxy_base_url":  s.cfg.PublicBaseURL + "/api/v1/proxy",
			"asr_base_url":    s.cfg.PublicBaseURL + "/api/v1/asr/transcribe",
			"polish_base_url": s.cfg.PublicBaseURL + "/api/v1/dictation/polish",
			"defaults": map[string]string{
				"asr":            prov.DefaultASR,
				"polish":         prov.DefaultText,
				"structure_high": prov.DefaultStructureHigh,
				"translate":      prov.DefaultText,
				"vision":         prov.DefaultVision,
			},
			"available": prov.Models,
		},
		"storage": map[string]any{
			"mode":                  "presigned",
			"mandatory":             true,
			"oss_configured":        s.cfg.OSSConfigured(),
			"user_prefix":           "users/" + u.ID.String(),
			"max_single_part_bytes": 16 * 1024 * 1024,
			"multipart_chunk_bytes": 8 * 1024 * 1024,
		},
		"mcp": map[string]any{
			"endpoint": s.cfg.PublicBaseURL + "/mcp",
		},
	})
}

func (s *Service) handleGetPreferences(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.FromContext(r.Context())
	u, err := s.GetUser(r.Context(), p.UserID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "user_load_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true,
		"preferences": UserPreferences{
			StructureLevel: NormalizeStructureLevel(u.StructureLevel),
		},
	})
}

func (s *Service) handleUpdatePreferences(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.FromContext(r.Context())
	var in UpdateUserPreferencesInput
	if err := httpx.DecodeJSON(r, &in, 16<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	prefs, err := s.UpdateUserPreferences(r.Context(), p.UserID, in)
	if err != nil {
		switch {
		case errors.Is(err, ErrInvalidPreference):
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		case errors.Is(err, pgx.ErrNoRows):
			httpx.WriteError(w, http.StatusNotFound, "not_found", "user not found")
		default:
			httpx.WriteError(w, http.StatusInternalServerError, "update_failed", err.Error())
		}
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"preferences": prefs,
	})
}

func (s *Service) handleModels(w http.ResponseWriter, r *http.Request) {
	prov, err := s.GetProviderSettings(r.Context())
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "provider_load_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"provider": prov.Provider,
		"defaults": map[string]string{
			"asr":            prov.DefaultASR,
			"polish":         prov.DefaultText,
			"structure_high": prov.DefaultStructureHigh,
			"translate":      prov.DefaultText,
			"vision":         prov.DefaultVision,
		},
		"models": prov.Models,
	})
}

func (s *Service) handleTeamMembers(w http.ResponseWriter, r *http.Request) {
	members, err := s.ListTeamMembers(r.Context())
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "list_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "members": members})
}

func (s *Service) handleAdminListUsers(w http.ResponseWriter, r *http.Request) {
	list, err := s.ListUsers(r.Context())
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "list_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "users": list})
}

func (s *Service) handleAdminUpdateUser(w http.ResponseWriter, r *http.Request) {
	uid, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid user id")
		return
	}
	var in AdminUpdateUserInput
	if err := httpx.DecodeJSON(r, &in, 32<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	u, err := s.UpdateUser(r.Context(), uid, in)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "update_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "user": u})
}

func (s *Service) handleAdminGetProvider(w http.ResponseWriter, r *http.Request) {
	prov, err := s.GetProviderSettings(r.Context())
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "load_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "provider": prov})
}

func (s *Service) handleAdminUpdateProvider(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.FromContext(r.Context())
	var in UpdateProviderInput
	if err := httpx.DecodeJSON(r, &in, 128<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	prov, err := s.UpdateProviderSettings(r.Context(), p.UserID, in)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "update_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "provider": prov})
}

func (s *Service) handleAdminUsageLedger(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := UsageLedgerFilter{
		Page:     1,
		PageSize: 20,
		JobType:  strings.TrimSpace(q.Get("job_type")),
		Model:    strings.TrimSpace(q.Get("model")),
	}
	if raw := strings.TrimSpace(q.Get("user_id")); raw != "" {
		if strings.EqualFold(raw, "system") {
			filter.SystemOnly = true
		} else {
			uid, err := uuid.Parse(raw)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid user_id")
				return
			}
			filter.UserID = &uid
		}
	}
	if raw := strings.TrimSpace(q.Get("page")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			filter.Page = n
		}
	}
	if raw := strings.TrimSpace(q.Get("page_size")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			if n > 100 {
				n = 100
			}
			filter.PageSize = n
		}
	} else if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			if n > 500 {
				n = 500
			}
			filter.PageSize = n
		}
	}
	if t, ok := parseFilterTime(q.Get("from"), false); ok {
		filter.From = &t
	}
	if t, ok := parseFilterTime(q.Get("to"), true); ok {
		filter.To = &t
	}

	rows, total, err := s.ListUsageLedgerPaged(r.Context(), filter)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "list_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"entries":   rows,
		"total":     total,
		"page":      filter.Page,
		"page_size": filter.PageSize,
	})
}

func parseFilterTime(raw string, endOfDay bool) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		if endOfDay {
			return t.Add(24*time.Hour - time.Nanosecond), true
		}
		return t, true
	}
	return time.Time{}, false
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
