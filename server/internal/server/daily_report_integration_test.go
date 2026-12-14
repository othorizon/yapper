package server_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/blurt/team-server/internal/config"
	"github.com/blurt/team-server/internal/db"
	"github.com/blurt/team-server/internal/server"
)

// reportEnv is a team server with a mock Hindsight and a mock DashScope that
// filters dictations like fakeWorkFilter and answers the daily report prompt
// with one standalone entry per record, counting report calls per project.
type reportEnv struct {
	*dictEnv

	mu             sync.Mutex
	truncateReport func(records, tokens int) bool // simulate truncation
	reportCalls    map[string]int                 // project name -> report prompts received
	dateOrder      []string                       // report dates of the prompts received, in order
	// answer, when set, replaces the default report answer; it gets the refs
	// of the prompt's records in order.
	answer func(refs []string) string
	// cite, when set, lets the default answer cite earlier reports: given the
	// report's date and the earlier reports the prompt offered, it returns the
	// dates to cite and the history context, put on the first entry.
	cite func(date string, offered []offeredReport) (dates []string, history string)
	// reportHook, when set, intercepts report LLM HTTP calls (e.g., to simulate
	// timeouts or transient 500 errors).
	reportHook func(ctx context.Context, project, date string) (status int, content string, handled bool)
}

// offeredReport is an earlier report as the report prompt offers it.
type offeredReport struct {
	Date string
	Text string // its lines in the prompt
}

var (
	reportProjectLine = regexp.MustCompile(`(?m)^项目：(.+)$`)
	reportDateLine    = regexp.MustCompile(`(?m)^日期：(\S+)$`)
	reportRecordLine  = regexp.MustCompile(`(?m)^\[((?:voice|item):\S+)\] (.+)$`)
	offeredHeader     = regexp.MustCompile(`^\[report:(\d{4}-\d{2}-\d{2})\] ?(.*)$`)
)

// parseOffered reads the earlier reports a report prompt offers: a
// "[report:<date>] ..." line followed by indented lines.
func parseOffered(prompt string) []offeredReport {
	var out []offeredReport
	cur := -1
	for _, line := range strings.Split(prompt, "\n") {
		if m := offeredHeader.FindStringSubmatch(line); m != nil {
			out = append(out, offeredReport{Date: m[1], Text: m[2]})
			cur = len(out) - 1
			continue
		}
		if cur >= 0 && strings.HasPrefix(line, "  ") {
			out[cur].Text += "\n" + strings.TrimSpace(line)
			continue
		}
		cur = -1
	}
	return out
}

func newReportEnv(t *testing.T) *reportEnv { return newReportEnvWith(t, true) }

