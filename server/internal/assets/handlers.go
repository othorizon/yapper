package assets

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/httpx"
)

// RegisterRoutes mounts member voice asset endpoints.
func (p *Pipeline) RegisterRoutes(r chi.Router) {
	r.Post("/api/v1/assets/voice/finalize", p.handleFinalize)
	r.Get("/api/v1/assets/voice", p.handleList)
}

// RegisterAdminRoutes mounts admin/Hindsight voice asset export endpoints.
func (p *Pipeline) RegisterAdminRoutes(r chi.Router) {
	r.Get("/api/v1/admin/assets/voice", p.handleAdminList)
}

func (p *Pipeline) handleFinalize(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	var in FinalizeInput
	if err := httpx.DecodeJSON(r, &in, 512<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	asset, err := p.Finalize(r.Context(), u.UserID, in)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "finalize_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "asset": asset})
}

func (p *Pipeline) handleList(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			limit = n
		}
	}
	items, err := p.List(r.Context(), &u.UserID, "", limit)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "list_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "assets": items})
}

func (p *Pipeline) handleAdminList(w http.ResponseWriter, r *http.Request) {
	limit := 200
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			limit = n
		}
	}
	status := r.URL.Query().Get("memory_status")
	items, err := p.List(r.Context(), nil, status, limit)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "list_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "assets": items})
}
