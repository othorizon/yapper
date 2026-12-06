package reports

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/collab"
	"github.com/blurt/team-server/internal/httpx"
)

// RegisterRoutes mounts member daily report endpoints.
func (s *Service) RegisterRoutes(r chi.Router) {
	r.Get("/api/v1/reports/daily", s.handleGetDaily)
	r.Post("/api/v1/reports/daily/refresh", s.handleRefreshDaily)
}

// handleGetDaily reads stored reports; it never generates one.
func (s *Service) handleGetDaily(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	q := r.URL.Query()
	res, err := s.QueryReport(r.Context(), u.UserID, QueryParams{
		Date:      strings.TrimSpace(q.Get("date")),
		StartDate: strings.TrimSpace(q.Get("start_date")),
		EndDate:   strings.TrimSpace(q.Get("end_date")),
		ProjectID: strings.TrimSpace(q.Get("project_id")),
		Member:    strings.TrimSpace(q.Get("member")),
	})
	if err != nil {
		writeReportErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "report": res})
}

// handleRefreshDaily regenerates reports the caller owns now, then returns them.
func (s *Service) handleRefreshDaily(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	var body struct {
		Date      string `json:"date"`
		ProjectID string `json:"project_id"`
		Member    string `json:"member"`
	}
	_ = httpx.DecodeJSON(r, &body, 32<<10)
	now := time.Now()
	date := strings.TrimSpace(body.Date)
	if date == "" {
		date = s.DateOf(now)
	}
	if _, err := s.RefreshReports(r.Context(), u.UserID, body.ProjectID, date, now); err != nil {
		writeReportErr(w, err)
		return
	}
	res, err := s.QueryReport(r.Context(), u.UserID, QueryParams{
		Date:      date,
		ProjectID: strings.TrimSpace(body.ProjectID),
		Member:    strings.TrimSpace(body.Member),
	})
	if err != nil {
		writeReportErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "report": res})
}

func writeReportErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotOwner):
		httpx.WriteError(w, http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, collab.ErrForbidden):
		httpx.WriteError(w, http.StatusForbidden, "forbidden", "no read access to requested project")
	case errors.Is(err, ErrReportOff):
		httpx.WriteError(w, http.StatusConflict, "daily_report_off", err.Error())
	case errors.Is(err, ErrInvalidInput):
		httpx.WriteError(w, http.StatusBadRequest, "invalid_input", err.Error())
	default:
		httpx.WriteError(w, http.StatusInternalServerError, "report_failed", err.Error())
	}
}