// newReportEnvWith builds the report env, with or without Hindsight configured
// (the mock still runs, so tests can check it received nothing).
func newReportEnvWith(t *testing.T, withHindsight bool) *reportEnv {
	t.Helper()
	dbURL := testDatabaseURL(t)
	ctx := context.Background()
	pool, err := db.Connect(ctx, dbURL)
	if err != nil {
		t.Skipf("PostgreSQL not reachable at %s (%v)", dbURL, err)
	}
	t.Cleanup(pool.Close)
	_, _ = pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	e := &reportEnv{reportCalls: map[string]int{}}
	hs := newMockHindsightServer()
	t.Cleanup(hs.Close)
	dash := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			MaxTokens int `json:"max_tokens"`
			Messages  []struct {
				Content any `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(raw, &req)
		var prompt strings.Builder
		for _, m := range req.Messages {
			if s, ok := m.Content.(string); ok {
				prompt.WriteString(s + "\n")
			}
		}
		completion := 5
		content := "ok"
		switch {
		case strings.Contains(string(raw), "work_items"):
			content = fakeWorkFilter(prompt.String())
		case strings.Contains(string(raw), "linked_thread"):
			pStr := prompt.String()
			e.mu.Lock()
			hook := e.reportHook
			truncate := e.truncateReport
			e.mu.Unlock()
			if hook != nil {
				proj, dt := "", ""
				if m := reportProjectLine.FindStringSubmatch(pStr); m != nil {
					proj = strings.TrimSpace(m[1])
				}
				if m := reportDateLine.FindStringSubmatch(pStr); m != nil {
					dt = m[1]
				}
				if status, custom, handled := hook(r.Context(), proj, dt); handled {
					if status >= 400 {
						http.Error(w, custom, status)
						return
					}
					content = custom
					break
				}
			}
			if truncate != nil && truncate(len(reportRecordLine.FindAllString(pStr, -1)), req.MaxTokens) {
				content = `{"summary":"unfinished`
				completion = req.MaxTokens
				break
			}
			content = e.fakeReport(pStr)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": content}}},
			"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": completion, "total_tokens": 10 + completion},
		})
	}))
	t.Cleanup(dash.Close)

	cfg := &config.Config{
		Port:                    8080,
		PublicBaseURL:           "http://127.0.0.1:8080",
		JWTSigningKey:           "test-jwt-secret-reports",
		EncryptionKey:           "test-enc-secret-reports",
		InitialAdminEmails:      map[string]struct{}{"admin@company.com": {}},
		DevLocalAuth:            true,
		AccessTokenTTL:          15 * time.Minute,
		RefreshTokenTTL:         30 * 24 * time.Hour,
		DesktopCodeTTL:          60 * time.Second,
		HandoffTokenTTL:         24 * time.Hour,
		DefaultTokenLimit:       50_000_000,
		DefaultASRSecondsLimit:  360_000,
		DashScopeBaseURL:        dash.URL,
		DashScopeAPIKey:         "sk-reports-test",
		DefaultASRModel:         "qwen3-asr-flash",
		DefaultTextModel:        "deepseek-v4.1-flash",
		DefaultVisionModel:      "qwen3.6-flash",
		DefaultEmbeddingModel:   "text-embedding-v3",
		HindsightBaseURL:        hs.srv.URL,
		HindsightInternalToken:  "blt_int_reports",
		TeamTimezone:            "Asia/Shanghai",
		DailyReportFinalizeHour: 2,
		MemoryWindowIdle:        10 * time.Minute,
		MemoryWindowMaxSpan:     15 * time.Minute,
		MemoryWorkerEnabled:     false,
		OSSPresignTTL:           10 * time.Minute,
		AssetWorkers:            1,
		OrganizeWorkers:         1,
	}
	if !withHindsight {
		cfg.HindsightBaseURL = ""
	}
	app := server.NewApp(cfg, pool, newMemOSS(), nil)
	t.Cleanup(app.Close)
	ts := httptest.NewServer(app.Router)
	t.Cleanup(ts.Close)
	e.dictEnv = &dictEnv{visEnv: &visEnv{t: t, ts: ts, app: app}, hs: hs}
	return e
}

// fakeReport answers the report prompt: one standalone entry per record line,
// "进展：<line>", and a summary naming the project.
func (e *reportEnv) fakeReport(prompt string) string {
	project := ""
	if m := reportProjectLine.FindStringSubmatch(prompt); m != nil {
		project = strings.TrimSpace(m[1])
	}
	date := ""
	if m := reportDateLine.FindStringSubmatch(prompt); m != nil {
		date = m[1]
	}
	e.mu.Lock()
	e.reportCalls[project]++
	e.dateOrder = append(e.dateOrder, date)
	cite := e.cite
	e.mu.Unlock()
	if e.answer != nil {
		refs := []string{}
		for _, m := range reportRecordLine.FindAllStringSubmatch(prompt, -1) {
			refs = append(refs, m[1])
		}
		e.mu.Lock()
		answer := e.answer
		e.mu.Unlock()
		return answer(refs)
	}
	type entry struct {
		Kind           string   `json:"kind"`
		Text           string   `json:"text"`
		SourceRefs     []string `json:"source_refs"`
		HistoryContext string   `json:"history_context,omitempty"`
		ReportDates    []string `json:"referenced_report_dates,omitempty"`
	}
	entries := []entry{}
	for _, m := range reportRecordLine.FindAllStringSubmatch(prompt, -1) {
		entries = append(entries, entry{Kind: "standalone", Text: "进展：" + m[2], SourceRefs: []string{m[1]}})
	}
	if cite != nil && len(entries) > 0 {
		if dates, history := cite(date, parseOffered(prompt)); len(dates) > 0 {
			entries[0].HistoryContext = history
			entries[0].ReportDates = dates
		}
	}
	b, _ := json.Marshal(map[string]any{"summary": project + " 今天有进展", "highlights": entries})
	return string(b)
}

