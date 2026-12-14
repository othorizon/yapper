package reports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/blurt/team-server/internal/collab"
	"github.com/blurt/team-server/internal/httpx"
	"github.com/blurt/team-server/internal/memory"
	"github.com/blurt/team-server/internal/proxy"
)

// reportProject is a project whose daily report is on.
type reportProject struct {
	ID   string
	Name string
}

// itemStateLabels name item states the way the apps do.
var itemStateLabels = map[string]string{
	"new":         "新",
	"todo":        "要做",
	"handed_off":  "已交给 Agent",
	"in_progress": "进行中",
	"to_verify":   "待验证",
	"done":        "已完成",
	"wontfix":     "不做",
	"discarded":   "已丢弃",
}

// UpdateReports is a round's intraday step at now: it writes dateStr's report for
// every project whose daily report is on and that has something new since its
// last report. Unchanged projects are skipped without calling the model. A
// report whose content changed is followed by the later reports citing it.
func (s *Service) UpdateReports(ctx context.Context, dateStr string, now time.Time) error {
	return s.forEnabledProjects(ctx, func(p reportProject) error {
		return s.generateAndCascade(ctx, p, dateStr, false, false, now)
	})
}

// FinalizeReports is a round's finalize step for dateStr (yesterday at 02:00):
// every enabled project with content that day gets a finalized report, written to
// its project memory. A report that is already final and unchanged is left
// alone, so repeated rounds finalize a date once; an open report whose content
// did not change is finalized as it is, without calling the model again. A
// report whose content changed is followed by the later reports citing it.
func (s *Service) FinalizeReports(ctx context.Context, dateStr string, now time.Time) error {
	_, err := s.FinalizeReportsWithFailed(ctx, dateStr, now)
	return err
}

// FinalizeReportsWithFailed runs FinalizeReports and returns the set of project
// IDs whose finalization failed (or was cut short by context cancellation).
// If listing enabled projects itself fails, the returned map is nil alongside a
// non-nil error so callers know not to mark overviews done for the day.
func (s *Service) FinalizeReportsWithFailed(ctx context.Context, dateStr string, now time.Time) (map[string]bool, error) {
	list, err := s.enabledProjects(ctx, nil)
	if err != nil {
		return nil, err
	}
	failed := make(map[string]bool)
	var errs []error
	for _, p := range list {
		if ctx.Err() != nil {
			failed[p.ID] = true
			continue
		}
		if err := s.generateAndCascade(ctx, p, dateStr, true, false, now); err != nil {
			s.logger.Warn("daily report finalize failed", "project", p.ID, "date", dateStr, "err", err)
			failed[p.ID] = true
			errs = append(errs, fmt.Errorf("project %s: %w", p.ID, err))
		}
	}
	if ctx.Err() != nil {
		errs = append(errs, ctx.Err())
	}
	return failed, errors.Join(errs...)
}

// RefreshReports is a member's manual refresh of dateStr (default today) at now.
// With projectID the caller must own it and its daily report must be on; without,
// it refreshes every project the caller owns whose daily report is on, and
// returns ErrNotOwner when there is none. It first consumes the projects'
// pending events (regenerating the dates they touched and the reports citing
// them), then regenerates dateStr even when nothing changed, followed by the
// later reports citing it. It returns the ids of the projects it refreshed.
func (s *Service) RefreshReports(ctx context.Context, userID uuid.UUID, projectID, dateStr string, now time.Time) ([]string, error) {
	dateStr = strings.TrimSpace(dateStr)
	if dateStr == "" {
		dateStr = s.DateOf(now)
	}
	if _, _, err := s.dayBounds(dateStr); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if dateStr > s.DateOf(now) {
		return nil, fmt.Errorf("%w: date %s is in the future", ErrInvalidInput, dateStr)
	}

	var targets []reportProject
	projectID = strings.TrimSpace(projectID)
	if projectID != "" {
		acc, err := s.collab.ResolveProjectAccess(ctx, userID, projectID)
		if err != nil || !acc.IsOwner() {
			return nil, ErrNotOwner
		}
		var p reportProject
		var on bool
		if err := s.pool.QueryRow(ctx, `SELECT id, name, daily_report_enabled FROM projects WHERE id = $1 AND deleted_at IS NULL`, projectID).Scan(&p.ID, &p.Name, &on); err != nil {
			return nil, err
		}
		if !on {
			return nil, ErrReportOff
		}
		targets = []reportProject{p}
	} else {
		list, err := s.enabledProjects(ctx, &userID)
		if err != nil {
			return nil, err
		}
		if len(list) == 0 {
			return nil, ErrNotOwner
		}
		targets = list
	}

	return s.refreshReportTargets(ctx, targets, dateStr, now)
}

