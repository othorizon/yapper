// Package reports keeps project daily reports: one report per (project, date) for
// projects whose owner turned the daily report on. Reports are generated only by
// scheduler rounds (UpdateReports / FinalizeReports) and by the owner's manual
// refresh; reading them never generates (docs/design/hindsight-memory.md §6.1).
package reports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blurt/team-server/internal/collab"
	"github.com/blurt/team-server/internal/memory"
	"github.com/blurt/team-server/internal/proxy"
)

// MaxRangeDays is the longest date range one query may ask for.
const MaxRangeDays = 31

// defaultMaxCascadeRegens caps how many report regenerations one round runs per
// project before deferring remaining cascade dates to the next round.
const defaultMaxCascadeRegens = 20

// ErrReportOff is returned when the caller asks for a project whose daily report is off.
var ErrReportOff = errors.New("daily report is off for this project")

// ErrInvalidInput marks a bad date or date range.
var ErrInvalidInput = errors.New("invalid input")

// ErrNotOwner is returned when a member asks to refresh reports they do not own.
var ErrNotOwner = errors.New("only the project owner can refresh its daily report")

type notOwnerError string

func (e notOwnerError) Error() string        { return string(e) }
func (e notOwnerError) Is(target error) bool { return target == ErrNotOwner }

// ProgressEntry is one line of progress in the report's main view. Standalone
// entries are one piece of progress; a linked thread joins several records that
// the records themselves tie together, and says why in EvidenceReason.
type ProgressEntry struct {
	Kind           string   `json:"kind"` // "standalone" | "linked_thread"
	Text           string   `json:"text"`
	EvidenceReason string   `json:"evidence_reason,omitempty"`
	SourceRefs     []string `json:"source_refs"`
	AuthorIDs      []string `json:"author_ids"`
	AuthorNames    []string `json:"author_names"`
	Time           string   `json:"time,omitempty"` // HH:MM of the first record, team timezone
	// HistoryContext is what earlier reports say this progress continues; Text
	// is only today's progress. ReferencedDates are the earlier reports it
	// draws on (ascending); both are empty when the entry cites nothing.
	HistoryContext  string   `json:"history_context,omitempty"`
	ReferencedDates []string `json:"referenced_report_dates,omitempty"`
}

// DetailRecord is one dictation or item the report was built from, in time order.
type DetailRecord struct {
	Ref        string    `json:"ref"`  // "voice:<take_id>" | "item:<item_code or id>"
	Type       string    `json:"type"` // "voice" | "item"
	Time       string    `json:"time"` // HH:MM, team timezone
	At         time.Time `json:"at"`
	AuthorID   string    `json:"author_id"`
	AuthorName string    `json:"author_name"`
	Text       string    `json:"text"`
	AppName    string    `json:"app_name,omitempty"`
	ItemCode   string    `json:"item_code,omitempty"`
	State      string    `json:"state,omitempty"`
}

// MemberActivity counts one member's records in a report.
type MemberActivity struct {
	AuthorID   string `json:"author_id"`
	AuthorName string `json:"author_name"`
	Records    int    `json:"records"`
}

// ReportDetails is the report's detail part: every record and member activity.
type ReportDetails struct {
	Records []DetailRecord   `json:"records"`
	Members []MemberActivity `json:"members"`
}

// DayReport is one project's report for one date.
type DayReport struct {
	ReportDate      string          `json:"report_date"`
	Status          string          `json:"status"` // "updating" | "finalized"
	Summary         string          `json:"summary"`
	Highlights      []ProgressEntry `json:"highlights"`
	ContentMD       string          `json:"content_md"`
	Sections        ReportDetails   `json:"sections"`
	ReferencedDates []string        `json:"referenced_dates"` // earlier reports it cites, ascending
	SourceWatermark *time.Time      `json:"source_watermark,omitempty"`
	GeneratedAt     time.Time       `json:"generated_at"`
}

// ProjectReports groups one project's reports in a query answer.
type ProjectReports struct {
	ProjectID   string      `json:"project_id"`
	ProjectName string      `json:"project_name"`
	Permission  string      `json:"permission"` // the caller's access: "owner" | "write" | "read"
	Days        []DayReport `json:"days"`       // newest first
}