func (e *reportEnv) calls(project string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.reportCalls[project]
}

func (e *reportEnv) setDailyReport(owner visMember, projectID string, on bool) {
	e.t.Helper()
	code, resp := e.do("PATCH", "/api/v1/projects/"+projectID, owner.token, map[string]any{"daily_report_enabled": on})
	if code != 200 {
		e.t.Fatalf("turn daily report %v on %s failed: %d %v", on, projectID, code, resp)
	}
}

// listedProject returns projectID as who sees it in GET /api/v1/projects.
func (e *reportEnv) listedProject(who visMember, projectID string) map[string]any {
	e.t.Helper()
	code, resp := e.do("GET", "/api/v1/projects", who.token, nil)
	if code != 200 {
		e.t.Fatalf("list projects failed: %d %v", code, resp)
	}
	for _, raw := range resp["projects"].([]any) {
		p := raw.(map[string]any)
		if p["id"] == projectID {
			return p
		}
	}
	e.t.Fatalf("project %s not listed", projectID)
	return nil
}

// TestOnlyTheOwnerTurnsOnAProjectsDailyReport: the switch is off by default,
// any project (private included) can have it, and only the owner changes it.
func TestOnlyTheOwnerTurnsOnAProjectsDailyReport(t *testing.T) {
	e := newReportEnv(t)
	owner := e.login("owner@company.com", "Owner")
	bob := e.login("bob@company.com", "Bob")

	private := e.createProject(owner, map[string]any{"name": "Solo", "visibility": "private"})["id"].(string)
	public := e.createProject(owner, map[string]any{"name": "Open", "visibility": "public"})["id"].(string)
	invited := e.createProject(owner, map[string]any{"name": "Team", "visibility": "invite_only"})["id"].(string)
	e.invite(owner, invited, bob, "write")

	if on := e.listedProject(owner, private)["daily_report_enabled"]; on != false {
		t.Fatalf("daily report should start off, got %v", on)
	}
	e.setDailyReport(owner, private, true)
	if on := e.listedProject(owner, private)["daily_report_enabled"]; on != true {
		t.Fatalf("owner turned daily report on for a private project, got %v", on)
	}

	for _, pid := range []string{public, invited} {
		if code, resp := e.do("PATCH", "/api/v1/projects/"+pid, bob.token, map[string]any{"daily_report_enabled": true}); code != 403 {
			t.Fatalf("a writer who is not the owner must not change the switch on %s, got %d %v", pid, code, resp)
		}
		if on := e.listedProject(bob, pid)["daily_report_enabled"]; on != false {
			t.Fatalf("switch on %s changed by a non-owner: %v", pid, on)
		}
	}
}

// reports runs GET /api/v1/reports/daily for who and returns the days of each
// project in the answer, keyed by project id.
func (e *reportEnv) reports(who visMember, query string) map[string][]map[string]any {
	e.t.Helper()
	code, resp := e.do("GET", "/api/v1/reports/daily?"+query, who.token, nil)
	if code != 200 {
		e.t.Fatalf("GET reports ?%s failed: %d %v", query, code, resp)
	}
	return projectDays(e.t, resp["report"])
}

