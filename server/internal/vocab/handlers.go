package vocab

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/httpx"
)

// RegisterMemberRoutes mounts the client conflict-free vocabulary sync endpoint.
func (s *Service) RegisterMemberRoutes(r chi.Router) {
	r.Post("/api/v1/vocab/sync", s.handleSync)
}

// RegisterAdminRoutes mounts admin team vocabulary management endpoints.
func (s *Service) RegisterAdminRoutes(r chi.Router) {
	r.Get("/api/v1/admin/vocab/team", s.handleAdminListTeam)
	r.Post("/api/v1/admin/vocab/team", s.handleAdminCreateTeam)
	r.Patch("/api/v1/admin/vocab/team/{id}", s.handleAdminUpdateTeam)
	r.Delete("/api/v1/admin/vocab/team/{id}", s.handleAdminDeleteTeam)
}

func (s *Service) handleSync(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	var req SyncRequest
	if err := httpx.DecodeJSON(r, &req, 2<<20); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	res, err := s.Sync(r.Context(), u.UserID, req)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "vocab_sync_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"terms":       res.Terms,
		"overrides":   res.Overrides,
		"server_time": res.ServerTime,
	})
}

func (s *Service) handleAdminListTeam(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := TeamListFilter{
		Page:     1,
		PageSize: 20,
		Query:    strings.TrimSpace(q.Get("q")),
		Source:   strings.TrimSpace(q.Get("source")),
	}
	if raw := strings.TrimSpace(q.Get("page")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			f.Page = n
		}
	}
	if raw := strings.TrimSpace(q.Get("page_size")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			if n > 100 {
				n = 100
			}
			f.PageSize = n
		}
	}
	terms, total, err := s.ListTeamVocabPaged(r.Context(), f)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "list_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"terms":     terms,
		"total":     total,
		"page":      f.Page,
		"page_size": f.PageSize,
	})
}

func (s *Service) handleAdminCreateTeam(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Term       string   `json:"term"`
		SoundsLike []string `json:"sounds_like"`
	}
	if err := httpx.DecodeJSON(r, &body, 64<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	t, err := s.CreateTeamVocab(r.Context(), body.Term, body.SoundsLike)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "create_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"ok": true, "term": t})
}

func (s *Service) handleAdminUpdateTeam(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var body struct {
		Term       *string   `json:"term"`
		SoundsLike *[]string `json:"sounds_like"`
		State      *string   `json:"state"`
	}
	if err := httpx.DecodeJSON(r, &body, 64<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	t, err := s.UpdateTeamVocab(r.Context(), id, body.Term, body.SoundsLike, body.State)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.WriteError(w, http.StatusNotFound, "not_found", "team vocab term not found")
		return
	}
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "update_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "term": t})
}

func (s *Service) handleAdminDeleteTeam(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := s.DeleteTeamVocab(r.Context(), id); err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "delete_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}
