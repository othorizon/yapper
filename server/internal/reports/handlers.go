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

// RegisterRoutes mounts member daily report and project overview endpoints.
func (s *Service) RegisterRoutes(r chi.Router) {
	r.Get("/api/v1/reports/daily", s.handleGetDaily)
	r.Post("/api/v1/reports/daily/refresh", s.handleRefreshDaily)
	r.Get("/api/v1/reports/overview", s.handleGetOverview)
	r.Post("/api/v1/reports/overview/refresh", s.handleRefreshOverview)
}

// RegisterAdminRoutes mounts admin-console daily report and project overview endpoints
// across all projects regardless of visibility (caller must wrap with auth.RequireAdmin).
func (s *Service) RegisterAdminRoutes(r chi.Router) {
	r.Get("/api/v1/admin/reports/daily", s.handleAdminGetDaily)
	r.Post("/api/v1/admin/reports/daily/refresh", s.handleAdminRefreshDaily)
	r.Get("/api/v1/admin/reports/overview", s.handleAdminGetOverview)
	r.Post("/api/v1/admin/reports/overview/refresh", s.handleAdminRefreshOverview)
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

// handleGetOverview reads standing project overviews; it never triggers a refresh.
func (s *Service) handleGetOverview(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	res, err := s.QueryOverview(r.Context(), u.UserID, strings.TrimSpace(r.URL.Query().Get("project_id")))
	if err != nil {
		writeReportErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "overview": res})
}

// handleRefreshOverview refreshes project overviews the caller owns now, then returns them.
func (s *Service) handleRefreshOverview(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	var body struct {
		ProjectID string `json:"project_id"`
	}
	_ = httpx.DecodeJSON(r, &body, 32<<10)
	projectID := strings.TrimSpace(body.ProjectID)
	_, err := s.RefreshOverview(r.Context(), u.UserID, projectID, time.Now())
	if err != nil && !allOverviewDegraded(err) {
		writeReportErr(w, err)
		return
	}
	res, qErr := s.QueryOverview(r.Context(), u.UserID, projectID)
	if qErr != nil {
		writeReportErr(w, qErr)
		return
	}
	if allOverviewDegraded(err) && !res.Degraded {
		res.Degraded = true
		if s.memory == nil || !s.memory.Enabled() {
			res.DegradedReason = "disabled"
			res.Notice = overviewDisabledNotice
		} else {
			res.DegradedReason = "unreachable"
			res.Notice = overviewUnreachableNotice
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "overview": res})
}

func (s *Service) handleAdminGetDaily(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	q := r.URL.Query()
	res, err := s.QueryReportAdmin(r.Context(), u.UserID, QueryParams{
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

func (s *Service) handleAdminRefreshDaily(w http.ResponseWriter, r *http.Request) {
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
	refreshedIDs, err := s.RefreshReportsAdmin(r.Context(), body.ProjectID, date, now)
	if err != nil {
		writeReportErr(w, err)
		return
	}
	res, err := s.QueryReportAdmin(r.Context(), u.UserID, QueryParams{
		Date:      date,
		ProjectID: strings.TrimSpace(body.ProjectID),
		Member:    strings.TrimSpace(body.Member),
	})
	if err != nil {
		writeReportErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":                    true,
		"report":                res,
		"refreshed_project_ids": refreshedIDs,
	})
}

func (s *Service) handleAdminGetOverview(w http.ResponseWriter, r *http.Request) {
	res, err := s.QueryOverviewAdmin(r.Context(), strings.TrimSpace(r.URL.Query().Get("project_id")))
	if err != nil {
		writeReportErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "overview": res})
}

func (s *Service) handleAdminRefreshOverview(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProjectID string `json:"project_id"`
	}
	_ = httpx.DecodeJSON(r, &body, 32<<10)
	projectID := strings.TrimSpace(body.ProjectID)
	refreshedIDs, err := s.RefreshOverviewAdmin(r.Context(), projectID, time.Now())
	if err != nil && !allOverviewDegraded(err) {
		writeReportErr(w, err)
		return
	}
	res, qErr := s.QueryOverviewAdmin(r.Context(), projectID)
	if qErr != nil {
		writeReportErr(w, qErr)
		return
	}
	if allOverviewDegraded(err) && !res.Degraded {
		res.Degraded = true
		if s.memory == nil || !s.memory.Enabled() {
			res.DegradedReason = "disabled"
			res.Notice = overviewDisabledNotice
		} else {
			res.DegradedReason = "unreachable"
			res.Notice = overviewUnreachableNotice
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":                    true,
		"overview":              res,
		"refreshed_project_ids": refreshedIDs,
	})
}

// allOverviewDegraded reports whether err is non-nil and every leaf error in a
// possibly joined error tree is ErrOverviewDegraded. If any real internal or DB
// error occurred alongside a degraded project, it returns false so the handler
// surfaces a 500 instead of silently returning 200 degraded.
func allOverviewDegraded(err error) bool {
	if err == nil {
		return false
	}
	if err == ErrOverviewDegraded {
		return true
	}
	if u, ok := err.(interface{ Unwrap() []error }); ok {
		sub := u.Unwrap()
		if len(sub) == 0 {
			return false
		}
		for _, e := range sub {
			if !allOverviewDegraded(e) {
				return false
			}
		}
		return true
	}
	if u, ok := err.(interface{ Unwrap() error }); ok {
		if inner := u.Unwrap(); inner != nil {
			return allOverviewDegraded(inner)
		}
	}
	return false
}

func writeReportErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotOwner):
		httpx.WriteError(w, http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, collab.ErrNotFound):
		httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, collab.ErrForbidden):
		httpx.WriteError(w, http.StatusForbidden, "forbidden", "no read access to requested project")
	case errors.Is(err, ErrReportOff):
		httpx.WriteError(w, http.StatusConflict, "daily_report_off", err.Error())
	case errors.Is(err, ErrOverviewOff):
		httpx.WriteError(w, http.StatusConflict, "overview_off", err.Error())
	case errors.Is(err, ErrInvalidInput):
		httpx.WriteError(w, http.StatusBadRequest, "invalid_input", err.Error())
	default:
		httpx.WriteError(w, http.StatusInternalServerError, "report_failed", err.Error())
	}
}