func projectDays(t *testing.T, report any) map[string][]map[string]any {
	t.Helper()
	out := map[string][]map[string]any{}
	rep, ok := report.(map[string]any)
	if !ok {
		t.Fatalf("no report in answer: %v", report)
	}
	for _, raw := range rep["projects"].([]any) {
		p := raw.(map[string]any)
		days := []map[string]any{}
		for _, d := range p["days"].([]any) {
			days = append(days, d.(map[string]any))
		}
		out[p["project_id"].(string)] = days
	}
	return out
}

// day returns projectID's report for date as who sees it, or nil.
func (e *reportEnv) day(who visMember, projectID, date string) map[string]any {
	e.t.Helper()
	for _, d := range e.reports(who, "date="+date)[projectID] {
		if d["report_date"] == date {
			return d
		}
	}
	return nil
}

func (e *reportEnv) tick(at time.Time) {
	e.t.Helper()
	if err := e.app.Scheduler.Tick(context.Background(), at); err != nil {
		e.t.Fatalf("Tick %v failed: %v", at, err)
	}
}

// highlightText joins a day's progress entries, one per line.
func highlightText(day map[string]any) string {
	var sb strings.Builder
	for _, raw := range day["highlights"].([]any) {
		sb.WriteString(raw.(map[string]any)["text"].(string) + "\n")
	}
	return sb.String()
}

func shanghaiDay(t *testing.T, now time.Time) (string, time.Time) {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	local := now.In(loc)
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	return start.Format("2006-01-02"), start
}