// RefreshReportsAdmin is the admin console's manual refresh of dateStr (default
// today) at now. With projectID it refreshes that project regardless of owner or
// visibility (404 if missing, 409 if daily report is off); without, it refreshes
// every live project whose daily report is on.
func (s *Service) RefreshReportsAdmin(ctx context.Context, projectID, dateStr string, now time.Time) ([]string, error) {
	dateStr = strings.TrimSpace(dateStr)
	if dateStr == "" {
		dateStr = s.DateOf(now)
	}
	if _, _, err := s.dayBounds(dateStr); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if dateStr > s.DateOf(now) {
		return nil, fmt.Errorf("%w: date %s is in the future", ErrInvalidInput, dateStr)
	}

	var targets []reportProject
	projectID = strings.TrimSpace(projectID)
	if projectID != "" {
		var p reportProject
		var on bool
		err := s.pool.QueryRow(ctx, `SELECT id, name, daily_report_enabled FROM projects WHERE id = $1 AND deleted_at IS NULL`, projectID).Scan(&p.ID, &p.Name, &on)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, collab.ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		if !on {
			return nil, ErrReportOff
		}
		targets = []reportProject{p}
	} else {
		list, err := s.enabledProjects(ctx, nil)
		if err != nil {
			return nil, err
		}
		targets = list
	}
	return s.refreshReportTargets(ctx, targets, dateStr, now)
}

func (s *Service) refreshReportTargets(ctx context.Context, targets []reportProject, dateStr string, now time.Time) ([]string, error) {
	final := s.closedAt(dateStr, now)
	ids := make([]string, 0, len(targets))
	var errs []error
	for _, p := range targets {
		consumed, err := s.ProcessPendingEvents(ctx, p.ID, now)
		if err != nil {
			errs = append(errs, fmt.Errorf("project %s: %w", p.ID, err))
			continue
		}
		if slices.ContainsFunc(consumed, func(r ProjectEventResult) bool { return slices.Contains(r.Dates, dateStr) }) {
			// The events already regenerated dateStr and cascaded from it.
			ids = append(ids, p.ID)
			continue
		}
		if err := s.generateAndCascade(ctx, p, dateStr, final, true, now); err != nil {
			errs = append(errs, fmt.Errorf("project %s: %w", p.ID, err))
			continue
		}
		ids = append(ids, p.ID)
	}
	return ids, errors.Join(errs...)
}

func (s *Service) forEnabledProjects(ctx context.Context, fn func(reportProject) error) error {
	list, err := s.enabledProjects(ctx, nil)
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range list {
		if err := fn(p); err != nil {
			s.logger.Warn("daily report failed", "project", p.ID, "err", err)
			errs = append(errs, fmt.Errorf("project %s: %w", p.ID, err))
		}
	}
	return errors.Join(errs...)
}

