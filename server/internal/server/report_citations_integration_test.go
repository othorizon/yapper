package server_test

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// reportChain is three consecutive past days of one project's reports:
// D1 has PROJ-1 and PROJ-2 (takes d1-a, d1-b), D2 has PROJ-3, D3 has PROJ-4.
// Each day's report is written by a 10:30 round and finalized at 02:00 the
// next day, so all three are final when buildChain returns.
type reportChain struct {
	base       time.Time // D1 00:00, team timezone
	d1, d2, d3 string
}

func newReportChain(t *testing.T) reportChain {
	t.Helper()
	_, todayStart := shanghaiDay(t, time.Now())
	base := todayStart.AddDate(0, 0, -5)
	c := reportChain{base: base}
	c.d1 = base.Format("2006-01-02")
	c.d2 = base.AddDate(0, 0, 1).Format("2006-01-02")
	c.d3 = base.AddDate(0, 0, 2).Format("2006-01-02")
	return c
}

func (c reportChain) at(day int, hm time.Duration) time.Time {
	return c.base.AddDate(0, 0, day).Add(hm)
}

func (e *reportEnv) buildChain(who visMember, projectID string, c reportChain) {
	e.t.Helper()
	takes := [][]struct{ id, text string }{
		{{"d1-a", "修复 PROJ-1 的登录超时"}, {"d1-b", "PROJ-2 的 PR 已经合了"}},
		{{"d2-a", "PROJ-3 接着加上重试"}},
		{{"d3-a", "PROJ-4 灰度上线"}},
	}
	for day, list := range takes {
		for i, tk := range list {
			e.finalize(who, tk.id, tk.text, projectID, c.at(day, 10*time.Hour+time.Duration(i)*5*time.Minute))
		}
		e.processEpisodes()
		e.tick(c.at(day, 10*time.Hour+30*time.Minute))
		e.tick(c.at(day+1, 2*time.Hour))
	}
}

// citeLatest makes the mock model cite the latest earlier report it is offered,
// plus dates the server must refuse (one that has no report, the report's own
// date, one that is not a date). withText puts the offered report's text in the
// history context, so a change to it changes the citing report.
func citeLatest(withText bool) func(string, []offeredReport) ([]string, string) {
	return func(date string, offered []offeredReport) ([]string, string) {
		if len(offered) == 0 {
			return nil, ""
		}
		latest := offered[0]
		for _, o := range offered {
			if o.Date > latest.Date {
				latest = o
			}
		}
		history := "延续 " + latest.Date
		if withText {
			history += "：" + strings.ReplaceAll(latest.Text, "\n", " / ")
		}
		return []string{latest.Date, "2000-01-01", date, "not-a-date"}, history
	}
}

func (e *reportEnv) callCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.dateOrder)
}

// datesSince returns the report dates the model was asked for after the n-th call.
func (e *reportEnv) datesSince(n int) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string{}, e.dateOrder[n:]...)
}

func referencedDates(day map[string]any) []string {
	out := []string{}
	raw, _ := day["referenced_dates"].([]any)
	for _, d := range raw {
		out = append(out, d.(string))
	}
	return out
}

func firstHistory(day map[string]any) (string, []string) {
	hl := day["highlights"].([]any)
	if len(hl) == 0 {
		return "", nil
	}
	h := hl[0].(map[string]any)
	text, _ := h["history_context"].(string)
	dates := []string{}
	raw, _ := h["referenced_report_dates"].([]any)
	for _, d := range raw {
		dates = append(dates, d.(string))
	}
	return text, dates
}

