package assets

import (
	"encoding/json"
	"errors"
	"fmt"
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

// RegisterRoutes mounts member voice asset endpoints.
func (p *Pipeline) RegisterRoutes(r chi.Router) {
	r.Post("/api/v1/assets/voice/finalize", p.handleFinalize)
	r.Get("/api/v1/assets/voice", p.handleList)
	r.Post("/api/v1/assets/voice/batch-delete", p.handleBatchDelete)
	r.Post("/api/v1/assets/voice/batch-move", p.handleBatchMove)
	r.Get("/api/v1/assets/voice/{take_id}/audio-url", p.handleAudioURL)
	r.Patch("/api/v1/assets/voice/{take_id}", p.handleMove)
	r.Delete("/api/v1/assets/voice/{take_id}", p.handleDelete)
}

// RegisterAdminRoutes mounts admin/Hindsight voice asset export endpoints.
func (p *Pipeline) RegisterAdminRoutes(r chi.Router) {
	r.Get("/api/v1/admin/assets/voice", p.handleAdminList)
	r.Get("/api/v1/admin/assets/voice/{take_id}/audio-url", p.handleAdminAudioURL)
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
	q := r.URL.Query()
	query := UserSyncQuery{
		HistoryFilter:  HistoryFilterFrom(q.Get),
		IncludeDeleted: parseQueryBool(q.Get("include_deleted")),
		Page:           1,
		PageSize:       100,
	}
	if raw := strings.TrimSpace(q.Get("page")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			query.Page = n
		}
	}
	if raw := strings.TrimSpace(q.Get("page_size")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			query.PageSize = n
		}
	} else if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			query.PageSize = n
		}
	}
	if raw := strings.TrimSpace(q.Get("after_updated_at")); raw != "" {
		if t, ok := parseFilterTime(raw, false); ok {
			query.AfterUpdatedAt = &t
		}
	}
	items, total, err := p.ListForUserSync(r.Context(), u.UserID, query)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "list_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"assets":      items,
		"total":       total,
		"page":        query.Page,
		"page_size":   query.PageSize,
		"server_time": time.Now().UTC().Format(time.RFC3339Nano),
	})
}

func (p *Pipeline) handleAudioURL(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	takeID := chi.URLParam(r, "take_id")
	dlURL, err := p.PresignAudioURL(r.Context(), u.UserID, takeID, 10*time.Minute)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.WriteError(w, http.StatusNotFound, "not_found", "audio not found")
		return
	}
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "presign_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"take_id":            takeID,
		"download_url":       dlURL,
		"expires_in_seconds": 600,
	})
}

// handleMove moves one of the caller's takes: body {"project_id": "<id>" | null},
// null meaning Unassigned.
func (p *Pipeline) handleMove(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	var body map[string]json.RawMessage
	if err := httpx.DecodeJSON(r, &body, 16<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	raw, ok := body["project_id"]
	if !ok {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "project_id is required (null for Unassigned)")
		return
	}
	var target *string
	if err := json.Unmarshal(raw, &target); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "project_id must be a string or null")
		return
	}
	asset, err := p.MoveToProject(r.Context(), u.UserID, chi.URLParam(r, "take_id"), target)
	switch {
	case errors.Is(err, ErrTakeNotFound):
		httpx.WriteError(w, http.StatusNotFound, "not_found", "dictation not found")
	case errors.Is(err, ErrProjectNotWritable):
		httpx.WriteError(w, http.StatusForbidden, "forbidden", "you cannot add to that project")
	case err != nil:
		httpx.WriteError(w, http.StatusInternalServerError, "move_failed", err.Error())
	default:
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "asset": asset})
	}
}

func (p *Pipeline) handleDelete(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	takeID := chi.URLParam(r, "take_id")
	deleted, err := p.DeleteByTakeID(r.Context(), u.UserID, takeID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "delete_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"take_id": takeID,
		"deleted": deleted,
	})
}

// batchBody selects the takes of a batch action: "take_ids", or "filter" (the
// history list's source_type, project_id, q, from and to) for every take that
// matches it, up to MaxFilteredBatch.
type batchBody struct {
	TakeIDs []string                   `json:"take_ids"`
	Filter  map[string]json.RawMessage `json:"filter"`
	Project json.RawMessage            `json:"project_id"` // absent = nil, null = "null"
}

func (b batchBody) selection() (TakeSelection, error) {
	sel := TakeSelection{TakeIDs: b.TakeIDs}
	if b.Filter != nil {
		if len(b.TakeIDs) > 0 {
			return sel, fmt.Errorf("%w: send take_ids or filter, not both", ErrBadFilter)
		}
		f, err := ParseBatchFilter(b.Filter)
		if err != nil {
			return sel, err
		}
		sel.Filter = &f
	}
	return sel, nil
}