// enabledProjects lists live projects whose daily report is on, optionally only ownerID's.
func (s *Service) enabledProjects(ctx context.Context, ownerID *uuid.UUID) ([]reportProject, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, name FROM projects
		WHERE deleted_at IS NULL AND daily_report_enabled
		  AND ($1::uuid IS NULL OR owner_id = $1)
		ORDER BY created_at ASC
	`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []reportProject
	for rows.Next() {
		var p reportProject
		if err := rows.Scan(&p.ID, &p.Name); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// storedReport is what generate needs to know about an existing report row.
type storedReport struct {
	Status       string
	Watermark    *time.Time
	Summary      string
	Highlights   []ProgressEntry
	ContentMD    string
	HindsightDoc string
}

func (s *Service) loadStored(ctx context.Context, projectID, dateStr string) (*storedReport, error) {
	var r storedReport
	var hlBytes []byte
	err := s.pool.QueryRow(ctx, `
		SELECT status, source_watermark, summary_text, highlights_json, content_md, hindsight_doc
		FROM daily_reports WHERE project_id = $1 AND report_date = $2::date
	`, projectID, dateStr).Scan(&r.Status, &r.Watermark, &r.Summary, &hlBytes, &r.ContentMD, &r.HindsightDoc)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(hlBytes, &r.Highlights)
	return &r, nil
}

// generate brings p's report for dateStr up to date and reports whether its
// citable semantic content changed (created, summary/highlights changed, or
// removed), which is what makes the reports citing it follow. A day without
// content has no report (an existing one is removed). Unless force, an
// unchanged non-degraded report is left alone (or, when final, finalized as it
// is). final marks the report finalized and writes it to the project's memory;
// a report already final stays final.
func (s *Service) generate(ctx context.Context, p reportProject, dateStr string, final, force bool) (bool, error) {
	unlock, err := s.genLocks.Lock(ctx, p.ID+":"+dateStr)
	if err != nil {
		return false, err
	}
	defer unlock()

	startUTC, endUTC, err := s.dayBounds(dateStr)
	if err != nil {
		return false, err
	}
	stored, err := s.loadStored(ctx, p.ID, dateStr)
	if err != nil {
		return false, err
	}
	records, watermark, err := s.collect(ctx, p.ID, startUTC, endUTC)
	if err != nil {
		return false, err
	}
	if len(records) == 0 {
		if stored != nil {
			doc := stored.HindsightDoc
			if doc == "" && stored.Status == "finalized" {
				doc = reportDocID(dateStr)
			}
			return true, s.removeReport(ctx, p.ID, dateStr, doc)
		}
		return false, nil
	}

	unchanged := stored != nil && sameTime(stored.Watermark, watermark)
	if unchanged && !force {
		needsMemoryWrite := s.memory != nil && s.memory.Enabled() && stored.HindsightDoc == ""
		if !final || (stored.Status == "finalized" && !needsMemoryWrite) {
			return false, nil
		}
		if stored.Status != "finalized" {
			if _, err := s.pool.Exec(ctx, `
				UPDATE daily_reports SET status = 'finalized', updated_at = now()
				WHERE project_id = $1 AND report_date = $2::date
			`, p.ID, dateStr); err != nil {
				return false, err
			}
		}
		return false, s.writeMemory(ctx, p.ID, dateStr, endUTC, stored.ContentMD)
	}

	offered, err := s.citableReports(ctx, p.ID, dateStr, startUTC, records)
	if err != nil {
		return false, err
	}
	summary, highlights, degraded, orgErr := s.organize(ctx, p, dateStr, records, offered)
	// When LLM organization fails transiently and a non-degraded organized report
	// already exists (Watermark != nil), preserve the existing report and surface
	// the error so the next round retries instead of clobbering with raw fallback.
	if degraded && stored != nil && stored.Watermark != nil {
		return false, fmt.Errorf("organize report degraded: %w", orgErr)
	}
	cited := citedDates(highlights)
	contentMD := renderMarkdown(p.Name, dateStr, summary, highlights, records)
	details := ReportDetails{Records: records, Members: memberActivity(records)}
	refs := make([]string, 0, len(records))
	for _, r := range records {
		refs = append(refs, r.Ref)
	}
	status := "updating"
	if final {
		status = "finalized"
	}
	// Do not advance source_watermark when falling back due to LLM degradation,
	// so the next round retries LLM organization instead of freezing the fallback.
	var saveWatermark *time.Time
	if !degraded {
		wm := watermark
		saveWatermark = &wm
	}
	hlBytes, _ := json.Marshal(highlights)
	secBytes, _ := json.Marshal(details)
	refBytes, _ := json.Marshal(refs)
	citedBytes, _ := json.Marshal(cited)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "daily_report:"+p.ID+":"+dateStr); err != nil {
		return false, err
	}
	var liveProject int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM projects WHERE id = $1 AND deleted_at IS NULL FOR SHARE`, p.ID).Scan(&liveProject); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	var gotStatus string
	err = tx.QueryRow(ctx, `
		INSERT INTO daily_reports (id, project_id, report_date, status, summary_text, highlights_json,
		                           content_md, sections_json, source_refs, referenced_dates, source_watermark,
		                           generated_at, updated_at)
		VALUES ($1, $2, $3::date, $4, $5, $6, $7, $8, $9, $10, $11, now(), now())
		ON CONFLICT (project_id, report_date) DO UPDATE SET
			status = CASE WHEN daily_reports.status = 'finalized' THEN 'finalized' ELSE EXCLUDED.status END,
			summary_text = EXCLUDED.summary_text,
			highlights_json = EXCLUDED.highlights_json,
			content_md = EXCLUDED.content_md,
			sections_json = EXCLUDED.sections_json,
			source_refs = EXCLUDED.source_refs,
			referenced_dates = EXCLUDED.referenced_dates,
			hindsight_doc = '',
			source_watermark = EXCLUDED.source_watermark,
			generated_at = now(),
			updated_at = now()
		RETURNING status
	`, httpx.NewULID(), p.ID, dateStr, status, summary, hlBytes, contentMD, secBytes, refBytes, citedBytes, saveWatermark).Scan(&gotStatus)
	if err != nil {
		return false, err
	}
	if err := saveReferences(ctx, tx, p.ID, dateStr, cited); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	changed := stored == nil || citableSignature(stored.Summary, stored.Highlights) != citableSignature(summary, highlights)
	if gotStatus == "finalized" {
		return changed, s.writeMemory(ctx, p.ID, dateStr, endUTC, contentMD)
	}
	return changed, nil
}