// TestARoundUpdatesOnlyEnabledProjectsWithNewContent: a round writes today's
// report for enabled projects with something new since their last report and
// skips the rest; viewing never generates; 02:00 the next day finalizes the
// day once and writes it to the project's memory; a day without content gets
// no report.
func TestARoundUpdatesOnlyEnabledProjectsWithNewContent(t *testing.T) {
	e := newReportEnv(t)
	owner := e.login("owner@company.com", "Owner")
	bob := e.login("bob@company.com", "Bob")

	gateway := e.createProject(owner, map[string]any{"name": "Gateway", "visibility": "invite_only"})["id"].(string)
	billing := e.createProject(owner, map[string]any{"name": "Billing", "visibility": "private"})["id"].(string)
	quiet := e.createProject(owner, map[string]any{"name": "Quiet", "visibility": "public"})["id"].(string)
	off := e.createProject(owner, map[string]any{"name": "Off", "visibility": "public"})["id"].(string)
	e.invite(owner, gateway, bob, "write")
	for _, pid := range []string{gateway, billing, quiet} {
		e.setDailyReport(owner, pid, true)
	}

	now := time.Now()
	today, todayStart := shanghaiDay(t, now)
	e.finalize(bob, "take-gw-work", "修复 PROJ-1 的登录超时", gateway, now)
	e.finalize(bob, "take-gw-chat", "晚上吃什么", gateway, now.Add(time.Second))
	e.finalize(bob, "take-unassigned", "修复 PROJ-9", nil, now.Add(2*time.Second))
	e.processEpisodes()
	if code, _ := e.createSharedItem(owner, billing, "对账脚本补上退款"); code != 201 {
		t.Fatalf("create billing item: %d", code)
	}
	if code, _ := e.createSharedItem(owner, off, "Off 项目里的事项"); code != 201 {
		t.Fatalf("create off item: %d", code)
	}

	// Viewing never generates a report.
	if got := e.reports(owner, "date="+today); len(got) != 0 {
		t.Fatalf("no round has run, want no reports, got %v", got)
	}
	if n := e.calls("Gateway") + e.calls("Billing"); n != 0 {
		t.Fatalf("viewing must not call the model, got %d calls", n)
	}

	e.tick(now)
	gw := e.day(owner, gateway, today)
	if gw == nil || gw["status"] != "updating" {
		t.Fatalf("want an updating Gateway report after the round, got %v", gw)
	}
	text := highlightText(gw)
	if !strings.Contains(text, "工作摘要：PROJ-1") || strings.Contains(text, "晚上吃什么") || strings.Contains(text, "PROJ-9") {
		t.Fatalf("Gateway report must hold only the project's filtered work content, got:\n%s", text)
	}
	if gw["summary"] != "Gateway 今天有进展" {
		t.Fatalf("want the model's summary, got %v", gw["summary"])
	}
	bill := e.day(owner, billing, today)
	if bill == nil || !strings.Contains(highlightText(bill), "对账脚本补上退款") {
		t.Fatalf("want a Billing report with its item, got %v", bill)
	}
	if d := e.day(owner, quiet, today); d != nil {
		t.Fatalf("a project with nothing today gets no report, got %v", d)
	}
	if code, resp := e.do("GET", "/api/v1/reports/daily?date="+today+"&project_id="+off, owner.token, nil); code != 409 || resp["code"] != "daily_report_off" {
		t.Fatalf("asking for a project with the daily report off: want 409 daily_report_off, got %d %v", code, resp)
	}
	if e.calls("Gateway") != 1 || e.calls("Billing") != 1 || e.calls("Quiet") != 0 || e.calls("Off") != 0 {
		t.Fatalf("want one report call each for Gateway and Billing only, got %v", e.reportCalls)
	}

	// Something new in Gateway only: the next round updates Gateway and skips Billing.
	if code, _ := e.createSharedItem(bob, gateway, "PROJ-2 加上重试"); code != 201 {
		t.Fatalf("create gateway item: %d", code)
	}
	billGenerated := bill["generated_at"]
	e.tick(now.Add(time.Minute))
	if !strings.Contains(highlightText(e.day(owner, gateway, today)), "PROJ-2 加上重试") {
		t.Fatalf("Gateway report should pick up the new item")
	}
	if e.calls("Gateway") != 2 || e.calls("Billing") != 1 {
		t.Fatalf("an unchanged project must be skipped, got %v", e.reportCalls)
	}
	if got := e.day(owner, billing, today)["generated_at"]; got != billGenerated {
		t.Fatalf("Billing report regenerated without changes: %v -> %v", billGenerated, got)
	}

	// Before 02:00 the next day the report stays open and out of memory.
	tomorrow := todayStart.AddDate(0, 0, 1)
	e.tick(tomorrow.Add(119 * time.Minute))
	if st := e.day(owner, gateway, today)["status"]; st != "updating" {
		t.Fatalf("before 02:00 want updating, got %v", st)
	}
	if e.hs.HasDoc("project_"+gateway, "daily_report:"+today) {
		t.Fatalf("an open report must not reach project memory")
	}

	// 02:00 finalizes yesterday once and writes it to each project's memory.
	e.tick(tomorrow.Add(2 * time.Hour))
	for _, pid := range []string{gateway, billing} {
		if st := e.day(owner, pid, today)["status"]; st != "finalized" {
			t.Fatalf("project %s: want finalized after 02:00, got %v", pid, st)
		}
		if !e.hs.HasDoc("project_"+pid, "daily_report:"+today) {
			t.Fatalf("project %s: finalized report missing from project memory", pid)
		}
	}
	for _, pid := range []string{quiet, off} {
		if e.hs.HasDoc("project_"+pid, "daily_report:"+today) || e.day(owner, pid, today) != nil {
			t.Fatalf("project %s had no report and must not get one when finalizing", pid)
		}
	}
	if !strings.Contains(e.hs.DocContent("project_"+gateway, "daily_report:"+today), "PROJ-2 加上重试") {
		t.Fatalf("project memory should hold the report text, got %q", e.hs.DocContent("project_"+gateway, "daily_report:"+today))
	}
	finalized := e.day(owner, gateway, today)["generated_at"]
	e.tick(tomorrow.Add(150 * time.Minute))
	if got := e.day(owner, gateway, today)["generated_at"]; got != finalized {
		t.Fatalf("a finalized day is finalized once, regenerated: %v -> %v", finalized, got)
	}
	if e.calls("Gateway") != 2 || e.calls("Billing") != 1 {
		t.Fatalf("finalizing unchanged reports must not call the model again, got %v", e.reportCalls)
	}
}

