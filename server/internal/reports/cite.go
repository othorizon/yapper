package reports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/blurt/team-server/internal/memory"
)

// How many earlier reports one report is offered (docs/design/hindsight-memory.md §6.1):
// the latest few, plus older ones naming a ticket the day's records name, plus
// a few Hindsight finds. Older ones are looked for within citeLookbackDays.
const (
	citeRecent       = 5
	citeByCode       = 3
	citeByRecall     = 2
	citeLookbackDays = 60
)

// ticketCode finds [item_code]-style ticket codes (PROJ-12) in report text.
var ticketCode = regexp.MustCompile(`\b[A-Z][A-Z0-9]+-\d+\b`)

// citableReport is an earlier report of the same project offered to the model.
type citableReport struct {
	Date       string
	Summary    string
	Highlights []ProgressEntry
}

// citableReports returns the earlier reports dateStr's report may cite, oldest
// first: the latest citeRecent before dateStr, older ones (within
// citeLookbackDays) that name a ticket code the records name, and, when
// Hindsight is on and the records name a ticket, a few reports it recalls from
// the project's memory up to the start of the day. Only real reports of the
// project dated before dateStr are offered.
func (s *Service) citableReports(ctx context.Context, projectID, dateStr string, startUTC time.Time, records []DetailRecord) ([]citableReport, error) {
	codes := recordCodes(records)
	rows, err := s.pool.Query(ctx, `
		SELECT to_char(report_date, 'YYYY-MM-DD'), summary_text, highlights_json, content_md
		FROM daily_reports
		WHERE project_id = $1 AND report_date < $2::date AND report_date >= $2::date - $3::int
		ORDER BY report_date DESC
	`, projectID, dateStr, citeLookbackDays)
	if err != nil {
		return nil, err
	}
	var (
		out      []citableReport
		picked   = map[string]bool{}
		byCode   int
		contents []string
		all      []citableReport
	)
	for rows.Next() {
		var (
			r       citableReport
			hlBytes []byte
			content string
		)
		if err := rows.Scan(&r.Date, &r.Summary, &hlBytes, &content); err != nil {
			rows.Close()
			return nil, err
		}
		_ = json.Unmarshal(hlBytes, &r.Highlights)
		all = append(all, r)
		contents = append(contents, content)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, r := range all {
		switch {
		case i < citeRecent:
		case byCode < citeByCode && mentionsAny(contents[i], codes):
			byCode++
		default:
			continue
		}
		picked[r.Date] = true
		out = append(out, r)
	}

	for _, date := range s.recallReportDates(ctx, projectID, dateStr, startUTC, codes) {
		if picked[date] {
			continue
		}
		r, err := s.loadCitable(ctx, projectID, date)
		if err != nil {
			return nil, err
		}
		if r != nil {
			picked[date] = true
			out = append(out, *r)
		}
	}
	slices.SortFunc(out, func(a, b citableReport) int { return strings.Compare(a.Date, b.Date) })
	return out, nil
}

// recallReportDates is the limited Hindsight lookup: with ticket codes in the
// day's records, it asks the project's memory for finalized reports about them
// that happened before the day, and returns up to citeByRecall dates before
// dateStr. Without Hindsight, or when it fails, it returns nothing.
func (s *Service) recallReportDates(ctx context.Context, projectID, dateStr string, startUTC time.Time, codes []string) []string {
	if len(codes) == 0 || s.memory == nil || !s.memory.Enabled() {
		return nil
	}
	res, err := s.memory.Client().Recall(ctx, memory.ProjectBankID(projectID), memory.RecallRequest{
		Query:       strings.Join(codes, " "),
		Tags:        []string{"source:daily_report"},
		TagsMatch:   "any_strict",
		OccurredEnd: startUTC.Format(time.RFC3339),
		MaxTokens:   1024,
		Limit:       5,
	})
	if err != nil {
		s.logger.Warn("recall earlier reports failed; offering reports from the database only", "project", projectID, "date", dateStr, "err", err)
		return nil
	}
	var dates []string
	for _, f := range res.Results {
		date, _ := f.Metadata["report_date"].(string)
		if date == "" {
			date = strings.TrimPrefix(f.DocumentID, "daily_report:")
		}
		if _, err := time.Parse("2006-01-02", date); err != nil || date >= dateStr || slices.Contains(dates, date) {
			continue
		}
		dates = append(dates, date)
		if len(dates) == citeByRecall {
			break
		}
	}
	return dates
}

func (s *Service) loadCitable(ctx context.Context, projectID, date string) (*citableReport, error) {
	r := citableReport{Date: date}
	var hlBytes []byte
	err := s.pool.QueryRow(ctx, `
		SELECT summary_text, highlights_json FROM daily_reports
		WHERE project_id = $1 AND report_date = $2::date
	`, projectID, date).Scan(&r.Summary, &hlBytes)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(hlBytes, &r.Highlights)
	return &r, nil
}

// recordCodes lists the ticket codes the day's records name.
func recordCodes(records []DetailRecord) []string {
	var codes []string
	add := func(c string) {
		if c != "" && !slices.Contains(codes, c) {
			codes = append(codes, c)
		}
	}
	for _, r := range records {
		add(r.ItemCode)
		for _, c := range ticketCode.FindAllString(r.Text, -1) {
			add(c)
		}
	}
	return codes
}

func mentionsAny(text string, codes []string) bool {
	if len(codes) == 0 {
		return false
	}
	for _, c := range ticketCode.FindAllString(text, -1) {
		if slices.Contains(codes, c) {
			return true
		}
	}
	return false
}

// citableSignature returns the normalized semantic content downstream reports
// are actually offered in writeOffered (summary, highlight texts, and history
// context). Comparing this instead of raw markdown prevents whitespace or
// presentation drift from triggering spurious cascades.
func citableSignature(summary string, highlights []ProgressEntry) string {
	var sb strings.Builder
	sb.WriteString(oneLine(summary))
	for _, h := range highlights {
		sb.WriteByte('\n')
		sb.WriteString(oneLine(h.Text))
		sb.WriteByte('\x1f')
		sb.WriteString(oneLine(h.HistoryContext))
	}
	return sb.String()
}

// writeOffered writes the earlier reports into the report prompt: one
// "[report:<date>] <summary>" line each, then its entries indented.
func writeOffered(sb *strings.Builder, offered []citableReport) {
	if len(offered) == 0 {
		return
	}
	sb.WriteString("以前的日报（可引用）：\n")
	for _, r := range offered {
		fmt.Fprintf(sb, "[report:%s] %s\n", r.Date, oneLine(r.Summary))
		for _, h := range r.Highlights {
			line := oneLine(h.Text)
			if h.HistoryContext != "" {
				line += "（背景：" + oneLine(h.HistoryContext) + "）"
			}
			fmt.Fprintf(sb, "  - %s\n", line)
		}
	}
}

// checkHistory keeps an entry's history only when it cites at least one of the
// reports it was offered (which are real reports dated before dateStr); the
// dates it keeps are deduplicated and ascending.
func checkHistory(history string, dates []string, dateStr string, offered []citableReport) (string, []string) {
	history = strings.TrimSpace(history)
	if history == "" {
		return "", nil
	}
	var kept []string
	for _, d := range dates {
		d = strings.TrimSpace(d)
		if d >= dateStr || slices.Contains(kept, d) {
			continue
		}
		if slices.ContainsFunc(offered, func(r citableReport) bool { return r.Date == d }) {
			kept = append(kept, d)
		}
	}
	if len(kept) == 0 {
		return "", nil
	}
	slices.Sort(kept)
	return history, kept
}

// citedDates is the union of the entries' cited dates, ascending.
func citedDates(highlights []ProgressEntry) []string {
	out := []string{}
	for _, h := range highlights {
		for _, d := range h.ReferencedDates {
			if !slices.Contains(out, d) {
				out = append(out, d)
			}
		}
	}
	slices.Sort(out)
	return out
}

// saveReferences replaces the dates dateStr's report cites.
func saveReferences(ctx context.Context, tx pgx.Tx, projectID, dateStr string, cited []string) error {
	if _, err := tx.Exec(ctx, `
		DELETE FROM daily_report_references WHERE project_id = $1 AND report_date = $2::date
	`, projectID, dateStr); err != nil {
		return err
	}
	if len(cited) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO daily_report_references (project_id, report_date, referenced_report_date)
		SELECT $1, $2::date, d::date FROM unnest($3::text[]) AS d
		ON CONFLICT DO NOTHING
	`, projectID, dateStr, cited)
	return err
}

// generateAndCascade generates p's report for dateStr and, when its content
// changed, regenerates the later reports citing it (regenerateAndCascade).
func (s *Service) generateAndCascade(ctx context.Context, p reportProject, dateStr string, final, force bool, now time.Time) error {
	changed, genErr := s.generate(ctx, p, dateStr, final, force)
	if !changed {
		return genErr
	}
	// A report saved with new content cascades even if writing it to memory
	// failed: a retry would find its content unchanged and stop there.
	down, err := s.citingDates(ctx, p.ID, dateStr)
	if err != nil {
		return errors.Join(genErr, err)
	}
	return errors.Join(genErr, s.regenerateAndCascade(ctx, p, down, now))
}

// regenerateAndCascade regenerates p's reports for dates (even when their own
// records did not change, and already final ones too: a final report stays
// final and its memory document is rewritten; one left without content is
// removed). It goes in ascending date order, and a report whose citable content
// changed adds the later reports citing it; one that came out the same stops
// there. Citations only point to earlier dates, so this ends. Dates after
// now's date are ignored. Work per round is bounded by cascadeBudget(); any
// remaining pending dates (on budget exhaustion or context cancellation) are
// persisted into project_report_events so the next round resumes cleanly.
func (s *Service) regenerateAndCascade(ctx context.Context, p reportProject, dates []string, now time.Time) error {
	today := s.DateOf(now)
	pending := map[string]bool{}
	for _, d := range dates {
		if d <= today {
			pending[d] = true
		}
	}
	budget := s.cascadeBudget()
	var errs []error
	for len(pending) > 0 {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}
		if budget <= 0 {
			break
		}
		var d string
		for k := range pending {
			if d == "" || k < d {
				d = k
			}
		}
		delete(pending, d)
		budget--
		changed, err := s.generate(ctx, p, d, s.closedAt(d, now), true)
		if err != nil {
			errs = append(errs, fmt.Errorf("regenerate %s: %w", d, err))
		}
		if !changed {
			continue
		}
		down, err := s.citingDates(ctx, p.ID, d)
		if err != nil {
			errs = append(errs, fmt.Errorf("reports citing %s: %w", d, err))
			continue
		}
		for _, later := range down {
			if later <= today {
				pending[later] = true
			}
		}
	}
	if len(pending) > 0 {
		remaining := make([]string, 0, len(pending))
		for d := range pending {
			remaining = append(remaining, d)
		}
		slices.Sort(remaining)
		persistCtx := ctx
		var cancel context.CancelFunc
		if persistCtx.Err() != nil {
			persistCtx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
		}
		if err := s.enqueueCascadeDates(persistCtx, p.ID, remaining); err != nil {
			errs = append(errs, fmt.Errorf("defer cascade %v: %w", remaining, err))
		}
	}
	return errors.Join(errs...)
}

// citingDates lists the reports of projectID that cite dateStr, ascending.
func (s *Service) citingDates(ctx context.Context, projectID, dateStr string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT to_char(report_date, 'YYYY-MM-DD') FROM daily_report_references
		WHERE project_id = $1 AND referenced_report_date = $2::date
		ORDER BY report_date ASC
	`, projectID, dateStr)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// reportProjectFor returns projectID when it is live with its daily report on.
func (s *Service) reportProjectFor(ctx context.Context, projectID string) (*reportProject, error) {
	var p reportProject
	err := s.pool.QueryRow(ctx, `
		SELECT id, name FROM projects WHERE id = $1 AND deleted_at IS NULL AND daily_report_enabled
	`, projectID).Scan(&p.ID, &p.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}