func writeTooMany(w http.ResponseWriter) {
	httpx.WriteJSON(w, http.StatusUnprocessableEntity, map[string]any{
		"ok":    false,
		"code":  "too_many",
		"error": "more dictations match than one action can take",
		"limit": MaxFilteredBatch,
	})
}

// handleBatchDelete deletes the selected takes. It answers 500 when any take
// could not be deleted (listing them), so clients retry; deleting is idempotent.
func (p *Pipeline) handleBatchDelete(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	var body batchBody
	if err := httpx.DecodeJSON(r, &body, 256<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	sel, err := body.selection()
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_filter", err.Error())
		return
	}
	res, err := p.BatchDelete(r.Context(), u.UserID, sel)
	switch {
	case errors.Is(err, ErrTooManyTakes):
		writeTooMany(w)
	case err != nil:
		httpx.WriteError(w, http.StatusInternalServerError, "batch_delete_failed", err.Error())
	case len(res.Failed) > 0:
		httpx.WriteJSON(w, http.StatusInternalServerError, map[string]any{
			"ok":              false,
			"code":            "batch_delete_failed",
			"error":           "some dictations could not be deleted",
			"deleted_count":   res.Count,
			"failed_take_ids": res.Failed,
		})
	default:
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"ok":              true,
			"deleted_count":   res.Count,
			"failed_take_ids": res.Failed,
		})
	}
}

// handleBatchMove moves the selected takes: body {"project_id": "<id>" | null}
// plus "take_ids" or "filter". Like handleBatchDelete it answers 500 when any
// take could not be moved, listing them; moving again is harmless.
func (p *Pipeline) handleBatchMove(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	var body batchBody
	if err := httpx.DecodeJSON(r, &body, 256<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if len(body.Project) == 0 {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "project_id is required (null for Unassigned)")
		return
	}
	var target *string
	if err := json.Unmarshal(body.Project, &target); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "project_id must be a string or null")
		return
	}
	sel, err := body.selection()
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_filter", err.Error())
		return
	}
	res, err := p.BatchMove(r.Context(), u.UserID, sel, target)
	switch {
	case errors.Is(err, ErrTooManyTakes):
		writeTooMany(w)
	case errors.Is(err, ErrProjectNotWritable):
		httpx.WriteError(w, http.StatusForbidden, "forbidden", "you cannot add to that project")
	case err != nil:
		httpx.WriteError(w, http.StatusInternalServerError, "batch_move_failed", err.Error())
	case len(res.Failed) > 0:
		httpx.WriteJSON(w, http.StatusInternalServerError, map[string]any{
			"ok":              false,
			"code":            "batch_move_failed",
			"error":           "some dictations could not be moved",
			"moved_count":     res.Count,
			"failed_take_ids": res.Failed,
		})
	default:
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"ok":              true,
			"moved_count":     res.Count,
			"failed_take_ids": res.Failed,
		})
	}
}

func (p *Pipeline) handleAdminList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := AdminListFilter{
		Page:                 1,
		PageSize:             20,
		ProjectID:            strings.TrimSpace(q.Get("project_id")),
		SourceType:           strings.TrimSpace(q.Get("source_type")),
		MemoryStatus:         strings.TrimSpace(q.Get("memory_status")),
		PersonalMemoryStatus: strings.TrimSpace(q.Get("personal_memory_status")),
		ProjectMemoryStatus:  strings.TrimSpace(q.Get("project_memory_status")),
		Query:                strings.TrimSpace(q.Get("q")),
		IncludeDeleted:       parseQueryBool(q.Get("include_deleted")),
	}
	if raw := strings.TrimSpace(q.Get("user_id")); raw != "" {
		uid, err := uuid.Parse(raw)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid user_id")
			return
		}
		filter.UserID = &uid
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

	items, total, err := p.ListAdminPaged(r.Context(), filter)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "list_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"assets":    items,
		"total":     total,
		"page":      filter.Page,
		"page_size": filter.PageSize,
	})
}

func (p *Pipeline) handleAdminAudioURL(w http.ResponseWriter, r *http.Request) {
	takeID := chi.URLParam(r, "take_id")
	dlURL, err := p.PresignAudioURLAdmin(r.Context(), takeID, 10*time.Minute)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.WriteError(w, http.StatusNotFound, "not_found", "audio not found")
		return
	}
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "presign_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"take_id":            takeID,
		"download_url":       dlURL,
		"expires_in_seconds": 600,
	})
}

func parseQueryBool(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func parseFilterTime(raw string, endOfDay bool) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, true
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
