package collab

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/httpx"
)

// RegisterRoutes mounts Cloud Projects, Items, and 2-level ACL sharing routes.
func (s *Service) RegisterRoutes(r chi.Router) {
	r.Get("/api/v1/projects", s.handleListProjects)
	r.Post("/api/v1/projects", s.handleCreateProject)
	r.Patch("/api/v1/projects/{id}", s.handleUpdateProject)
	r.Delete("/api/v1/projects/{id}", s.handleDeleteProject)
	r.Get("/api/v1/projects/{id}/shares", s.handleListProjectShares)
	r.Put("/api/v1/projects/{id}/shares", s.handleUpsertProjectShare)
	r.Delete("/api/v1/projects/{id}/shares/{targetUserID}", s.handleRemoveProjectShare)
	r.Get("/api/v1/projects/{id}/notes", s.handleListProjectNotes)
	r.Delete("/api/v1/projects/{id}/notes/{note_id}", s.handleDeleteProjectNote)

	r.Get("/api/v1/items", s.handleListItems)
	r.Post("/api/v1/items", s.handleCreateItem)
	r.Post("/api/v1/items/project-share", s.handleBatchProjectShare)
	r.Get("/api/v1/items/{id}", s.handleGetItem)
	r.Patch("/api/v1/items/{id}", s.handleUpdateItem)
	r.Delete("/api/v1/items/{id}", s.handleDeleteItem)
	r.Post("/api/v1/items/{id}/state", s.handleItemState)
	r.Get("/api/v1/items/{id}/shares", s.handleListItemShares)
	r.Put("/api/v1/items/{id}/shares", s.handleUpsertItemShare)
	r.Delete("/api/v1/items/{id}/shares/{targetUserID}", s.handleRemoveItemShare)

	r.Post("/api/v1/handoff", s.handleCreateHandoff)
}

// RegisterAdminRoutes mounts admin-console project and note read endpoints
// (caller must wrap with auth.RequireAdmin).
func (s *Service) RegisterAdminRoutes(r chi.Router) {
	r.Get("/api/v1/admin/projects", s.handleAdminListProjects)
	r.Get("/api/v1/admin/projects/{id}/notes", s.handleAdminListProjectNotes)
}

func (s *Service) handleAdminListProjects(w http.ResponseWriter, r *http.Request) {
	list, err := s.ListAllProjects(r.Context())
	if err != nil {
		writeCollabErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "projects": list})
}

func (s *Service) handleListProjects(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	list, err := s.ListProjects(r.Context(), u.UserID)
	if err != nil {
		writeCollabErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "projects": list})
}

func (s *Service) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	var in CreateProjectInput
	if err := httpx.DecodeJSON(r, &in, 32<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	p, err := s.CreateProject(r.Context(), u.UserID, in)
	if err != nil {
		writeCollabErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"ok": true, "project": p})
}

func (s *Service) handleUpdateProject(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	var in UpdateProjectInput
	if err := httpx.DecodeJSON(r, &in, 32<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	p, err := s.UpdateProject(r.Context(), u.UserID, chi.URLParam(r, "id"), in)
	if err != nil {
		writeCollabErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "project": p})
}

func (s *Service) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	if err := s.DeleteProject(r.Context(), u.UserID, chi.URLParam(r, "id")); err != nil {
		writeCollabErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleListProjectShares(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	shares, err := s.ListProjectShares(r.Context(), u.UserID, chi.URLParam(r, "id"))
	if err != nil {
		writeCollabErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "shares": shares})
}

func (s *Service) handleUpsertProjectShare(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	var req struct {
		TargetUserID string `json:"target_user_id"`
		Permission   string `json:"permission"`
	}
	if err := httpx.DecodeJSON(r, &req, 16<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	targetID, err := uuid.Parse(req.TargetUserID)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid target_user_id")
		return
	}
	if err := s.UpsertProjectShare(r.Context(), u.UserID, chi.URLParam(r, "id"), targetID, req.Permission); err != nil {
		writeCollabErr(w, err)
		return
	}
	shares, _ := s.ListProjectShares(r.Context(), u.UserID, chi.URLParam(r, "id"))
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "shares": shares})
}

func (s *Service) handleRemoveProjectShare(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	targetID, err := uuid.Parse(chi.URLParam(r, "targetUserID"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid targetUserID")
		return
	}
	if err := s.RemoveProjectShare(r.Context(), u.UserID, chi.URLParam(r, "id"), targetID); err != nil {
		writeCollabErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleListItems(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	qs := r.URL.Query()
	limit := 200
	if raw := qs.Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			limit = n
		}
	}
	incDiscarded := strings.EqualFold(qs.Get("include_discarded"), "true") || qs.Get("include_discarded") == "1"
	q := ListItemsQuery{
		Scope:            qs.Get("scope"),
		ProjectID:        qs.Get("project_id"),
		States:           splitQueryMulti(qs["state"]),
		Kinds:            splitQueryMulti(qs["kind"]),
		Query:            qs.Get("query"),
		IncludeDiscarded: incDiscarded,
		Limit:            limit,
	}
	items, err := s.ListItems(r.Context(), u.UserID, q)
	if err != nil {
		writeCollabErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "items": items})
}

