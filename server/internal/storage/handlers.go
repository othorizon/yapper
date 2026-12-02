package storage

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/httpx"
)

// RegisterRoutes mounts presigned direct upload & download endpoints.
func (s *Service) RegisterRoutes(r chi.Router) {
	r.Post("/api/v1/storage/presign-upload", s.handlePresignUpload)
	r.Post("/api/v1/storage/commit", s.handleCommitUpload)
	r.Get("/api/v1/storage/presign-download", s.handlePresignDownload)
	r.Get("/api/v1/storage/files", s.handleListFiles)
}

func (s *Service) handlePresignUpload(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	var req PresignUploadRequest
	if err := httpx.DecodeJSON(r, &req, 64<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	resp, err := s.PresignUpload(r.Context(), u.UserID, req)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "presign_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

func (s *Service) handleCommitUpload(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	var req CommitUploadRequest
	if err := httpx.DecodeJSON(r, &req, 256<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	rec, err := s.CommitUpload(r.Context(), u.UserID, req)
	if err != nil {
		if errors.Is(err, ErrFileNotFound) {
			httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, "commit_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "file": rec})
}

func (s *Service) handlePresignDownload(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	fileID := r.URL.Query().Get("file_id")
	if fileID == "" {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "file_id is required")
		return
	}
	dlURL, rec, err := s.PresignDownload(r.Context(), u.UserID, fileID)
	if err != nil {
		switch {
		case errors.Is(err, ErrFileNotFound):
			httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
		case errors.Is(err, ErrFileForbidden):
			httpx.WriteError(w, http.StatusForbidden, "forbidden", err.Error())
		default:
			httpx.WriteError(w, http.StatusInternalServerError, "presign_download_failed", err.Error())
		}
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"file_id":            rec.ID,
		"filename":           rec.Filename,
		"content_type":       rec.ContentType,
		"size_bytes":         rec.SizeBytes,
		"download_url":       dlURL,
		"expires_in_seconds": int(s.presignTTL.Seconds()),
	})
}

func (s *Service) handleListFiles(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	cat := r.URL.Query().Get("category")
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			limit = n
		}
	}
	files, err := s.ListFiles(r.Context(), u.UserID, cat, limit)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "list_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "files": files})
}