func sameTime(a *time.Time, b time.Time) bool {
	return a != nil && a.Equal(b)
}

// reportDocID is the finalized report's document in the project's memory.
func reportDocID(dateStr string) string { return "daily_report:" + dateStr }

// writeMemory writes a finalized report to project_<pid> and records the doc id.
func (s *Service) writeMemory(ctx context.Context, projectID, dateStr string, endUTC time.Time, contentMD string) error {
	if s.memory == nil || !s.memory.Enabled() {
		return nil
	}
	var live bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM projects WHERE id = $1 AND deleted_at IS NULL)`, projectID).Scan(&live); err != nil {
		return err
	}
	if !live {
		return nil
	}
	doc := reportDocID(dateStr)
	if err := s.memory.Client().UpsertDocument(ctx, memory.ProjectBankID(projectID), memory.DocumentItem{
		DocumentID: doc,
		Content:    contentMD,
		Timestamp:  endUTC.Add(-time.Second).Format(time.RFC3339),
		Tags:       []string{"project:" + projectID, "source:daily_report"},
		Metadata:   map[string]any{"report_date": dateStr, "project_id": projectID},
	}); err != nil {
		return fmt.Errorf("write report to project memory: %w", err)
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE daily_reports SET hindsight_doc = $3 WHERE project_id = $1 AND report_date = $2::date
	`, projectID, dateStr, doc)
	return err
}

