package server_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/blurt/team-server/internal/memory"
)

// deleteProjectFixture is one public project (with a kept invitation) with everything a project
// can hold: dictations from two members (one included in project memory), an
// item with an attachment shared directly with a non-member, a project note, a
// daily report citing an earlier one, an overview, a pending event and team
// vocabulary sources. A second project (other) must come through untouched.
type deleteProjectFixture struct {
	e                *reportEnv
	owner, bob, cara visMember
	admin            visMember
	pid, other       string
	sharedItem       string // owner's item, shared directly with cara
	bobItem          string
	itemVersion      float64
}

func newDeleteProjectFixture(t *testing.T) *deleteProjectFixture {
	t.Helper()
	e := newReportEnv(t)
	f := &deleteProjectFixture{e: e}
	f.owner = e.login("owner@company.com", "Owner")
	f.bob = e.login("bob@company.com", "Bob")
	f.cara = e.login("cara@company.com", "Cara")
	f.admin = e.login("admin@company.com", "Admin")

	f.pid = e.createProject(f.owner, map[string]any{"name": "Gateway", "visibility": "public"})["id"].(string)
	f.other = e.createProject(f.owner, map[string]any{"name": "Billing", "visibility": "public"})["id"].(string)
	e.invite(f.owner, f.pid, f.bob, "write")
	for _, pid := range []string{f.pid, f.other} {
		e.setDailyReport(f.owner, pid, true)
		e.setOverview(f.owner, pid, true)
	}

	now := time.Now()
	e.finalize(f.bob, "take-bob-work", "修复 PROJ-1 的登录超时", f.pid, now)
	e.finalize(f.owner, "take-owner-work", "PROJ-2 网关限流上线", f.pid, now.Add(time.Second))
	e.finalize(f.owner, "take-owner-moved", "PROJ-3 准备移走", f.pid, now.Add(2*time.Second))
	e.finalize(f.owner, "take-billing", "PROJ-7 对账", f.other, now.Add(3*time.Second))
	e.processEpisodes()

	if _, err := e.app.Pool.Exec(context.Background(), `
		INSERT INTO user_files (id, user_id, category, object_key, filename, size_bytes, content_type, status, committed_at)
		VALUES ('file_apple_frame', $1, 'screenshot', 'users/owner/file_apple_frame.png', 'apple.png', 128, 'image/png', 'committed', now())
	`, uuid.MustParse(f.owner.id)); err != nil {
		t.Fatalf("seed owner file_apple_frame: %v", err)
	}
	code, resp := e.do("POST", "/api/v1/items", f.owner.token, map[string]any{
		"project_id": f.pid, "project_shared": true, "title": "Apple 网关重试", "kind": "task",
		"attachments": []map[string]any{{"file_id": "file_apple_frame", "kind": "frame"}},
	})
	if code != 201 {
		t.Fatalf("create shared item: %d %v", code, resp)
	}
	f.sharedItem = resp["item"].(map[string]any)["id"].(string)
	if code, resp := e.do("PUT", "/api/v1/items/"+f.sharedItem+"/shares", f.owner.token, map[string]any{"target_user_id": f.cara.id, "permission": "read"}); code != 200 {
		t.Fatalf("share item with cara: %d %v", code, resp)
	}
	if code, id := e.createSharedItem(f.bob, f.pid, "Birch 补监控"); code != 201 {
		t.Fatalf("create bob's item: %d", code)
	} else {
		f.bobItem = id
	}
	if code, _ := e.createSharedItem(f.owner, f.other, "Cedar 对账脚本"); code != 201 {
		t.Fatalf("create billing item: %d", code)
	}
	if res, isErr := e.callOverviewMCP(e.mcpToken(f.bob), "save_memory_note", map[string]any{
		"scope": "project", "project_id": f.pid, "title": "结论", "content": "Dune 网关超时改为 30 秒",
	}); isErr {
		t.Fatalf("save project note: %v", res)
	}
	if err := e.app.Memory.FlushItemSyncs(context.Background()); err != nil {
		t.Fatalf("flush item syncs: %v", err)
	}

	// Today's report, finalized at 02:00 tomorrow, then the overview refresh.
	_, todayStart := shanghaiDay(t, now)
	e.tick(now)
	e.tick(todayStart.AddDate(0, 0, 1).Add(2*time.Hour + time.Minute))

	// An earlier report that today's cites, and team vocabulary learned here.
	ctx := context.Background()
	yesterday := todayStart.AddDate(0, 0, -1).Format("2006-01-02")
	today := todayStart.Format("2006-01-02")
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO daily_reports (id, project_id, report_date, status, summary_text) VALUES ('rep_yesterday', $1, $2, 'finalized', 'earlier')`, []any{f.pid, yesterday}},
		{`INSERT INTO daily_report_references (project_id, report_date, referenced_report_date) VALUES ($1, $2, $3)`, []any{f.pid, today, yesterday}},
		{`INSERT INTO vocab_term_sources (term_key, project_id) VALUES ('gateway', $1), ('gateway', $2)`, []any{f.pid, f.other}},
	} {
		if _, err := e.app.Pool.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatalf("seed %q: %v", q.sql, err)
		}
	}

	// A pending event: the owner moves one take out; no round runs after it.
	if code, resp := e.moveDictation(f.owner, "take-owner-moved", nil); code != 200 {
		t.Fatalf("move take out: %d %v", code, resp)
	}

	code, resp = e.do("GET", "/api/v1/items/"+f.sharedItem, f.owner.token, nil)
	if code != 200 {
		t.Fatalf("get shared item: %d %v", code, resp)
	}
	f.itemVersion = resp["item"].(map[string]any)["version"].(float64)

	// The fixture really holds what the deletion must clean up.
	bank := memory.ProjectBankID(f.pid)
	for _, doc := range []string{"item_" + f.sharedItem, "item_" + f.bobItem} {
		if !e.hs.HasDoc(bank, doc) {
			t.Fatalf("fixture: %s missing from %s", doc, bank)
		}
	}
	if !e.bankMentions(bank, "工作摘要：PROJ-1") || !e.bankMentions(bank, "Dune") {
		t.Fatalf("fixture: project bank lacks the dictation episode or the note")
	}
	if e.hs.HasDoc(memory.SharedItemsBankID, "item_"+f.sharedItem) {
		t.Fatalf("fixture: a public project's items stay out of shared_items")
	}
	for table, n := range f.projectRows(t) {
		if n == 0 && table != "memory_notes(deleted)" {
			t.Fatalf("fixture: no %s rows for the project", table)
		}
	}
	return f
}

// projectRows counts, per table, the rows still tied to the deleted project.
func (f *deleteProjectFixture) projectRows(t *testing.T) map[string]int {
	t.Helper()
	out := map[string]int{}
	for table, q := range map[string]string{
		"daily_reports":           `SELECT count(*) FROM daily_reports WHERE project_id = $1`,
		"daily_report_references": `SELECT count(*) FROM daily_report_references WHERE project_id = $1`,
		"project_report_events":   `SELECT count(*) FROM project_report_events WHERE project_id = $1`,
		"mental_model_states":     `SELECT count(*) FROM mental_model_states WHERE project_id = $1`,
		"project_shares":          `SELECT count(*) FROM project_shares WHERE project_id = $1`,
		"vocab_term_sources":      `SELECT count(*) FROM vocab_term_sources WHERE project_id = $1`,
		"memory_notes":            `SELECT count(*) FROM memory_notes WHERE project_id = $1 AND deleted_at IS NULL`,
		"voice_assets":            `SELECT count(*) FROM voice_assets WHERE project_id = $1 AND deleted_at IS NULL`,
		"items":                   `SELECT count(*) FROM items WHERE project_id = $1 AND deleted_at IS NULL`,
	} {
		var n int
		if err := f.e.app.Pool.QueryRow(context.Background(), q, f.pid).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		out[table] = n
	}
	return out
}

func (f *deleteProjectFixture) deleteAs(who visMember) (int, map[string]any) {
	return f.e.do("DELETE", "/api/v1/projects/"+f.pid, who.token, nil)
}

// TestDeletingAProjectReturnsContentToUnassignedAndCleansUp: only the owner
// deletes. Dictations and items go back to their owners' Unassigned with their
// text, audio, attachments and direct shares; the project's reports, citations,
// events, overview state, invitations, notes and vocabulary sources are gone and
// both switches are off; the overview is cleared and the project bank deleted;
// the directly shared item is still found by the person it was shared with.
func TestDeletingAProjectReturnsContentToUnassignedAndCleansUp(t *testing.T) {
	f := newDeleteProjectFixture(t)
	e := f.e
	bank := memory.ProjectBankID(f.pid)
	otherDocs := e.hs.DocCount(memory.ProjectBankID(f.other))
	before := time.Now().UTC().Add(-time.Second)

	// Only the owner: an invited writer and an admin (on the member API) can't.
	for _, who := range []visMember{f.bob, f.admin} {
		if code, resp := f.deleteAs(who); code != 403 {
			t.Fatalf("a non-owner deleting the project: want 403, got %d %v", code, resp)
		}
	}
	if code, resp := f.deleteAs(f.cara); code != 403 && code != 404 {
		t.Fatalf("a non-member deleting the project: want 403/404, got %d %v", code, resp)
	}
	if p := e.visEnv.listedProject(f.bob, f.pid); p == nil {
		t.Fatalf("a refused delete must leave the project in place")
	}

	if code, resp := f.deleteAs(f.owner); code != 200 {
		t.Fatalf("owner deletes the project: %d %v", code, resp)
	}
	if code, resp := f.deleteAs(f.owner); code != 404 {
		t.Fatalf("deleting it again: want 404, got %d %v", code, resp)
	}

	// The project is gone for everyone, and so are its notes and reports.
	for _, who := range []visMember{f.owner, f.bob} {
		if p := e.visEnv.listedProject(who, f.pid); p != nil {
			t.Fatalf("deleted project still listed: %v", p)
		}
	}
	if code, _ := e.do("GET", "/api/v1/projects/"+f.pid+"/notes", f.owner.token, nil); code != 404 {
		t.Fatalf("notes of a deleted project: want 404, got %d", code)
	}
	if code, _ := e.do("GET", "/api/v1/reports/daily?project_id="+f.pid, f.owner.token, nil); code == 200 {
		t.Fatalf("daily report of a deleted project must not be served")
	}

	// Dictations: back in each speaker's Unassigned, text kept, project memory reset.
	for who, takes := range map[visMember][]string{f.bob: {"take-bob-work"}, f.owner: {"take-owner-work", "take-owner-moved"}} {
		rows := e.dictations(who)
		for _, take := range takes {
			row := rows[take]
			if row == nil {
				t.Fatalf("%s vanished from its speaker's history", take)
			}
			if row["project_id"] != nil || row["project_memory_status"] != "unassigned" || row["project_summary"] != nil && row["project_summary"] != "" {
				t.Fatalf("%s should be Unassigned with project memory reset, got %v", take, row)
			}
			if !strings.Contains(row["raw_text"].(string), "PROJ-") {
				t.Fatalf("%s lost its text: %v", take, row)
			}
		}
	}
	if row := e.dictations(f.owner)["take-billing"]; row["project_id"] != f.other || row["project_memory_status"] != "included" {
		t.Fatalf("another project's dictation must be untouched, got %v", row)
	}
	// Clients syncing since before the delete pick the change up.
	code, resp := e.do("GET", "/api/v1/assets/voice?source_type=dictation&after_updated_at="+before.Format(time.RFC3339Nano), f.bob.token, nil)
	if code != 200 || len(resp["assets"].([]any)) == 0 {
		t.Fatalf("an incremental sync must return the moved dictation, got %d %v", code, resp)
	}

	// Items: Unassigned, version + 1, attachments and direct shares kept.
	code, resp = e.do("GET", "/api/v1/items/"+f.sharedItem, f.owner.token, nil)
	if code != 200 {
		t.Fatalf("owner reads the item: %d %v", code, resp)
	}
	item := resp["item"].(map[string]any)
	if item["project_id"] != nil || item["version"].(float64) != f.itemVersion+1 {
		t.Fatalf("item should be Unassigned with version %v, got %v", f.itemVersion+1, item)
	}
	if atts := item["attachments"].([]any); len(atts) != 1 || atts[0].(map[string]any)["file_id"] != "file_apple_frame" {
		t.Fatalf("item lost its attachments: %v", item["attachments"])
	}
	if code, resp := e.do("GET", "/api/v1/items/"+f.sharedItem+"/shares", f.owner.token, nil); code != 200 || len(resp["shares"].([]any)) != 1 {
		t.Fatalf("item's direct share should stay, got %d %v", code, resp)
	}
	if code, _ := e.do("GET", "/api/v1/items/"+f.sharedItem, f.cara.token, nil); code != 200 {
		t.Fatalf("cara still reads the item shared with her, got %d", code)
	}
	if code, resp := e.do("GET", "/api/v1/items/"+f.bobItem, f.bob.token, nil); code != 200 || resp["item"].(map[string]any)["project_id"] != nil {
		t.Fatalf("bob's item should be in his Unassigned, got %d %v", code, resp)
	}
	if code, _ := e.do("GET", "/api/v1/items/"+f.bobItem, f.owner.token, nil); code == 200 {
		t.Fatalf("the project owner no longer reads bob's item once it left the project")
	}

	// Nothing of the project is left in its tables; the switches are off.
	for table, n := range f.projectRows(t) {
		if n != 0 {
			t.Fatalf("%s still has %d rows for the deleted project", table, n)
		}
	}
	var daily, overview bool
	var deletedAt *time.Time
	if err := e.app.Pool.QueryRow(context.Background(),
		`SELECT daily_report_enabled, overview_enabled, deleted_at FROM projects WHERE id = $1`, f.pid,
	).Scan(&daily, &overview, &deletedAt); err != nil {
		t.Fatal(err)
	}
	if daily || overview || deletedAt == nil {
		t.Fatalf("want both switches off and the project soft-deleted, got daily=%v overview=%v deleted_at=%v", daily, overview, deletedAt)
	}
	var otherRows int
	_ = e.app.Pool.QueryRow(context.Background(), `
		SELECT (SELECT count(*) FROM daily_reports WHERE project_id = $1)
		     + (SELECT count(*) FROM mental_model_states WHERE project_id = $1)
		     + (SELECT count(*) FROM vocab_term_sources WHERE project_id = $1)`, f.other).Scan(&otherRows)
	if otherRows != 3 {
		t.Fatalf("another project's report, overview state and vocabulary source must stay, got %d rows", otherRows)
	}

	// After commit: the overview is cleared, the bank deleted, the shared item
	// re-synced to shared_items.
	if err := e.app.Memory.FlushItemSyncs(context.Background()); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if clears := e.hs.MentalModelClears(bank); len(clears) == 0 || clears[len(clears)-1].ModelID != "overview" {
		t.Fatalf("want the overview cleared, got %v", clears)
	}
	if !slices.Contains(e.hs.BankDeletes(), bank) {
		t.Fatalf("want %s deleted, got bank deletes %v", bank, e.hs.BankDeletes())
	}
	if n := e.hs.DocCount(bank); n != 0 {
		t.Fatalf("project bank still holds %d documents", n)
	}
	if n := e.hs.DocCount(memory.ProjectBankID(f.other)); n != otherDocs {
		t.Fatalf("another project's bank changed: %d -> %d documents", otherDocs, n)
	}
	sharedDoc := "item_" + f.sharedItem
	if !e.hs.HasDoc(memory.SharedItemsBankID, sharedDoc) || !slices.Contains(e.hs.DocTags(memory.SharedItemsBankID, sharedDoc), "item:"+f.sharedItem) {
		t.Fatalf("the directly shared item should be in shared_items, tags %v", e.hs.DocTags(memory.SharedItemsBankID, sharedDoc))
	}
	if tags := e.hs.DocTags(memory.UserBankID(uuid.MustParse(f.owner.id)), sharedDoc); !slices.Contains(tags, "project:unassigned") {
		t.Fatalf("the owner's personal copy should say Unassigned, tags %v", tags)
	}
	if e.hs.HasDoc(memory.SharedItemsBankID, "item_"+f.bobItem) {
		t.Fatalf("an item without direct shares must not go to shared_items")
	}

	// Recall: cara still finds the item shared with her; bob, who only had the project, doesn't.
	mem := &memEnv{visEnv: e.visEnv, hs: e.hs}
	if found, ok := mem.recall(mem.mcpToken(f.cara), map[string]any{"scope": "all"}, "Apple"); !ok || !sameWords(found, "Apple") {
		t.Fatalf("cara should still recall the item shared with her, got %v ok=%v", found, ok)
	}
	if found, ok := mem.recall(mem.mcpToken(f.bob), map[string]any{"scope": "all"}, "Apple", "Dune"); !ok || len(found) != 0 {
		t.Fatalf("bob must not recall the deleted project's content, got %v ok=%v", found, ok)
	}

	// A later round leaves the purged project alone.
	deletes := len(e.hs.BankDeletes())
	e.tick(time.Now())
	if n := len(e.hs.BankDeletes()); n != deletes {
		t.Fatalf("a purged project must not be purged again, bank deletes %d -> %d", deletes, n)
	}
}

// TestDeletingAProjectFallsBackToDeletingDocuments: a Hindsight that can't
// delete banks gets the project's documents deleted one by one.
func TestDeletingAProjectFallsBackToDeletingDocuments(t *testing.T) {
	f := newDeleteProjectFixture(t)
	e := f.e
	bank := memory.ProjectBankID(f.pid)
	e.hs.SetBankDeleteUnsupported(true)
	docs := e.hs.DocCount(bank)

	if code, resp := f.deleteAs(f.owner); code != 200 {
		t.Fatalf("owner deletes the project: %d %v", code, resp)
	}
	if err := e.app.Memory.FlushItemSyncs(context.Background()); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if n := e.hs.DocCount(bank); n != 0 {
		t.Fatalf("want every document deleted from %s, %d of %d left", bank, n, docs)
	}
	perDoc := 0
	for _, call := range e.hs.DeletedDocs() {
		if strings.HasPrefix(call, bank+"/") {
			perDoc++
		}
	}
	if perDoc < docs {
		t.Fatalf("want %d per-document deletes in %s, got %d", docs, bank, perDoc)
	}
	if clears := e.hs.MentalModelClears(bank); len(clears) == 0 {
		t.Fatalf("the overview must be cleared when the bank stays")
	}
}

// TestDeletingAProjectWhileMemoryIsDownCleansUpLater: the delete itself never
// waits on Hindsight; the bank is deleted by the next round once it is back.
func TestDeletingAProjectWhileMemoryIsDownCleansUpLater(t *testing.T) {
	f := newDeleteProjectFixture(t)
	e := f.e
	bank := memory.ProjectBankID(f.pid)

	e.hs.SetDown(true)
	if code, resp := f.deleteAs(f.owner); code != 200 {
		t.Fatalf("delete with Hindsight down: %d %v", code, resp)
	}
	_ = e.app.Memory.FlushItemSyncs(context.Background())
	for table, n := range f.projectRows(t) {
		if n != 0 {
			t.Fatalf("%s still has %d rows for the deleted project", table, n)
		}
	}
	if e.hs.DocCount(bank) == 0 {
		t.Fatalf("fixture: the bank should still be there while Hindsight is down")
	}

	e.hs.SetDown(false)
	_ = e.app.Scheduler.Tick(context.Background(), time.Now())
	if n := e.hs.DocCount(bank); n != 0 || !slices.Contains(e.hs.BankDeletes(), bank) {
		t.Fatalf("the next round should delete %s, %d documents left, bank deletes %v", bank, n, e.hs.BankDeletes())
	}
}