// QueryParams configures daily or multi-day report retrieval.
type QueryParams struct {
	Date      string `json:"date,omitempty"`
	StartDate string `json:"start_date,omitempty"`
	EndDate   string `json:"end_date,omitempty"`
	ProjectID string `json:"project_id,omitempty"`
	Member    string `json:"member,omitempty"`
}

// QueryResponse is returned to both HTTP and MCP callers.
type QueryResponse struct {
	StartDate string           `json:"start_date"`
	EndDate   string           `json:"end_date"`
	Timezone  string           `json:"timezone"`
	ProjectID string           `json:"project_id,omitempty"`
	Member    string           `json:"member,omitempty"`
	Projects  []ProjectReports `json:"projects"`
}

// Options configures the team timezone and finalize hour for daily reports.
// Rounds are run by the scheduler package.
type Options struct {
	Timezone     string
	FinalizeHour int
}

// Service manages project daily reports.
type Service struct {
	pool              *pgxpool.Pool
	proxy             *proxy.Service
	collab            *collab.Service
	memory            *memory.Service
	logger            *slog.Logger
	loc               *time.Location
	tzName            string
	finalizeHour      int
	maxRegensPerRound int
	genLocks          keyedLock
}

// SetMaxCascadeRegenerations overrides the per-round report regeneration cap
// (<= 0 restores defaultMaxCascadeRegens). Intended for tests and tuning.
func (s *Service) SetMaxCascadeRegenerations(n int) {
	s.maxRegensPerRound = n
}

func (s *Service) cascadeBudget() int {
	if s.maxRegensPerRound > 0 {
		return s.maxRegensPerRound
	}
	return defaultMaxCascadeRegens
}

// keyedLock provides per-key context-cancellable mutual exclusion with automatic
// cleanup when no goroutines hold or wait on a key.
type keyedLock struct {
	mu      sync.Mutex
	entries map[string]*keyedLockEntry
}

type keyedLockEntry struct {
	ch   chan struct{}
	refs int
}

func (k *keyedLock) Lock(ctx context.Context, key string) (func(), error) {
	k.mu.Lock()
	if k.entries == nil {
		k.entries = make(map[string]*keyedLockEntry)
	}
	e, ok := k.entries[key]
	if !ok {
		e = &keyedLockEntry{ch: make(chan struct{}, 1)}
		k.entries[key] = e
	}
	e.refs++
	k.mu.Unlock()

	select {
	case e.ch <- struct{}{}:
		return func() {
			<-e.ch
			k.mu.Lock()
			e.refs--
			if e.refs == 0 {
				delete(k.entries, key)
			}
			k.mu.Unlock()
		}, nil
	case <-ctx.Done():
		k.mu.Lock()
		e.refs--
		if e.refs == 0 {
			delete(k.entries, key)
		}
		k.mu.Unlock()
		return nil, ctx.Err()
	}
}

// NewService constructs the daily reports service.
func NewService(
	pool *pgxpool.Pool,
	proxySvc *proxy.Service,
	collabSvc *collab.Service,
	memSvc *memory.Service,
	opts Options,
	logger *slog.Logger,
) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	tz := strings.TrimSpace(opts.Timezone)
	if tz == "" {
		tz = "Asia/Shanghai"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc = time.FixedZone("Asia/Shanghai", 8*3600)
		tz = "Asia/Shanghai"
	}
	fh := opts.FinalizeHour
	if fh < 0 || fh > 23 {
		fh = 2
	}
	return &Service{
		pool:         pool,
		proxy:        proxySvc,
		collab:       collabSvc,
		memory:       memSvc,
		logger:       logger,
		loc:          loc,
		tzName:       tz,
		finalizeHour: fh,
	}
}

// TodayDate returns today's YYYY-MM-DD in the configured team timezone.
func (s *Service) TodayDate() string {
	return s.DateOf(time.Now())
}

// DateOf returns now's YYYY-MM-DD in the configured team timezone.
func (s *Service) DateOf(now time.Time) string {
	return now.In(s.loc).Format("2006-01-02")
}

// PastFinalizeHour reports whether now is at or after the daily finalize hour
// in the team timezone, i.e. whether yesterday's reports are due to be finalized.
func (s *Service) PastFinalizeHour(now time.Time) bool {
	return now.In(s.loc).Hour() >= s.finalizeHour
}