func (s *Service) handleCreateItem(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	var in CreateItemInput
	if err := httpx.DecodeJSON(r, &in, 512<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	it, err := s.CreateItem(r.Context(), u.UserID, in)
	if err != nil {
		writeCollabErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"ok": true, "item": it})
}

func (s *Service) handleBatchProjectShare(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	var req struct {
		ItemIDs       []string `json:"item_ids"`
		ProjectShared bool     `json:"project_shared"`
	}
	if err := httpx.DecodeJSON(r, &req, 128<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	items, err := s.SetItemsProjectShared(r.Context(), u.UserID, req.ItemIDs, req.ProjectShared)
	if err != nil {
		writeCollabErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "items": items})
}

func (s *Service) handleGetItem(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	it, err := s.GetItem(r.Context(), u.UserID, chi.URLParam(r, "id"))
	if err != nil {
		writeCollabErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "item": it})
}

func (s *Service) handleUpdateItem(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	var in UpdateItemInput
	if err := httpx.DecodeJSON(r, &in, 512<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	it, err := s.UpdateItem(r.Context(), u.UserID, chi.URLParam(r, "id"), in)
	if err != nil {
		writeCollabErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "item": it})
}

func (s *Service) handleDeleteItem(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	if err := s.DeleteItem(r.Context(), u.UserID, chi.URLParam(r, "id")); err != nil {
		writeCollabErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleItemState(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	var req struct {
		State           string         `json:"state"`
		ExpectedVersion *int           `json:"expected_version,omitempty"`
		Note            string         `json:"note,omitempty"`
		Commit          string         `json:"commit,omitempty"`
		PR              string         `json:"pr,omitempty"`
		Agent           string         `json:"agent,omitempty"`
		WorkMeta        map[string]any `json:"work_meta,omitempty"`
	}
	if err := httpx.DecodeJSON(r, &req, 64<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	wm := map[string]any{}
	for k, v := range req.WorkMeta {
		wm[k] = v
	}
	if req.Note != "" {
		wm["note"] = req.Note
	}
	if req.Commit != "" {
		wm["commit"] = req.Commit
	}
	if req.PR != "" {
		wm["pr"] = req.PR
	}
	if req.Agent != "" {
		wm["agent"] = req.Agent
	}
	it, err := s.UpdateItem(r.Context(), u.UserID, chi.URLParam(r, "id"), UpdateItemInput{
		ExpectedVersion: req.ExpectedVersion,
		State:           &req.State,
		WorkMeta:        wm,
	})
	if err != nil {
		writeCollabErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "item": it})
}

func (s *Service) handleListItemShares(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	shares, err := s.ListItemShares(r.Context(), u.UserID, chi.URLParam(r, "id"))
	if err != nil {
		writeCollabErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "shares": shares})
}

func (s *Service) handleUpsertItemShare(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	var req struct {
		TargetUserID string `json:"target_user_id"`
		Permission   string `json:"permission"`
	}
	if err := httpx.DecodeJSON(r, &req, 16<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	targetID, err := uuid.Parse(req.TargetUserID)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid target_user_id")
		return
	}
	if err := s.UpsertItemShare(r.Context(), u.UserID, chi.URLParam(r, "id"), targetID, req.Permission); err != nil {
		writeCollabErr(w, err)
		return
	}
	shares, _ := s.ListItemShares(r.Context(), u.UserID, chi.URLParam(r, "id"))
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "shares": shares})
}

func (s *Service) handleRemoveItemShare(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	targetID, err := uuid.Parse(chi.URLParam(r, "targetUserID"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid targetUserID")
		return
	}
	if err := s.RemoveItemShare(r.Context(), u.UserID, chi.URLParam(r, "id"), targetID); err != nil {
		writeCollabErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleCreateHandoff(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	var in HandoffInput
	if err := httpx.DecodeJSON(r, &in, 64<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	res, err := s.CreateHandoff(r.Context(), u.UserID, in)
	if err != nil {
		writeCollabErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func writeCollabErr(w http.ResponseWriter, err error) {
	var confirm *ConfirmRequiredError
	switch {
	case errors.As(err, &confirm):
		httpx.WriteJSON(w, http.StatusConflict, map[string]any{
			"ok":       false,
			"code":     "confirm_required",
			"error":    err.Error(),
			"affected": confirm.Affected,
		})
	case errors.Is(err, ErrNotFound):
		httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, ErrForbidden):
		httpx.WriteError(w, http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, ErrVersionConflict):
		httpx.WriteError(w, http.StatusConflict, "version_conflict", err.Error())
	case errors.Is(err, ErrAttachmentsNotReady):
		httpx.WriteError(w, http.StatusConflict, "attachments_not_ready", err.Error())
	case errors.Is(err, ErrInvalidInput):
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
	default:
		httpx.WriteError(w, http.StatusInternalServerError, "server_error", err.Error())
	}
}

func splitQueryMulti(raw []string) []string {
	var out []string
	for _, s := range raw {
		for _, p := range strings.Split(s, ",") {
			if t := strings.TrimSpace(p); t != "" {
				out = append(out, t)
			}
		}
	}
	return out
}
