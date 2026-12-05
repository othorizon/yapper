package reports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blurt/team-server/internal/collab"
	"github.com/blurt/team-server/internal/httpx"
	"github.com/blurt/team-server/internal/memory"
	"github.com/blurt/team-server/internal/proxy"
)

// ReportEntry is one traceable bullet inside a daily report section.
type ReportEntry struct {
	Text        string `json:"text"`
	AuthorID    string `json:"author_id,omitempty"`
	AuthorName  string `json:"author_name,omitempty"`
	ProjectID   string `json:"project_id,omitempty"`
	ProjectName string `json:"project_name,omitempty"`
	SourceRef   string `json:"source_ref,omitempty"`
	Timestamp   string `json:"timestamp,omitempty"`
}

// ReportSections structures a daily report by category.
type ReportSections struct {
	Completed  []ReportEntry `json:"completed"`
	InProgress []ReportEntry `json:"in_progress"`
	Decisions  []ReportEntry `json:"decisions"`
	Risks      []ReportEntry `json:"risks"`
	Activity   []ReportEntry `json:"activity"`
}

// DailyReportRow is one stored daily report snapshot.
type DailyReportRow struct {
	ID           string         `json:"id"`
	ReportDate   string         `json:"report_date"`
	Scope        string         `json:"scope"`
	ProjectID    *string        `json:"project_id,omitempty"`
	ProjectName  string         `json:"project_name,omitempty"`
	Status       string         `json:"status"`
	ContentMD    string         `json:"content_md"`
	Sections     ReportSections `json:"sections"`
	SourceRefs   []string       `json:"source_refs"`
	HindsightDoc string         `json:"hindsight_doc,omitempty"`
	GeneratedAt  time.Time      `json:"generated_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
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
	StartDate  string           `json:"start_date"`
	EndDate    string           `json:"end_date"`
	Timezone   string           `json:"timezone"`
	Status     string           `json:"status"`
	ProjectID  string           `json:"project_id,omitempty"`
	Member     string           `json:"member,omitempty"`
	ContentMD  string           `json:"content_md"`
	Sections   ReportSections   `json:"sections"`
	Days       []DailyReportRow `json:"days"`
	GeneratedAt time.Time       `json:"generated_at"`
}

// Options configures timezone and background scheduling for daily reports.
type Options struct {
	Timezone     string
	FinalizeHour int
	StartWorkers bool
}

// Service manages pre-aggregated team & project daily reports.
type Service struct {
	pool         *pgxpool.Pool
	proxy        *proxy.Service
	collab       *collab.Service
	memory       *memory.Service
	logger       *slog.Logger
	loc          *time.Location
	tzName       string
	finalizeHour int

	stopOnce sync.Once
	stopCh   chan struct{}
	wg       sync.WaitGroup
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
	s := &Service{
		pool:         pool,
		proxy:        proxySvc,
		collab:       collabSvc,
		memory:       memSvc,
		logger:       logger,
		loc:          loc,
		tzName:       tz,
		finalizeHour: fh,
		stopCh:       make(chan struct{}),
	}
	if opts.StartWorkers {
		s.wg.Add(1)
		go s.schedulerLoop()
	}
	return s
}

// Stop stops the background report scheduler cleanly.
func (s *Service) Stop() {
	s.stopOnce.Do(func() { close(s.stopCh) })
	s.wg.Wait()
}

// TodayDate returns today's YYYY-MM-DD in the configured team timezone.
func (s *Service) TodayDate() string {
	return time.Now().In(s.loc).Format("2006-01-02")
}

func (s *Service) schedulerLoop() {
	defer s.wg.Done()
	ticker := time.NewTicker(30 * time.Minute)
	defer ticker.Stop()
	lastFinalizedDate := ""
	for {
		select {
		case <-ticker.C:
			now := time.Now().In(s.loc)
			today := now.Format("2006-01-02")
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			if err := s.GenerateDailyReport(ctx, today, false); err != nil {
				s.logger.Warn("intraday daily report refresh failed", "date", today, "err", err)
			}
			if now.Hour() >= s.finalizeHour {
				yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")
				if lastFinalizedDate != yesterday {
					if err := s.GenerateDailyReport(ctx, yesterday, true); err != nil {
						s.logger.Warn("finalize yesterday report failed", "date", yesterday, "err", err)
					} else {
						lastFinalizedDate = yesterday
					}
				}
			}
			cancel()
		case <-s.stopCh:
			return
		}
	}
}

func (s *Service) dayBounds(dateStr string) (time.Time, time.Time, error) {
	t, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(dateStr), s.loc)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("invalid date %q (expected YYYY-MM-DD)", dateStr)
	}
	start := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, s.loc)
	return start.UTC(), start.AddDate(0, 0, 1).UTC(), nil
}

// GenerateDailyReport computes and persists the team public report and per-shared-project reports for dateStr.
func (s *Service) GenerateDailyReport(ctx context.Context, dateStr string, finalize bool) error {
	startUTC, endUTC, err := s.dayBounds(dateStr)
	if err != nil {
		return err
	}

	// 1. Collect team-eligible voice work summaries for this day.
	teamSections := ReportSections{
		Completed:  []ReportEntry{},
		InProgress: []ReportEntry{},
		Decisions:  []ReportEntry{},
		Risks:      []ReportEntry{},
		Activity:   []ReportEntry{},
	}
	teamRefs := []string{}

	vRows, err := s.pool.Query(ctx, `
		SELECT v.take_id, v.user_id, COALESCE(u.display_name, u.email), v.timestamp, v.team_summary
		FROM voice_assets v
		LEFT JOIN users u ON u.id = v.user_id
		WHERE v.deleted_at IS NULL
		  AND v.team_memory_status = 'included'
		  AND v.team_summary <> ''
		  AND v.timestamp >= $1 AND v.timestamp < $2
		ORDER BY v.timestamp ASC
	`, startUTC, endUTC)
	if err != nil {
		return err
	}
	for vRows.Next() {
		var takeID, authorName, summary string
		var uid uuid.UUID
		var ts time.Time
		if err := vRows.Scan(&takeID, &uid, &authorName, &ts, &summary); err == nil {
			entry := ReportEntry{
				Text:       strings.TrimSpace(summary),
				AuthorID:   uid.String(),
				AuthorName: authorName,
				SourceRef:  "voice:" + takeID,
				Timestamp:  ts.In(s.loc).Format("15:04"),
			}
			classifyVoiceEntry(&teamSections, entry)
			teamRefs = append(teamRefs, "voice:"+takeID)
		}
	}
	vRows.Close()

	// 2. Collect collaboration items updated on this day, separated into per-shared-project buckets.
	projectSections := map[string]*ReportSections{}
	projectNames := map[string]string{}
	projectRefs := map[string][]string{}

	iRows, err := s.pool.Query(ctx, `
		SELECT i.id, i.item_code, i.owner_id, COALESCE(u.display_name, u.email),
		       i.project_id, COALESCE(p.name, ''), COALESCE(p.visibility, 'private'),
		       i.visibility, i.kind, i.state, i.title, i.work_meta, i.updated_at
		FROM items i
		LEFT JOIN users u ON u.id = i.owner_id
		LEFT JOIN projects p ON p.id = i.project_id
		WHERE i.deleted_at IS NULL
		  AND i.state <> 'discarded'
		  AND i.updated_at >= $1 AND i.updated_at < $2
		ORDER BY i.updated_at ASC
	`, startUTC, endUTC)
	if err != nil {
		return err
	}
	for iRows.Next() {
		var (
			itemID, itemCode, ownerName, projName, projVis, itemVis, kind, state, title string
			ownerID                                                                     uuid.UUID
			projectID                                                                   *string
			workBytes                                                                   []byte
			updatedAt                                                                   time.Time
		)
		if err := iRows.Scan(
			&itemID, &itemCode, &ownerID, &ownerName,
			&projectID, &projName, &projVis, &itemVis, &kind, &state, &title, &workBytes, &updatedAt,
		); err != nil {
			continue
		}
		if projectID == nil || *projectID == "" || projVis != "shared" {
			// Private items / private projects are never placed into public team reports.
			continue
		}
		pid := *projectID
		ps, ok := projectSections[pid]
		if !ok {
			ps = &ReportSections{
				Completed:  []ReportEntry{},
				InProgress: []ReportEntry{},
				Decisions:  []ReportEntry{},
				Risks:      []ReportEntry{},
				Activity:   []ReportEntry{},
			}
			projectSections[pid] = ps
			projectNames[pid] = projName
		}

		text := fmt.Sprintf("[%s] %s (%s)", itemCode, title, state)
		if len(workBytes) > 0 && string(workBytes) != "{}" {
			var wm map[string]any
			if json.Unmarshal(workBytes, &wm) == nil {
				if pr, _ := wm["pr"].(string); strings.TrimSpace(pr) != "" {
					text += " · PR: " + strings.TrimSpace(pr)
				}
				if note, _ := wm["note"].(string); strings.TrimSpace(note) != "" {
					text += " · " + strings.TrimSpace(note)
				}
			}
		}
		entry := ReportEntry{
			Text:        text,
			AuthorID:    ownerID.String(),
			AuthorName:  ownerName,
			ProjectID:   pid,
			ProjectName: projName,
			SourceRef:   "item:" + itemCode,
			Timestamp:   updatedAt.In(s.loc).Format("15:04"),
		}
		switch state {
		case "done", "to_verify":
			ps.Completed = append(ps.Completed, entry)
		case "in_progress":
			ps.InProgress = append(ps.InProgress, entry)
		default:
			if kind == "bug" {
				ps.Risks = append(ps.Risks, entry)
			} else {
				ps.Activity = append(ps.Activity, entry)
			}
		}
		projectRefs[pid] = append(projectRefs[pid], "item:"+itemCode)
	}
	iRows.Close()

	status := "updating"
	if finalize {
		status = "finalized"
	}

	// 3. Persist public team daily report.
	teamMD := s.renderOrPolishReport(ctx, dateStr, "团队公共动态", teamSections)
	teamDoc := ""
	if finalize && s.memory != nil && s.memory.Enabled() && !sectionsEmpty(teamSections) {
		teamDoc = "daily_report:" + dateStr
		_ = s.memory.Client().UpsertDocument(ctx, memory.TeamBankID, memory.DocumentItem{
			DocumentID: teamDoc,
			Content:    teamMD,
			Timestamp:  endUTC.Add(-time.Second).Format(time.RFC3339),
			Tags:       []string{"visibility:team", "source:daily_report"},
			Metadata:   map[string]any{"report_date": dateStr, "scope": "team"},
		})
	}
	if err := s.upsertReportRow(ctx, dateStr, "team", nil, nil, status, teamMD, teamSections, teamRefs, teamDoc); err != nil {
		return err
	}

	// 4. Persist each active shared project's daily report.
	for pid, ps := range projectSections {
		projMD := s.renderOrPolishReport(ctx, dateStr, "项目："+projectNames[pid], *ps)
		projDoc := ""
		if finalize && s.memory != nil && s.memory.Enabled() && !sectionsEmpty(*ps) {
			projDoc = fmt.Sprintf("daily_report:%s:project:%s", dateStr, pid)
			_ = s.memory.Client().UpsertDocument(ctx, memory.TeamBankID, memory.DocumentItem{
				DocumentID: projDoc,
				Content:    projMD,
				Timestamp:  endUTC.Add(-time.Second).Format(time.RFC3339),
				Tags:       []string{"project:" + pid, "source:daily_report"},
				Metadata:   map[string]any{"report_date": dateStr, "scope": "project", "project_id": pid},
			})
		}
		pidCopy := pid
		if err := s.upsertReportRow(ctx, dateStr, "project", &pidCopy, nil, status, projMD, *ps, projectRefs[pid], projDoc); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) upsertReportRow(
	ctx context.Context,
	reportDate, scope string,
	projectID *string,
	userID *uuid.UUID,
	status, contentMD string,
	sections ReportSections,
	refs []string,
	hindsightDoc string,
) error {
	secBytes, _ := json.Marshal(sections)
	if refs == nil {
		refs = []string{}
	}
	refBytes, _ := json.Marshal(refs)
	_, err := s.pool.Exec(ctx, `
		INSERT INTO daily_reports (id, report_date, scope, project_id, user_id, status, content_md, sections_json, source_refs, hindsight_doc, generated_at, updated_at)
		VALUES ($1, $2::date, $3, $4, $5, $6, $7, $8, $9, $10, now(), now())
		ON CONFLICT (report_date, scope, COALESCE(project_id, ''), COALESCE(user_id, '00000000-0000-0000-0000-000000000000'::uuid))
		DO UPDATE SET
			status = CASE WHEN daily_reports.status = 'finalized' AND EXCLUDED.status = 'updating' THEN 'finalized' ELSE EXCLUDED.status END,
			content_md = EXCLUDED.content_md,
			sections_json = EXCLUDED.sections_json,
			source_refs = EXCLUDED.source_refs,
			hindsight_doc = CASE WHEN EXCLUDED.hindsight_doc <> '' THEN EXCLUDED.hindsight_doc ELSE daily_reports.hindsight_doc END,
			generated_at = now(),
			updated_at = now()
	`, httpx.NewULID(), reportDate, scope, projectID, userID, status, contentMD, secBytes, refBytes, hindsightDoc)
	return err
}

// QueryReport returns an ACL-trimmed daily or multi-day report for userID.
func (s *Service) QueryReport(ctx context.Context, userID uuid.UUID, p QueryParams) (*QueryResponse, error) {
	today := s.TodayDate()
	startDate := strings.TrimSpace(p.StartDate)
	endDate := strings.TrimSpace(p.EndDate)
	if startDate == "" && endDate == "" {
		d := strings.TrimSpace(p.Date)
		if d == "" {
			d = today
		}
		startDate = d
		endDate = d
	} else if startDate == "" {
		startDate = endDate
	} else if endDate == "" {
		endDate = startDate
	}

	st, err := time.Parse("2006-01-02", startDate)
	if err != nil {
		return nil, fmt.Errorf("invalid start_date %q", startDate)
	}
	et, err := time.Parse("2006-01-02", endDate)
	if err != nil {
		return nil, fmt.Errorf("invalid end_date %q", endDate)
	}
	if et.Before(st) {
		return nil, fmt.Errorf("end_date must be >= start_date")
	}
	if et.Sub(st) > 31*24*time.Hour {
		return nil, fmt.Errorf("date range cannot exceed 31 days")
	}

	// Enforce project ACL if caller requested a specific project.
	projectID := strings.TrimSpace(p.ProjectID)
	if projectID != "" && s.collab != nil {
		acc, err := s.collab.ResolveProjectAccess(ctx, userID, projectID)
		if err != nil || !acc.CanRead() {
			return nil, collab.ErrForbidden
		}
	}

	// Resolve optional member filter.
	var memberFilterID string
	if m := strings.TrimSpace(p.Member); m != "" {
		uid, err := s.resolveMember(ctx, userID, m)
		if err != nil {
			return nil, err
		}
		memberFilterID = uid.String()
	}

	// On-demand refresh if today is in range and missing or stale (> 15m).
	if !st.After(mustDate(today)) && !et.Before(mustDate(today)) {
		var genAt time.Time
		err := s.pool.QueryRow(ctx, `
			SELECT generated_at FROM daily_reports
			WHERE report_date = $1::date AND scope = 'team' AND project_id IS NULL AND user_id IS NULL
			LIMIT 1
		`, today).Scan(&genAt)
		if err != nil || time.Since(genAt) > 15*time.Minute {
			_ = s.GenerateDailyReport(ctx, today, false)
		}
	}

	// Determine caller's accessible project IDs for ACL trimming.
	allowedProjects := map[string]bool{}
	if projectID != "" {
		allowedProjects[projectID] = true
	} else if s.collab != nil {
		pids, err := s.collab.ListAccessibleProjectIDs(ctx, userID)
		if err != nil {
			return nil, err
		}
		for _, pid := range pids {
			allowedProjects[pid] = true
		}
	}

	rows, err := s.pool.Query(ctx, `
		SELECT r.id, to_char(r.report_date, 'YYYY-MM-DD'), r.scope, r.project_id, COALESCE(p.name, ''),
		       r.status, r.content_md, r.sections_json, r.source_refs, r.hindsight_doc, r.generated_at, r.updated_at
		FROM daily_reports r
		LEFT JOIN projects p ON p.id = r.project_id
		WHERE r.report_date >= $1::date AND r.report_date <= $2::date
		  AND r.scope IN ('team', 'project')
		ORDER BY r.report_date DESC, r.scope ASC
	`, startDate, endDate)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	merged := ReportSections{
		Completed:  []ReportEntry{},
		InProgress: []ReportEntry{},
		Decisions:  []ReportEntry{},
		Risks:      []ReportEntry{},
		Activity:   []ReportEntry{},
	}
	days := make([]DailyReportRow, 0)
	overallStatus := "finalized"
	var latestGen time.Time

	for rows.Next() {
		var (
			d                   DailyReportRow
			secBytes, refBytes  []byte
		)
		if err := rows.Scan(
			&d.ID, &d.ReportDate, &d.Scope, &d.ProjectID, &d.ProjectName,
			&d.Status, &d.ContentMD, &secBytes, &refBytes, &d.HindsightDoc, &d.GeneratedAt, &d.UpdatedAt,
		); err != nil {
			return nil, err
		}
		// ACL filter: if project_id requested, skip public team rows and non-matching projects.
		if projectID != "" {
			if d.Scope != "project" || d.ProjectID == nil || *d.ProjectID != projectID {
				continue
			}
		} else if d.Scope == "project" {
			if d.ProjectID == nil || !allowedProjects[*d.ProjectID] {
				continue
			}
		}

		_ = json.Unmarshal(secBytes, &d.Sections)
		_ = json.Unmarshal(refBytes, &d.SourceRefs)
		if memberFilterID != "" {
			d.Sections = filterSectionsByMember(d.Sections, memberFilterID)
			d.ContentMD = RenderDeterministicMarkdown(d.ReportDate, d.ProjectName, d.Sections)
		}
		if d.Status != "finalized" {
			overallStatus = "updating"
		}
		if d.GeneratedAt.After(latestGen) {
			latestGen = d.GeneratedAt
		}
		mergeSections(&merged, d.Sections)
		days = append(days, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(days) == 0 {
		overallStatus = "empty"
	}

	title := "团队工作日报"
	if startDate != endDate {
		title = fmt.Sprintf("团队工作汇总（%s 至 %s）", startDate, endDate)
	} else {
		title = fmt.Sprintf("团队工作日报（%s）", startDate)
	}
	renderedMD := RenderDeterministicMarkdown(title, "", merged)

	return &QueryResponse{
		StartDate:   startDate,
		EndDate:     endDate,
		Timezone:    s.tzName,
		Status:      overallStatus,
		ProjectID:   projectID,
		Member:      strings.TrimSpace(p.Member),
		ContentMD:   renderedMD,
		Sections:    merged,
		Days:        days,
		GeneratedAt: latestGen,
	}, nil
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
		return uuid.Nil, fmt.Errorf("member %q not found", member)
	}
	return uid, nil
}

func (s *Service) renderOrPolishReport(ctx context.Context, dateStr, subtitle string, sec ReportSections) string {
	det := RenderDeterministicMarkdown(dateStr, subtitle, sec)
	if s.proxy == nil || sectionsEmpty(sec) {
		return det
	}
	messages := []map[string]string{
		{
			"role": "system",
			"content": "You format structured team daily progress notes into a clean, concise Chinese Markdown daily report preserving all member names, [item_code] references, and facts. Do not invent facts or omit references.",
		},
		{
			"role":    "user",
			"content": det,
		},
	}
	polished, _, err := s.proxy.SystemChatCompletion(ctx, "", "report", messages, 1200, false)
	if err != nil || strings.TrimSpace(polished) == "" {
		if err != nil && !errors.Is(err, proxy.ErrProviderNotConfigured) {
			s.logger.Warn("daily report LLM polish fell back to deterministic markdown", "date", dateStr, "err", err)
		}
		return det
	}
	return strings.TrimSpace(polished)
}

// RenderDeterministicMarkdown builds a clean Markdown daily report directly from structured sections.
func RenderDeterministicMarkdown(heading, subtitle string, sec ReportSections) string {
	var sb strings.Builder
	if subtitle != "" {
		fmt.Fprintf(&sb, "## %s · %s\n\n", heading, subtitle)
	} else {
		fmt.Fprintf(&sb, "## %s\n\n", heading)
	}
	if sectionsEmpty(sec) {
		sb.WriteString("当日暂无已纳入团队动态的工作记录。\n")
		return sb.String()
	}

	writeSection := func(title string, list []ReportEntry) {
		if len(list) == 0 {
			return
		}
		fmt.Fprintf(&sb, "### %s\n", title)
		for _, e := range list {
			meta := []string{}
			if e.AuthorName != "" {
				meta = append(meta, e.AuthorName)
			}
			if e.ProjectName != "" {
				meta = append(meta, e.ProjectName)
			}
			if e.Timestamp != "" {
				meta = append(meta, e.Timestamp)
			}
			prefix := ""
			if len(meta) > 0 {
				prefix = "**" + strings.Join(meta, " · ") + "**："
			}
			fmt.Fprintf(&sb, "- %s%s\n", prefix, e.Text)
		}
		sb.WriteString("\n")
	}

	writeSection("核心完成与交付", sec.Completed)
	writeSection("推进中工作", sec.InProgress)
	writeSection("关键技术决策与讨论", sec.Decisions)
	writeSection("风险与阻塞项", sec.Risks)
	writeSection("工作动态明细", sec.Activity)

	// Member overview summary
	byMember := map[string]int{}
	for _, list := range [][]ReportEntry{sec.Completed, sec.InProgress, sec.Decisions, sec.Risks, sec.Activity} {
		for _, e := range list {
			name := e.AuthorName
			if name == "" {
				name = "未署名"
			}
			byMember[name]++
		}
	}
	if len(byMember) > 0 {
		names := make([]string, 0, len(byMember))
		for k := range byMember {
			names = append(names, k)
		}
		sort.Strings(names)
		parts := make([]string, 0, len(names))
		for _, n := range names {
			parts = append(parts, fmt.Sprintf("%s（%d 条）", n, byMember[n]))
		}
		fmt.Fprintf(&sb, "### 成员活跃统计\n- %s\n", strings.Join(parts, " · "))
	}
	return strings.TrimSpace(sb.String())
}

func classifyVoiceEntry(sec *ReportSections, e ReportEntry) {
	lower := strings.ToLower(e.Text)
	switch {
	case strings.Contains(e.Text, "完成") || strings.Contains(e.Text, "修复") || strings.Contains(e.Text, "上线") || strings.Contains(lower, "merged") || strings.Contains(lower, "fixed"):
		sec.Completed = append(sec.Completed, e)
	case strings.Contains(e.Text, "决策") || strings.Contains(e.Text, "方案") || strings.Contains(e.Text, "确定") || strings.Contains(lower, "decided"):
		sec.Decisions = append(sec.Decisions, e)
	case strings.Contains(e.Text, "阻塞") || strings.Contains(e.Text, "风险") || strings.Contains(e.Text, "超时") || strings.Contains(lower, "blocked"):
		sec.Risks = append(sec.Risks, e)
	default:
		sec.Activity = append(sec.Activity, e)
	}
}

func sectionsEmpty(sec ReportSections) bool {
	return len(sec.Completed)+len(sec.InProgress)+len(sec.Decisions)+len(sec.Risks)+len(sec.Activity) == 0
}

func filterSectionsByMember(sec ReportSections, memberID string) ReportSections {
	filter := func(in []ReportEntry) []ReportEntry {
		out := make([]ReportEntry, 0, len(in))
		for _, e := range in {
			if e.AuthorID == memberID {
				out = append(out, e)
			}
		}
		return out
	}
	return ReportSections{
		Completed:  filter(sec.Completed),
		InProgress: filter(sec.InProgress),
		Decisions:  filter(sec.Decisions),
		Risks:      filter(sec.Risks),
		Activity:   filter(sec.Activity),
	}
}

func mergeSections(dst *ReportSections, src ReportSections) {
	dst.Completed = append(dst.Completed, src.Completed...)
	dst.InProgress = append(dst.InProgress, src.InProgress...)
	dst.Decisions = append(dst.Decisions, src.Decisions...)
	dst.Risks = append(dst.Risks, src.Risks...)
	dst.Activity = append(dst.Activity, src.Activity...)
}

func mustDate(d string) time.Time {
	t, _ := time.Parse("2006-01-02", d)
	return t
}