// removeReport deletes a report whose day no longer has content, the dates it
// cited, and its memory doc. Rows of later reports citing it stay, so those
// reports are found and regenerated without the citation.
func (s *Service) removeReport(ctx context.Context, projectID, dateStr, hindsightDoc string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "daily_report:"+projectID+":"+dateStr); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		WITH refs AS (
			DELETE FROM daily_report_references WHERE project_id = $1 AND report_date = $2::date
		)
		DELETE FROM daily_reports WHERE project_id = $1 AND report_date = $2::date
	`, projectID, dateStr); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if hindsightDoc != "" && s.memory != nil && s.memory.Enabled() {
		return s.memory.Client().DeleteDocument(ctx, memory.ProjectBankID(projectID), hindsightDoc)
	}
	return nil
}

// collect gathers the project's records for one day in time order: dictations
// whose filtered work content is in the project (project_summary, never the
// transcript) and items changed that day (not deleted or discarded). The
// watermark is the latest change time among every dictation and item of the day,
// including ones that do not show (still being filtered, discarded, deleted), so
// that any change to the day's sources is seen by the next round.
func (s *Service) collect(ctx context.Context, projectID string, startUTC, endUTC time.Time) ([]DetailRecord, time.Time, error) {
	var (
		records   []DetailRecord
		watermark time.Time
	)
	bump := func(t time.Time) {
		if t.After(watermark) {
			watermark = t
		}
	}

	vRows, err := s.pool.Query(ctx, `
		SELECT v.take_id, v.user_id, COALESCE(NULLIF(u.display_name, ''), u.email, ''), v.app_name,
		       v.project_summary, v.timestamp, v.updated_at,
		       (v.deleted_at IS NULL AND v.project_memory_status = 'included' AND v.project_summary <> '')
		FROM voice_assets v
		LEFT JOIN users u ON u.id = v.user_id
		WHERE v.project_id = $1 AND v.timestamp >= $2 AND v.timestamp < $3
	`, projectID, startUTC, endUTC)
	if err != nil {
		return nil, watermark, err
	}
	for vRows.Next() {
		var (
			takeID, name, app, summary string
			uid                        uuid.UUID
			at, updated                time.Time
			live                       bool
		)
		if err := vRows.Scan(&takeID, &uid, &name, &app, &summary, &at, &updated, &live); err != nil {
			vRows.Close()
			return nil, watermark, err
		}
		bump(updated)
		if !live {
			continue
		}
		records = append(records, DetailRecord{
			Ref:        "voice:" + takeID,
			Type:       "voice",
			Time:       at.In(s.loc).Format("15:04"),
			At:         at,
			AuthorID:   uid.String(),
			AuthorName: name,
			Text:       strings.TrimSpace(summary),
			AppName:    app,
		})
	}
	vRows.Close()
	if err := vRows.Err(); err != nil {
		return nil, watermark, err
	}

	iRows, err := s.pool.Query(ctx, `
		SELECT i.id, i.item_code, i.owner_id, COALESCE(NULLIF(u.display_name, ''), u.email, ''),
		       i.state, i.title, i.work_meta, i.updated_at,
		       (i.deleted_at IS NULL AND i.state <> 'discarded' AND i.project_shared = true)
		FROM items i
		LEFT JOIN users u ON u.id = i.owner_id
		WHERE i.project_id = $1 AND i.updated_at >= $2 AND i.updated_at < $3
	`, projectID, startUTC, endUTC)
	if err != nil {
		return nil, watermark, err
	}
	for iRows.Next() {
		var (
			id, code, name, state, title string
			owner                        uuid.UUID
			workBytes                    []byte
			updated                      time.Time
			live                         bool
		)
		if err := iRows.Scan(&id, &code, &owner, &name, &state, &title, &workBytes, &updated, &live); err != nil {
			iRows.Close()
			return nil, watermark, err
		}
		bump(updated)
		if !live {
			continue
		}
		ref := code
		if ref == "" {
			ref = id
		}
		records = append(records, DetailRecord{
			Ref:        "item:" + ref,
			Type:       "item",
			Time:       updated.In(s.loc).Format("15:04"),
			At:         updated,
			AuthorID:   owner.String(),
			AuthorName: name,
			Text:       itemText(code, title, state, workBytes),
			ItemCode:   code,
			State:      state,
		})
	}
	iRows.Close()
	if err := iRows.Err(); err != nil {
		return nil, watermark, err
	}

	sort.SliceStable(records, func(i, j int) bool {
		if !records[i].At.Equal(records[j].At) {
			return records[i].At.Before(records[j].At)
		}
		return records[i].Ref < records[j].Ref
	})
	return records, watermark, nil
}

// itemText is an item's line: "[CODE] title（state）· PR: … · Commit: … · note".
func itemText(code, title, state string, workBytes []byte) string {
	var sb strings.Builder
	if code != "" {
		sb.WriteString("[" + code + "] ")
	}
	sb.WriteString(strings.TrimSpace(title))
	if label := itemStateLabels[state]; label != "" {
		sb.WriteString("（" + label + "）")
	}
	if len(workBytes) > 0 {
		var wm map[string]any
		if json.Unmarshal(workBytes, &wm) == nil {
			for _, k := range []struct{ key, label string }{{"pr", "PR: "}, {"commit", "Commit: "}, {"note", ""}} {
				if v, _ := wm[k.key].(string); strings.TrimSpace(v) != "" {
					sb.WriteString(" · " + k.label + strings.TrimSpace(v))
				}
			}
		}
	}
	return sb.String()
}

func memberActivity(records []DetailRecord) []MemberActivity {
	idx := map[string]int{}
	out := []MemberActivity{}
	for _, r := range records {
		i, ok := idx[r.AuthorID]
		if !ok {
			i = len(out)
			idx[r.AuthorID] = i
			out = append(out, MemberActivity{AuthorID: r.AuthorID, AuthorName: r.AuthorName})
		}
		out[i].Records++
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Records > out[j].Records })
	return out
}

const reportSystemPrompt = `你整理一个项目某一天的工作记录，写成项目日报。记录按时间升序给出，每行以 [ref] 开头。