func (e *reportEnv) refresh(who visMember, body map[string]any) (int, map[string]any) {
	e.t.Helper()
	return e.do("POST", "/api/v1/reports/daily/refresh", who.token, body)
}

// mcpReport calls an MCP tool as who and returns its decoded output, or nil
// when the tool reported an error.
func (e *reportEnv) mcpTool(who visMember, tool string, args map[string]any) map[string]any {
	e.t.Helper()
	code, resp := e.do("POST", "/api/v1/auth/mcp-tokens", who.token, map[string]any{"name": "agent-" + who.id + "-" + tool})
	if code != 200 && code != 201 {
		e.t.Fatalf("mint mcp token: %d %v", code, resp)
	}
	code, resp = e.do("POST", "/mcp", resp["token"].(string), map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": args},
	})
	if code != 200 {
		e.t.Fatalf("mcp %s: %d %v", tool, code, resp)
	}
	result := resp["result"].(map[string]any)
	if result["isError"] == true {
		return nil
	}
	var out map[string]any
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		e.t.Fatalf("decode %s output %q: %v", tool, text, err)
	}
	return out
}

func keys(m map[string][]map[string]any) map[string]bool {
	out := map[string]bool{}
	for k := range m {
		out[k] = true
	}
	return out
}

// TestOnlyOwnersRefreshAndReadersSeeTheirProjects: refreshing is for project
// owners (403 otherwise) and regenerates even without changes; reading follows
// read access, groups by project, takes a member filter and at most 31 days,
// over HTTP and MCP alike.
func TestOnlyOwnersRefreshAndReadersSeeTheirProjects(t *testing.T) {
	e := newReportEnv(t)
	owner := e.login("owner@company.com", "Owner")
	bob := e.login("bob@company.com", "Bob")
	carol := e.login("carol@company.com", "Carol")

	gateway := e.createProject(owner, map[string]any{"name": "Gateway", "visibility": "invite_only"})["id"].(string)
	billing := e.createProject(owner, map[string]any{"name": "Billing", "visibility": "private"})["id"].(string)
	off := e.createProject(owner, map[string]any{"name": "Off", "visibility": "private"})["id"].(string)
	docs := e.createProject(carol, map[string]any{"name": "Docs", "visibility": "public"})["id"].(string)
	e.invite(owner, gateway, bob, "write")
	e.setDailyReport(owner, gateway, true)
	e.setDailyReport(owner, billing, true)
	e.setDailyReport(carol, docs, true)

	e.createSharedItem(owner, gateway, "Owner 的网关事项")
	e.createSharedItem(bob, gateway, "Bob 的网关事项")
	e.createSharedItem(owner, billing, "账单事项")
	e.createSharedItem(owner, off, "关掉日报的项目里的事项")
	e.createSharedItem(carol, docs, "文档事项")
	now := time.Now()
	today, _ := shanghaiDay(t, now)

	// Members who are not the owner cannot refresh.
	if code, resp := e.refresh(bob, map[string]any{"project_id": gateway}); code != 403 {
		t.Fatalf("a writer who is not the owner must get 403, got %d %v", code, resp)
	}
	if code, resp := e.refresh(bob, map[string]any{}); code != 403 {
		t.Fatalf("a member who owns no project with a daily report must get 403, got %d %v", code, resp)
	}
	if code, resp := e.refresh(carol, map[string]any{"project_id": billing}); code != 403 {
		t.Fatalf("a member without access must get 403, got %d %v", code, resp)
	}
	if code, resp := e.refresh(owner, map[string]any{"project_id": off}); code != 409 {
		t.Fatalf("refreshing a project with the daily report off: want 409, got %d %v", code, resp)
	}
	if e.calls("Gateway")+e.calls("Billing") != 0 {
		t.Fatalf("refused refreshes must not generate, got %v", e.reportCalls)
	}

	// The owner refreshes one project, and again without changes.
	code, resp := e.refresh(owner, map[string]any{"project_id": gateway})
	if code != 200 {
		t.Fatalf("owner refresh failed: %d %v", code, resp)
	}
	if got := projectDays(t, resp["report"]); len(got) != 1 || len(got[gateway]) != 1 {
		t.Fatalf("refresh should answer with the refreshed project's report, got %v", got)
	}
	if code, _ := e.refresh(owner, map[string]any{"project_id": gateway}); code != 200 || e.calls("Gateway") != 2 {
		t.Fatalf("a manual refresh regenerates even without changes, got %d calls", e.calls("Gateway"))
	}
	// Without a project it refreshes every project the caller owns with the report on.
	if code, _ := e.refresh(owner, map[string]any{}); code != 200 {
		t.Fatalf("owner refresh of all their projects failed: %d", code)
	}
	if e.calls("Gateway") != 3 || e.calls("Billing") != 1 || e.calls("Docs") != 0 || e.calls("Off") != 0 {
		t.Fatalf("want Gateway and Billing refreshed only, got %v", e.reportCalls)
	}
	e.tick(now) // Docs gets its report from the round.

	// Reading follows read access and groups by project.
	if got := keys(e.reports(owner, "date="+today)); !got[gateway] || !got[billing] || !got[docs] || len(got) != 3 {
		t.Fatalf("owner should see Gateway, Billing and the public Docs, got %v", got)
	}
	if got := keys(e.reports(bob, "date="+today)); !got[gateway] || !got[docs] || len(got) != 2 {
		t.Fatalf("Bob should see Gateway and Docs only, got %v", got)
	}
	if got := keys(e.reports(carol, "date="+today)); !got[docs] || len(got) != 1 {
		t.Fatalf("Carol should see Docs only, got %v", got)
	}
	if code, _ := e.do("GET", "/api/v1/reports/daily?date="+today+"&project_id="+billing, carol.token, nil); code != 403 {
		t.Fatalf("reading a project without access: want 403, got %d", code)
	}
	code, resp = e.do("GET", "/api/v1/reports/daily?date="+today, bob.token, nil)
	for _, raw := range resp["report"].(map[string]any)["projects"].([]any) {
		p := raw.(map[string]any)
		if p["project_id"] == gateway && (p["permission"] != "write" || p["project_name"] != "Gateway") {
			t.Fatalf("Gateway group should carry Bob's permission and the name, got %v", p)
		}
	}

	// Member filter: only that member's records and progress.
	bobDay := e.reports(bob, "date="+today+"&project_id="+gateway+"&member=me")[gateway][0]
	if text := highlightText(bobDay); !strings.Contains(text, "Bob 的网关事项") || strings.Contains(text, "Owner 的网关事项") {
		t.Fatalf("member=me should keep only Bob's progress, got:\n%s", text)
	}
	for _, raw := range bobDay["sections"].(map[string]any)["records"].([]any) {
		if raw.(map[string]any)["author_id"] != bob.id {
			t.Fatalf("member=me leaked another member's record: %v", raw)
		}
	}

	// Ranges: up to 31 days.
	_, todayStart := shanghaiDay(t, now)
	start := todayStart.AddDate(0, 0, -30).Format("2006-01-02")
	if code, _ := e.do("GET", "/api/v1/reports/daily?start_date="+start+"&end_date="+today, bob.token, nil); code != 200 {
		t.Fatalf("a 31-day range should be allowed, got %d", code)
	}
	start = todayStart.AddDate(0, 0, -31).Format("2006-01-02")
	if code, _ := e.do("GET", "/api/v1/reports/daily?start_date="+start+"&end_date="+today, bob.token, nil); code != 400 {
		t.Fatalf("a 32-day range should be refused, got %d", code)
	}

	// MCP reads the same reports with the same access; the team report tool is gone.
	out := e.mcpTool(bob, "get_project_daily_report", map[string]any{"date": today})
	if out == nil {
		t.Fatalf("get_project_daily_report failed")
	}
	if got := keys(projectDays(t, out)); !got[gateway] || !got[docs] || len(got) != 2 {
		t.Fatalf("MCP: Bob should see Gateway and Docs only, got %v", got)
	}
	if out := e.mcpTool(carol, "get_project_daily_report", map[string]any{"project_id": billing}); out != nil {
		t.Fatalf("MCP: Carol must not read Billing, got %v", out)
	}
	if out := e.mcpTool(bob, "get_team_daily_report", map[string]any{"date": today}); out != nil {
		t.Fatalf("get_team_daily_report must be gone, got %v", out)
	}
	if e.calls("Gateway") != 3 || e.calls("Billing") != 1 || e.calls("Docs") != 1 {
		t.Fatalf("reading must not generate, got %v", e.reportCalls)
	}
}