// TestReportsCiteEarlierReportsAndChangesCascadeInDateOrder: a report is
// offered the project's earlier reports and keeps only citations of real,
// earlier reports. When D1 changes (a take moves out), the next round
// regenerates D1 although it is final, then D2 that cites it, then D3 that
// cites D2, in date order; the finals stay final and their memory documents
// are rewritten.
func TestReportsCiteEarlierReportsAndChangesCascadeInDateOrder(t *testing.T) {
	e := newReportEnv(t)
	owner := e.login("owner@company.com", "Owner")
	pid := e.createProject(owner, map[string]any{"name": "Gateway", "visibility": "private"})["id"].(string)
	e.setDailyReport(owner, pid, true)
	e.cite = citeLatest(true)
	c := newReportChain(t)
	e.buildChain(owner, pid, c)

	d1, d2, d3 := e.day(owner, pid, c.d1), e.day(owner, pid, c.d2), e.day(owner, pid, c.d3)
	if d1 == nil || d2 == nil || d3 == nil {
		t.Fatalf("want three reports, got %v / %v / %v", d1, d2, d3)
	}
	if got := referencedDates(d1); len(got) != 0 {
		t.Fatalf("D1 has no earlier report to cite, got %v", got)
	}
	if got := referencedDates(d2); !slices.Equal(got, []string{c.d1}) {
		t.Fatalf("D2 should cite only D1 (made-up, own and malformed dates refused), got %v", got)
	}
	if got := referencedDates(d3); !slices.Equal(got, []string{c.d2}) {
		t.Fatalf("D3 should cite only D2, got %v", got)
	}
	history, dates := firstHistory(d2)
	if !strings.Contains(history, "PROJ-2") || !slices.Equal(dates, []string{c.d1}) {
		t.Fatalf("D2's history context should come from D1 and name it, got %q %v", history, dates)
	}
	if history, _ := firstHistory(d3); !strings.Contains(history, "PROJ-2") {
		t.Fatalf("D3's history should carry D2's (which carries D1), got %q", history)
	}
	if md := d2["content_md"].(string); !strings.Contains(md, "历史背景") || !strings.Contains(md, c.d1) {
		t.Fatalf("D2's markdown should show the history and the cited date:\n%s", md)
	}
	if doc := e.hs.DocContent("project_"+pid, "daily_report:"+c.d2); !strings.Contains(doc, "历史背景") {
		t.Fatalf("D2's memory document should hold its history too, got %q", doc)
	}

	// PROJ-2 leaves D1. Nothing changes until a round runs.
	if code, resp := e.moveDictation(owner, "d1-b", nil); code != 200 {
		t.Fatalf("move d1-b out: %d %v", code, resp)
	}
	if !strings.Contains(highlightText(e.day(owner, pid, c.d1)), "PROJ-2") {
		t.Fatalf("D1 changed before a round ran")
	}
	before := e.callCount()
	e.tick(time.Now())

	if got := e.datesSince(before); !slices.Equal(got, []string{c.d1, c.d2, c.d3}) {
		t.Fatalf("want D1, D2, D3 regenerated once each in date order, got %v", got)
	}
	for _, date := range []string{c.d1, c.d2, c.d3} {
		day := e.day(owner, pid, date)
		if day["status"] != "finalized" {
			t.Fatalf("%s: a regenerated final report stays final, got %v", date, day["status"])
		}
		if strings.Contains(day["content_md"].(string), "PROJ-2") {
			t.Fatalf("%s still mentions the moved take:\n%s", date, day["content_md"])
		}
		doc := e.hs.DocContent("project_"+pid, "daily_report:"+date)
		if doc == "" || strings.Contains(doc, "PROJ-2") {
			t.Fatalf("%s: memory document should be rewritten without the moved take, got %q", date, doc)
		}
	}
	if !strings.Contains(highlightText(e.day(owner, pid, c.d1)), "PROJ-1") {
		t.Fatalf("D1 lost the take that stayed")
	}
	if got := referencedDates(e.day(owner, pid, c.d3)); !slices.Equal(got, []string{c.d2}) {
		t.Fatalf("D3 should still cite D2, got %v", got)
	}

	// The events are consumed: the next round regenerates nothing.
	before = e.callCount()
	e.tick(time.Now().Add(time.Minute))
	if got := e.datesSince(before); len(got) != 0 {
		t.Fatalf("a round without new events or content regenerated %v", got)
	}
}

// TestAnUnchangedReportStopsTheCascade: when D1 changes but D2 comes out the
// same, D2 is regenerated and D3, which cites only D2, is left alone.
func TestAnUnchangedReportStopsTheCascade(t *testing.T) {
	e := newReportEnv(t)
	owner := e.login("owner@company.com", "Owner")
	pid := e.createProject(owner, map[string]any{"name": "Gateway", "visibility": "private"})["id"].(string)
	e.setDailyReport(owner, pid, true)
	c := newReportChain(t)
	// D2 cites D1 without using its text; D3 uses D2's text.
	e.cite = func(date string, offered []offeredReport) ([]string, string) {
		return citeLatest(date != c.d2)(date, offered)
	}
	e.buildChain(owner, pid, c)
	d3Before := e.day(owner, pid, c.d3)
	if got := referencedDates(e.day(owner, pid, c.d2)); !slices.Equal(got, []string{c.d1}) {
		t.Fatalf("setup: D2 should cite D1, got %v", got)
	}

	if code, resp := e.moveDictation(owner, "d1-b", nil); code != 200 {
		t.Fatalf("move d1-b out: %d %v", code, resp)
	}
	before := e.callCount()
	e.tick(time.Now())
	if got := e.datesSince(before); !slices.Equal(got, []string{c.d1, c.d2}) {
		t.Fatalf("want D1 and D2 regenerated and D3 left alone, got %v", got)
	}
	if strings.Contains(e.day(owner, pid, c.d1)["content_md"].(string), "PROJ-2") {
		t.Fatalf("D1 should no longer mention the moved take")
	}
	if got := e.day(owner, pid, c.d3); got["generated_at"] != d3Before["generated_at"] || got["content_md"] != d3Before["content_md"] {
		t.Fatalf("D3 must not change when D2 did not: %v -> %v", d3Before["generated_at"], got["generated_at"])
	}
}

