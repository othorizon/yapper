package reports

import (
	"errors"
	"net/http"
	"strings"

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
	if errors.Is(err, collab.ErrForbidden) {
		httpx.WriteError(w, http.StatusForbidden, "forbidden", "no read access to requested project")
		return
	}
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "report_query_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "report": res})
}

func (s *Service) handleRefreshDaily(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	var body struct {
		Date      string `json:"date"`
		ProjectID string `json:"project_id"`
		Member    string `json:"member"`
	}
	_ = httpx.DecodeJSON(r, &body, 32<<10)
	date := strings.TrimSpace(body.Date)
	if date == "" {
		date = s.TodayDate()
	}
	if err := s.GenerateDailyReport(r.Context(), date, false); err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "report_refresh_failed", err.Error())
		return
	}
	res, err := s.QueryReport(r.Context(), u.UserID, QueryParams{
		Date:      date,
		ProjectID: strings.TrimSpace(body.ProjectID),
		Member:    strings.TrimSpace(body.Member),
	})
	if errors.Is(err, collab.ErrForbidden) {
		httpx.WriteError(w, http.StatusForbidden, "forbidden", "no read access to requested project")
		return
	}
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "report_query_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "report": res})
}
