package organize

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/collab"
	"github.com/blurt/team-server/internal/httpx"
)

// RegisterRoutes mounts Cloud Organize job endpoints.
func (s *Service) RegisterRoutes(r chi.Router) {
	r.Post("/api/v1/organize/jobs", s.handleSubmit)
	r.Get("/api/v1/organize/jobs/{id}", s.handleGet)
}

func (s *Service) handleSubmit(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	var in JobInput
	if err := httpx.DecodeJSON(r, &in, 2<<20); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	job, err := s.Submit(r.Context(), u.UserID, in)
	if err != nil {
		if errors.Is(err, collab.ErrForbidden) {
			httpx.WriteError(w, http.StatusForbidden, "forbidden", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, "submit_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"ok": true, "job": job})
}

func (s *Service) handleGet(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	job, err := s.GetJob(r.Context(), u.UserID, chi.URLParam(r, "id"))
	if err != nil {
		if errors.Is(err, collab.ErrNotFound) {
			httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "load_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "job": job})
}