// closedAt reports whether dateStr's reports are due to be final at now: now is
// at or after the finalize hour of the following day.
func (s *Service) closedAt(dateStr string, now time.Time) bool {
	t, err := time.ParseInLocation("2006-01-02", dateStr, s.loc)
	if err != nil {
		return false
	}
	closes := time.Date(t.Year(), t.Month(), t.Day()+1, s.finalizeHour, 0, 0, 0, s.loc)
	return !now.Before(closes)
}

func (s *Service) dayBounds(dateStr string) (time.Time, time.Time, error) {
	t, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(dateStr), s.loc)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("invalid date %q (expected YYYY-MM-DD)", dateStr)
	}
	start := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, s.loc)
	return start.UTC(), start.AddDate(0, 0, 1).UTC(), nil
}

// dateRange resolves date / start_date / end_date into an inclusive range of at
// most MaxRangeDays days, defaulting to today.
func (s *Service) dateRange(p QueryParams) (string, string, error) {
	startDate := strings.TrimSpace(p.StartDate)
	endDate := strings.TrimSpace(p.EndDate)
	if startDate == "" && endDate == "" {
		d := strings.TrimSpace(p.Date)
		if d == "" {
			d = s.TodayDate()
		}
		startDate, endDate = d, d
	} else if startDate == "" {
		startDate = endDate
	} else if endDate == "" {
		endDate = startDate
	}
	st, err := time.Parse("2006-01-02", startDate)
	if err != nil {
		return "", "", fmt.Errorf("%w: invalid start_date %q", ErrInvalidInput, startDate)
	}
	et, err := time.Parse("2006-01-02", endDate)
	if err != nil {
		return "", "", fmt.Errorf("%w: invalid end_date %q", ErrInvalidInput, endDate)
	}
	if et.Before(st) {
		return "", "", fmt.Errorf("%w: end_date must be >= start_date", ErrInvalidInput)
	}
	if et.Sub(st) >= MaxRangeDays*24*time.Hour {
		return "", "", fmt.Errorf("%w: date range cannot exceed %d days", ErrInvalidInput, MaxRangeDays)
	}
	return startDate, endDate, nil
}

// QueryReport returns the daily reports userID can read. With ProjectID it needs
// read access and the project's daily report on; without, it returns every
// project the caller can read whose daily report is on, grouped by project. It
// only reads stored reports and never generates one.
func (s *Service) QueryReport(ctx context.Context, userID uuid.UUID, p QueryParams) (*QueryResponse, error) {
	projects, err := s.collab.ListProjects(ctx, userID)
	if err != nil {
		return nil, err
	}
	return s.queryReportForProjects(ctx, userID, projects, p, collab.ErrForbidden)
}

// QueryReportAdmin returns stored daily reports across all projects regardless
// of visibility for the admin console (GET /api/v1/admin/reports/daily).
// Strictly read-only: never generates a report.
func (s *Service) QueryReportAdmin(ctx context.Context, userID uuid.UUID, p QueryParams) (*QueryResponse, error) {
	projects, err := s.collab.ListAllProjects(ctx)
	if err != nil {
		return nil, err
	}
	return s.queryReportForProjects(ctx, userID, projects, p, collab.ErrNotFound)
}

func (s *Service) queryReportForProjects(ctx context.Context, userID uuid.UUID, projects []collab.Project, p QueryParams, missingErr error) (*QueryResponse, error) {
	startDate, endDate, err := s.dateRange(p)
	if err != nil {
		return nil, err
	}
	projectID := strings.TrimSpace(p.ProjectID)

	var targets []collab.Project
	for _, pr := range projects {
		if projectID != "" && pr.ID != projectID {
			continue
		}
		if projectID != "" && !pr.DailyReportEnabled {
			return nil, ErrReportOff
		}
		if pr.DailyReportEnabled {
			targets = append(targets, pr)
		}
	}
	if projectID != "" && len(targets) == 0 {
		return nil, missingErr
	}

	var memberFilterID string
	if m := strings.TrimSpace(p.Member); m != "" {
		uid, err := s.resolveMember(ctx, userID, m)
		if err != nil {
			return nil, err
		}
		memberFilterID = uid.String()
	}

	out := &QueryResponse{
		StartDate: startDate,
		EndDate:   endDate,
		Timezone:  s.tzName,
		ProjectID: projectID,
		Member:    strings.TrimSpace(p.Member),
		Projects:  []ProjectReports{},
	}
	if len(targets) == 0 {
		return out, nil
	}
	ids := make([]string, 0, len(targets))
	for _, pr := range targets {
		ids = append(ids, pr.ID)
	}
	days, err := s.loadDays(ctx, ids, startDate, endDate)
	if err != nil {
		return nil, err
	}
	for _, pr := range targets {
		list := days[pr.ID]
		if memberFilterID != "" {
			list = filterDaysByMember(list, memberFilterID, pr.Name)
		}
		if len(list) == 0 {
			continue
		}
		out.Projects = append(out.Projects, ProjectReports{
			ProjectID:   pr.ID,
			ProjectName: pr.Name,
			Permission:  pr.Permission,
			Days:        list,
		})
	}
	return out, nil
}