// TestEventsWaitForARoundOrTheOwnersRefresh: deleting a day's only takes
// changes no report by itself; reading or a refused refresh does not consume
// the events either. The owner's refresh does: the emptied day loses its
// report and memory document, and the reports citing it are regenerated
// without the citation.
func TestEventsWaitForARoundOrTheOwnersRefresh(t *testing.T) {
	e := newReportEnv(t)
	owner := e.login("owner@company.com", "Owner")
	bob := e.login("bob@company.com", "Bob")
	pid := e.createProject(owner, map[string]any{"name": "Gateway", "visibility": "invite_only"})["id"].(string)
	e.invite(owner, pid, bob, "write")
	e.setDailyReport(owner, pid, true)
	e.cite = citeLatest(true)
	c := newReportChain(t)
	e.buildChain(owner, pid, c)

	for _, take := range []string{"d1-a", "d1-b"} {
		if code, resp := e.do("DELETE", "/api/v1/assets/voice/"+take, owner.token, nil); code != 200 {
			t.Fatalf("delete %s: %d %v", take, code, resp)
		}
	}
	before := e.callCount()
	if e.day(owner, pid, c.d1) == nil || e.day(bob, pid, c.d1) == nil {
		t.Fatalf("reading must not consume events: D1 should still be there")
	}
	if code, _ := e.refresh(bob, map[string]any{"project_id": pid}); code != 403 {
		t.Fatalf("a writer who is not the owner cannot refresh, got %d", code)
	}
	if e.day(owner, pid, c.d1) == nil || !e.hs.HasDoc("project_"+pid, "daily_report:"+c.d1) {
		t.Fatalf("a refused refresh must not consume events")
	}

	if code, resp := e.refresh(owner, map[string]any{"project_id": pid}); code != 200 {
		t.Fatalf("owner refresh: %d %v", code, resp)
	}
	if d := e.day(owner, pid, c.d1); d != nil {
		t.Fatalf("D1 has no content left and should lose its report, got %v", d)
	}
	if e.hs.HasDoc("project_"+pid, "daily_report:"+c.d1) {
		t.Fatalf("D1's memory document should be deleted")
	}
	d2 := e.day(owner, pid, c.d2)
	if got := referencedDates(d2); len(got) != 0 {
		t.Fatalf("D2 can no longer cite D1, got %v", got)
	}
	if strings.Contains(d2["content_md"].(string), "PROJ-1") || strings.Contains(e.hs.DocContent("project_"+pid, "daily_report:"+c.d2), "PROJ-1") {
		t.Fatalf("D2 should not carry D1's history any more:\n%s", d2["content_md"])
	}
	if got := e.datesSince(before); !slices.Equal(got, []string{c.d2, c.d3}) {
		t.Fatalf("want D2 then D3 regenerated by the refresh, got %v", got)
	}
	if got := referencedDates(e.day(owner, pid, c.d3)); !slices.Equal(got, []string{c.d2}) {
		t.Fatalf("D3 should still cite D2, got %v", got)
	}

	before = e.callCount()
	e.tick(time.Now())
	if got := e.datesSince(before); len(got) != 0 {
		t.Fatalf("the refresh consumed the events; a round regenerated %v", got)
	}
}

// TestCitationsAndCascadeWorkWithoutHindsight: with no memory engine, reports
// still cite earlier reports and changes still cascade.
func TestCitationsAndCascadeWorkWithoutHindsight(t *testing.T) {
	e := newReportEnvWith(t, false)
	owner := e.login("owner@company.com", "Owner")
	pid := e.createProject(owner, map[string]any{"name": "Gateway", "visibility": "private"})["id"].(string)
	e.setDailyReport(owner, pid, true)
	e.cite = citeLatest(true)
	c := newReportChain(t)
	e.buildChain(owner, pid, c)

	if got := referencedDates(e.day(owner, pid, c.d3)); !slices.Equal(got, []string{c.d2}) {
		t.Fatalf("D3 should cite D2, got %v", got)
	}
	if code, resp := e.moveDictation(owner, "d1-b", nil); code != 200 {
		t.Fatalf("move d1-b out: %d %v", code, resp)
	}
	before := e.callCount()
	e.tick(time.Now())
	if got := e.datesSince(before); !slices.Equal(got, []string{c.d1, c.d2, c.d3}) {
		t.Fatalf("want D1, D2, D3 regenerated in date order, got %v", got)
	}
	for _, date := range []string{c.d1, c.d2, c.d3} {
		day := e.day(owner, pid, date)
		if day["status"] != "finalized" || strings.Contains(day["content_md"].(string), "PROJ-2") {
			t.Fatalf("%s: want a final report without the moved take, got %v\n%s", date, day["status"], day["content_md"])
		}
	}
	e.hs.mu.Lock()
	defer e.hs.mu.Unlock()
	for bank, docs := range e.hs.docs {
		if len(docs) > 0 {
			t.Fatalf("Hindsight is off; bank %s should get nothing, got %d docs", bank, len(docs))
		}
	}
}