// TestLinkedThreadsNeedEvidenceAndEmptyDaysLoseTheirReport: the server keeps
// only what the records back: a linked thread needs a stated reason and at
// least two real records, made-up refs are dropped. When a day's content goes
// away, its report goes too.
func TestLinkedThreadsNeedEvidenceAndEmptyDaysLoseTheirReport(t *testing.T) {
	e := newReportEnv(t)
	owner := e.login("owner@company.com", "Owner")
	gateway := e.createProject(owner, map[string]any{"name": "Gateway", "visibility": "private"})["id"].(string)
	e.setDailyReport(owner, gateway, true)
	_, first := e.createSharedItem(owner, gateway, "PROJ-3 登录超时复现")
	_, second := e.createSharedItem(owner, gateway, "PROJ-3 加上重试")
	e.answer = func(refs []string) string {
		b, _ := json.Marshal(map[string]any{
			"summary": "推进了 PROJ-3",
			"highlights": []map[string]any{
				{"kind": "linked_thread", "text": "PROJ-3 从复现到加上重试", "evidence_reason": "同一个工单 PROJ-3", "source_refs": refs},
				{"kind": "linked_thread", "text": "没有依据的合并", "source_refs": refs},
				{"kind": "standalone", "text": "编造的进展", "source_refs": []string{"item:NOPE-1"}},
			},
		})
		return string(b)
	}
	now := time.Now()
	today, _ := shanghaiDay(t, now)
	e.tick(now)

	day := e.day(owner, gateway, today)
	if day == nil {
		t.Fatalf("want a report")
	}
	hl := day["highlights"].([]any)
	if len(hl) != 2 {
		t.Fatalf("want the made-up entry dropped, got %v", hl)
	}
	linked, unbacked := hl[0].(map[string]any), hl[1].(map[string]any)
	if linked["kind"] != "linked_thread" || linked["evidence_reason"] != "同一个工单 PROJ-3" || len(linked["source_refs"].([]any)) != 2 {
		t.Fatalf("a linked thread with a reason and two records stays linked, got %v", linked)
	}
	if unbacked["kind"] != "standalone" || unbacked["evidence_reason"] != nil {
		t.Fatalf("a linked thread without a reason becomes standalone, got %v", unbacked)
	}
	if md := day["content_md"].(string); !strings.Contains(md, "同一个工单 PROJ-3") || strings.Contains(md, "编造的进展") {
		t.Fatalf("markdown should show the reason and drop made-up entries:\n%s", md)
	}

	// Both items are discarded: the day has nothing left, so the report goes.
	for _, id := range []string{first, second} {
		if code, resp := e.do("POST", "/api/v1/items/"+id+"/state", owner.token, map[string]any{"state": "discarded"}); code != 200 {
			t.Fatalf("discard %s: %d %v", id, code, resp)
		}
	}
	e.tick(now.Add(time.Minute))
	if d := e.day(owner, gateway, today); d != nil {
		t.Fatalf("a day without content has no report, got %v", d)
	}
}