规则：
1. 默认每条值得记录的进展单独成一条（kind = "standalone"）。
2. 只有记录里有具体依据时，才把几条记录合并成一条脉络（kind = "linked_thread"）：同一个 [item_code]、工单或 PR；明确回应前面的反馈；同一事项当天连续推进。合并时必须在 evidence_reason 里写明依据。没有这样的依据就不要合并。
3. 只写记录明确支持的进展。不要推断记录里没有的起因、结论或计划。
4. 当天全是零散动态时，一份简短的动态列表就是完整日报，不要强行归纳。
5. 保留 [item_code]、工单号、PR / 模块名与成员姓名。用记录本身的语言书写。
6. source_refs 只能用记录行开头给出的 ref，每条至少一个。
7. 记录前面可能列出同一项目以前的日报，每份以 [report:日期] 开头。只有当天的记录明确延续以前的工作（同一个 [item_code]、工单或 PR，或明确提到之前的进展）时，才在那一条的 history_context 里用一两句话写历史背景，并在 referenced_report_dates 里列出实际用到的日期（YYYY-MM-DD）。text 只写当天的进展，不重复历史。没有明确延续就不写 history_context，也不列日期。

只输出 JSON：
{"summary": "一两句话概括当天的进展", "highlights": [{"kind": "standalone" | "linked_thread", "text": "...", "evidence_reason": "...", "source_refs": ["..."], "history_context": "...", "referenced_report_dates": ["YYYY-MM-DD"]}]}`

// organize asks the model to turn the day's records into a summary and progress
// entries, offering the earlier reports it may cite, and checks what it returns
// against the records and the offered reports: an entry keeps history only when
// it cites at least one offered report. Without a model, or when its answer is
// unusable, every record becomes one standalone entry citing nothing. degraded
// is true only when an LLM is configured but failed or produced unusable output.
func (s *Service) organize(ctx context.Context, p reportProject, dateStr string, records []DetailRecord, offered []citableReport) (string, []ProgressEntry, bool, error) {
	// Large days often exceed 4k with one JSON object per record. Avoid a
	// predictable failed call, especially when replaying several dates.
	budget := 4096
	if len(records) > 24 {
		budget = maxReportTokens
	}
	return s.organizeBatch(ctx, p, dateStr, records, offered, budget)
}

const maxReportTokens = 8192

func (s *Service) organizeBatch(ctx context.Context, p reportProject, dateStr string, records []DetailRecord, offered []citableReport, budget int) (string, []ProgressEntry, bool, error) {
	byRef := map[string]DetailRecord{}
	for _, r := range records {
		byRef[r.Ref] = r
	}
	fallback := func(degraded bool, err error) (string, []ProgressEntry, bool, error) {
		out := make([]ProgressEntry, 0, len(records))
		for _, r := range records {
			out = append(out, newEntry("standalone", r.Text, "", []string{r.Ref}, byRef))
		}
		return "", out, degraded, err
	}
	if s.proxy == nil {
		return fallback(false, nil)
	}

	var user strings.Builder
	fmt.Fprintf(&user, "项目：%s\n日期：%s\n", p.Name, dateStr)
	writeOffered(&user, offered)
	user.WriteString("记录：\n")
	for _, r := range records {
		kind := "事项"
		if r.Type == "voice" {
			kind = "听写"
			if r.AppName != "" {
				kind += "（" + r.AppName + "）"
			}
		}
		fmt.Fprintf(&user, "[%s] %s %s · %s：%s\n", r.Ref, r.Time, r.AuthorName, kind, oneLine(r.Text))
	}
	messages := []map[string]string{
		{"role": "system", "content": reportSystemPrompt},
		{"role": "user", "content": user.String()},
	}
	raw, usage, err := s.proxy.SystemChatCompletion(ctx, "", "report", messages, budget, true)
	if err != nil {
		if errors.Is(err, proxy.ErrProviderNotConfigured) {
			return fallback(false, nil)
		}
		s.logger.Warn("daily report model call failed; listing records instead", "project", p.ID, "date", dateStr, "err", err)
		return fallback(true, err)
	}
	var parsed struct {
		Summary    string `json:"summary"`
		Highlights []struct {
			Kind           string   `json:"kind"`
			Text           string   `json:"text"`
			EvidenceReason string   `json:"evidence_reason"`
			SourceRefs     []string `json:"source_refs"`
			HistoryContext string   `json:"history_context"`
			ReportDates    []string `json:"referenced_report_dates"`
		} `json:"highlights"`
	}
	if err := json.Unmarshal([]byte(stripJSONFence(raw)), &parsed); err != nil {
		// A fixed ceiling makes a long day fail on every scheduler pass. Only
		// grow/split for an exhausted output budget, not arbitrary model errors.
		if usage.CompletionTokens < int64(budget) || ctx.Err() != nil || (budget == maxReportTokens && len(records) <= 1) {
			s.logger.Warn("daily report model answer is not JSON; listing records instead", "project", p.ID, "date", dateStr, "err", err)
			return fallback(true, fmt.Errorf("invalid report JSON: %w", err))
		}
		s.logger.Warn("daily report output hit token limit", "project", p.ID, "date", dateStr, "records", len(records), "budget", budget)
		if budget < maxReportTokens {
			return s.organizeBatch(ctx, p, dateStr, records, offered, maxReportTokens)
		}
		// Validate references within each half. Never persist one half
		// without the other or manufacture links across the boundary.
		mid := len(records) / 2
		var summaries []string
		var entries []ProgressEntry
		for _, part := range [][]DetailRecord{records[:mid], records[mid:]} {
			summary, highlights, degraded, partErr := s.organizeBatch(ctx, p, dateStr, part, offered, maxReportTokens)
			if degraded || partErr != nil {
				return fallback(true, partErr)
			}
			if summary != "" {
				summaries = append(summaries, summary)
			}
			entries = append(entries, highlights...)
		}
		return strings.Join(summaries, " "), entries, false, nil
	}
	out := make([]ProgressEntry, 0, len(parsed.Highlights))
	for _, h := range parsed.Highlights {
		text := strings.TrimSpace(h.Text)
		refs := make([]string, 0, len(h.SourceRefs))
		seen := map[string]bool{}
		for _, ref := range h.SourceRefs {
			ref = strings.TrimSpace(ref)
			if _, ok := byRef[ref]; ok && !seen[ref] {
				seen[ref] = true
				refs = append(refs, ref)
			}
		}
		if text == "" || len(refs) == 0 {
			continue
		}
		kind, evidence := "standalone", ""
		if h.Kind == "linked_thread" && len(refs) >= 2 && strings.TrimSpace(h.EvidenceReason) != "" {
			kind, evidence = "linked_thread", strings.TrimSpace(h.EvidenceReason)
		}
		e := newEntry(kind, text, evidence, refs, byRef)
		e.HistoryContext, e.ReferencedDates = checkHistory(h.HistoryContext, h.ReportDates, dateStr, offered)
		out = append(out, e)
	}
	if len(out) == 0 {
		return fallback(true, errors.New("model returned no valid report highlights"))
	}
	return strings.TrimSpace(parsed.Summary), out, false, nil
}

// newEntry builds a progress entry whose authors and time come from its records.
func newEntry(kind, text, evidence string, refs []string, byRef map[string]DetailRecord) ProgressEntry {
	e := ProgressEntry{Kind: kind, Text: text, EvidenceReason: evidence, SourceRefs: refs, AuthorIDs: []string{}, AuthorNames: []string{}}
	seen := map[string]bool{}
	var first time.Time
	for _, ref := range refs {
		r := byRef[ref]
		if first.IsZero() || r.At.Before(first) {
			first = r.At
			e.Time = r.Time
		}
		if !seen[r.AuthorID] {
			seen[r.AuthorID] = true
			e.AuthorIDs = append(e.AuthorIDs, r.AuthorID)
			e.AuthorNames = append(e.AuthorNames, r.AuthorName)
		}
	}
	return e
}

// renderMarkdown is the report as Markdown: summary, progress, then every record.
func renderMarkdown(projectName, dateStr, summary string, highlights []ProgressEntry, records []DetailRecord) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "## %s · %s\n\n", projectName, dateStr)
	if summary != "" {
		sb.WriteString(summary + "\n\n")
	}
	if cited := citedDates(highlights); len(cited) > 0 {
		sb.WriteString("### 历史背景\n")
		for _, h := range highlights {
			if h.HistoryContext != "" {
				fmt.Fprintf(&sb, "- %s（引用 %s）\n", oneLine(h.HistoryContext), strings.Join(h.ReferencedDates, "、"))
			}
		}
		sb.WriteString("\n")
	}
	if len(highlights) > 0 {
		sb.WriteString("### 当日进展\n")
		for _, h := range highlights {
			meta := strings.Join(append(append([]string{}, h.AuthorNames...), h.Time), " · ")
			fmt.Fprintf(&sb, "- **%s**：%s\n", strings.Trim(meta, " ·"), h.Text)
			if h.Kind == "linked_thread" && h.EvidenceReason != "" {
				fmt.Fprintf(&sb, "  - 依据：%s\n", h.EvidenceReason)
			}
		}
		sb.WriteString("\n")
	}
	if len(records) > 0 {
		sb.WriteString("### 详细记录\n")
		for _, r := range records {
			fmt.Fprintf(&sb, "- %s %s：%s\n", r.Time, r.AuthorName, oneLine(r.Text))
		}
	}
	return strings.TrimSpace(sb.String())
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func stripJSONFence(s string) string {
	t := strings.TrimSpace(s)
	if strings.HasPrefix(t, "```") {
		if idx := strings.Index(t, "\n"); idx >= 0 {
			t = t[idx+1:]
		}
		t = strings.TrimSuffix(strings.TrimSpace(t), "```")
	}
	return strings.TrimSpace(t)
}