// loadDays reads stored reports of projectIDs in [startDate, endDate], newest first.
func (s *Service) loadDays(ctx context.Context, projectIDs []string, startDate, endDate string) (map[string][]DayReport, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT project_id, to_char(report_date, 'YYYY-MM-DD'), status, summary_text, highlights_json,
		       content_md, sections_json, referenced_dates, source_watermark, generated_at
		FROM daily_reports
		WHERE project_id = ANY($1) AND report_date >= $2::date AND report_date <= $3::date
		ORDER BY report_date DESC
	`, projectIDs, startDate, endDate)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]DayReport{}
	for rows.Next() {
		var (
			pid             string
			d               DayReport
			hlBytes, secBuf []byte
			refBuf          []byte
		)
		if err := rows.Scan(&pid, &d.ReportDate, &d.Status, &d.Summary, &hlBytes, &d.ContentMD, &secBuf, &refBuf, &d.SourceWatermark, &d.GeneratedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(hlBytes, &d.Highlights)
		_ = json.Unmarshal(secBuf, &d.Sections)
		_ = json.Unmarshal(refBuf, &d.ReferencedDates)
		normalizeDay(&d)
		out[pid] = append(out[pid], d)
	}
	return out, rows.Err()
}

func normalizeDay(d *DayReport) {
	if d.Highlights == nil {
		d.Highlights = []ProgressEntry{}
	}
	if d.Sections.Records == nil {
		d.Sections.Records = []DetailRecord{}
	}
	if d.Sections.Members == nil {
		d.Sections.Members = []MemberActivity{}
	}
	if d.ReferencedDates == nil {
		d.ReferencedDates = []string{}
	}
}

// filterDaysByMember keeps only memberID's records and the progress entries they
// took part in; days where the member did nothing are dropped.
func filterDaysByMember(days []DayReport, memberID, projectName string) []DayReport {
	out := make([]DayReport, 0, len(days))
	for _, d := range days {
		records := make([]DetailRecord, 0)
		for _, r := range d.Sections.Records {
			if r.AuthorID == memberID {
				records = append(records, r)
			}
		}
		if len(records) == 0 {
			continue
		}
		highlights := make([]ProgressEntry, 0)
		for _, h := range d.Highlights {
			for _, a := range h.AuthorIDs {
				if a == memberID {
					highlights = append(highlights, h)
					break
				}
			}
		}
		members := make([]MemberActivity, 0, 1)
		for _, m := range d.Sections.Members {
			if m.AuthorID == memberID {
				members = append(members, m)
			}
		}
		d.Highlights = highlights
		d.ReferencedDates = citedDates(highlights)
		d.Sections = ReportDetails{Records: records, Members: members}
		d.ContentMD = renderMarkdown(projectName, d.ReportDate, d.Summary, highlights, records)
		out = append(out, d)
	}
	return out
}

func (s *Service) resolveMember(ctx context.Context, self uuid.UUID, member string) (uuid.UUID, error) {
	if strings.EqualFold(member, "me") {
		return self, nil
	}
	if uid, err := uuid.Parse(member); err == nil {
		return uid, nil
	}
	var uid uuid.UUID
	err := s.pool.QueryRow(ctx, `
		SELECT id FROM users WHERE lower(email) = lower($1) OR lower(display_name) = lower($1) LIMIT 1
	`, member).Scan(&uid)
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: member %q not found", ErrInvalidInput, member)
	}
	return uid, nil
}
