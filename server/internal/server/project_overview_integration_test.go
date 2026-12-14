package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/blurt/team-server/internal/memory"
)

func (e *reportEnv) setOverview(owner visMember, projectID string, on bool) {
	e.t.Helper()
	code, resp := e.do("PATCH", "/api/v1/projects/"+projectID, owner.token, map[string]any{"overview_enabled": on})
	if code != 200 {
		e.t.Fatalf("turn overview %v on %s failed: %d %v", on, projectID, code, resp)
	}
}

func (e *reportEnv) mcpToken(m visMember) string {
	e.t.Helper()
	code, resp := e.do("POST", "/api/v1/auth/mcp-tokens", m.token, map[string]any{"name": "overview-test"})
	if code != 201 {
		e.t.Fatalf("create mcp token failed: %d %v", code, resp)
	}
	return resp["token"].(string)
}

func (e *reportEnv) callOverviewMCP(mcpTok, tool string, args map[string]any) (map[string]any, bool) {
	e.t.Helper()
	code, resp := e.do("POST", "/mcp", mcpTok, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      tool,
			"arguments": args,
		},
	})
	if code != http.StatusOK {
		e.t.Fatalf("mcp %s HTTP %d: %v", tool, code, resp)
	}
	result := resp["result"].(map[string]any)
	isErr, _ := result["isError"].(bool)
	txt := result["content"].([]any)[0].(map[string]any)["text"].(string)
	var parsed map[string]any
	if err := json.Unmarshal([]byte(txt), &parsed); err != nil {
		e.t.Fatalf("decode mcp %s text %q: %v", tool, txt, err)
	}
	return parsed, isErr
}

// TestProjectOverviewSwitchCreatesMentalModelAndEnforcesACL verifies:
// - overview_enabled defaults to false and only the project owner can toggle it
// - turning it on creates the "overview" mental model in project_{pid} (delta mode, refresh_after_consolidation=false)
// - GET /api/v1/reports/overview and MCP get_project_overview are read-only, respect ACL (no admin bypass),
//   return 409 overview_off when off, and omit project_id to return every readable enabled project.
func TestProjectOverviewSwitchCreatesMentalModelAndEnforcesACL(t *testing.T) {
	e := newReportEnv(t)
	owner := e.login("owner@company.com", "Owner")
	bob := e.login("bob@company.com", "Bob")
	admin := e.login("admin@company.com", "Admin")

	privID := e.createProject(owner, map[string]any{"name": "Solo", "visibility": "private"})["id"].(string)
	pubID := e.createProject(owner, map[string]any{"name": "Open", "visibility": "public"})["id"].(string)
	invID := e.createProject(owner, map[string]any{"name": "Invite", "visibility": "invite_only"})["id"].(string)
	e.invite(owner, invID, bob, "write")

	if on := e.listedProject(owner, privID)["overview_enabled"]; on != false {
		t.Fatalf("overview_enabled should start off, got %v", on)
	}

	// Non-owners (including public writer, invitee writer, and admin) cannot toggle overview_enabled.
	for _, tc := range []struct {
		who visMember
		pid string
	}{
		{bob, pubID},
		{bob, invID},
		{admin, pubID},
		{admin, privID},
	} {
		if code, resp := e.do("PATCH", "/api/v1/projects/"+tc.pid, tc.who.token, map[string]any{"overview_enabled": true}); code != 403 {
			t.Fatalf("expected 403 toggling overview on %s, got %d %v", tc.pid, code, resp)
		}
	}

	// Turning overview on creates the mental model in project_{pid} with delta + refresh_after_consolidation=false.
	e.setOverview(owner, privID, true)
	e.setOverview(owner, pubID, true)

	creates := e.hs.MentalModelCreates(memory.ProjectBankID(privID))
	if len(creates) != 1 {
		t.Fatalf("expected 1 mental model create for %s, got %+v", privID, creates)
	}
	req := creates[0].Req
	if req.ID != "overview" {
		t.Fatalf("expected mental model id=overview, got %q", req.ID)
	}
	if req.Trigger.Mode != "delta" || req.Trigger.RefreshAfterConsolidation {
		t.Fatalf("expected delta mode with refresh_after_consolidation=false, got %+v", req.Trigger)
	}
	if len(req.Tags) != 1 || req.Tags[0] != "project:"+privID {
		t.Fatalf("expected tags=[project:%s], got %v", privID, req.Tags)
	}

	// Querying a project with overview off returns 409 overview_off.
	if code, resp := e.do("GET", "/api/v1/reports/overview?project_id="+invID, owner.token, nil); code != 409 || resp["code"] != "overview_off" {
		t.Fatalf("expected 409 overview_off, got %d %v", code, resp)
	}
	// Querying an unreadable private project (even as admin!) returns 403.
	if code, resp := e.do("GET", "/api/v1/reports/overview?project_id="+privID, admin.token, nil); code != 403 {
		t.Fatalf("admin should not read another member's private overview on member API, got %d %v", code, resp)
	}

	// Omitting project_id returns all readable overview-enabled projects:
	// owner sees privID + pubID; bob and admin only see pubID.
	code, resp := e.do("GET", "/api/v1/reports/overview", owner.token, nil)
	if code != 200 {
		t.Fatalf("owner GET overview failed: %d %v", code, resp)
	}
	ownerProjs := resp["overview"].(map[string]any)["projects"].([]any)
	if len(ownerProjs) != 2 {
		t.Fatalf("expected owner to see 2 overview projects, got %v", ownerProjs)
	}

	adminMCP := e.mcpToken(admin)
	mcpRes, isErr := e.callOverviewMCP(adminMCP, "get_project_overview", map[string]any{})
	if isErr {
		t.Fatalf("MCP get_project_overview failed: %v", mcpRes)
	}
	adminProjs := mcpRes["projects"].([]any)
	if len(adminProjs) != 1 || adminProjs[0].(map[string]any)["project_id"] != pubID {
		t.Fatalf("admin MCP should see only public overview %s, got %v", pubID, adminProjs)
	}

	// Admin MCP requesting private project fails with error.
	if _, isErr := e.callOverviewMCP(adminMCP, "get_project_overview", map[string]any{"project_id": privID}); !isErr {
		t.Fatalf("expected admin MCP get_project_overview(privID) to fail")
	}

	// Reading never triggered any refresh or clear.
	if got := e.hs.MentalModelRefreshes(""); len(got) != 0 {
		t.Fatalf("read-only queries must not trigger refresh, got %+v", got)
	}
	if got := e.hs.MentalModelClears(""); len(got) != 0 {
		t.Fatalf("read-only queries must not trigger clear, got %+v", got)
	}
}

// TestProjectOverviewScheduledLifecycle covers the core daily overview state machine:
//   - runs in scheduler.Tick after 02:00 report finalization (never before 02:00)
//   - first refresh with content is full
//   - unchanged next day and unchanged 8 days later are STILL skipped
//   - new content within 7 days triggers delta (preserving last_full_rebuild_at)
//   - new content 7+ days after last_full_rebuild_at triggers full
//   - moving content out marks needs_full_rebuild -> next round triggers full
//   - when only a project note remains after deleting/moving other content -> full (NOT clear!)
//   - when the last note is deleted (all 4 kinds empty) -> clear; next day still empty -> skipped
func TestProjectOverviewScheduledLifecycle(t *testing.T) {
	e := newReportEnv(t)
	ctx := context.Background()
	loc := e.app.Reports.Location()
	owner := e.login("owner@company.com", "Owner")
	ownerMCP := e.mcpToken(owner)

	pid := e.createProject(owner, map[string]any{"name": "Checkout", "visibility": "public"})["id"].(string)
	bank := memory.ProjectBankID(pid)
	e.setDailyReport(owner, pid, true)
	e.setOverview(owner, pid, true)

	// Day 1 (2026-06-01 10:00): add a dictation + an item.
	day1_1000 := time.Date(2026, 6, 1, 10, 0, 0, 0, loc)
	e.finalize(owner, "take-ov-1", "修复了 [PROJ-1] 结算页税率精度问题", pid, day1_1000)
	if err := e.app.Memory.ProcessPendingEpisodes(ctx, true); err != nil {
		t.Fatalf("ProcessPendingEpisodes failed: %v", err)
	}
	code, itemResp := e.do("POST", "/api/v1/items", owner.token, map[string]any{
		"project_id":     pid,
		"project_shared": true,
		"title":          "支持支付宝分期",
		"kind":           "task",
	})
	if code != 201 {
		t.Fatalf("create item failed: %d %v", code, itemResp)
	}
	itemID := itemResp["item"].(map[string]any)["id"].(string)
	if err := e.app.Memory.SyncItem(ctx, itemID); err != nil {
		t.Fatalf("SyncItem failed: %v", err)
	}

	// Before finalize hour (2026-06-02 01:30): overview must NOT refresh yet.
	day2_0130 := time.Date(2026, 6, 2, 1, 30, 0, 0, loc)
	if err := e.app.Scheduler.Tick(ctx, day2_0130); err != nil {
		t.Fatalf("Tick 01:30 failed: %v", err)
	}
	if got := e.hs.MentalModelRefreshes(bank); len(got) != 0 {
		t.Fatalf("overview should not refresh before 02:00, got %+v", got)
	}

	// Day 2 02:00: finalizes Day 1 report, then runs initial FULL overview refresh.
	day2_0200 := time.Date(2026, 6, 2, 2, 0, 0, 0, loc)
	if err := e.app.Scheduler.Tick(ctx, day2_0200); err != nil {
		t.Fatalf("Tick day2 02:00 failed: %v", err)
	}
	refreshes := e.hs.MentalModelRefreshes(bank)
	if len(refreshes) != 1 || refreshes[0].Mode != "full" {
		t.Fatalf("expected 1 full refresh on first run, got %+v", refreshes)
	}
	// Finalized Day 1 report was written to the project bank before overview ran.
	if !e.hs.HasDoc(bank, "daily_report:2026-06-01") {
		t.Fatalf("expected daily_report:2026-06-01 in project bank before overview")
	}

	// Check GET /api/v1/reports/overview reflects content, mode, and timestamp.
	code, ovResp := e.do("GET", "/api/v1/reports/overview?project_id="+pid, owner.token, nil)
	if code != 200 {
		t.Fatalf("GET overview failed: %d %v", code, ovResp)
	}
	ov0 := ovResp["overview"].(map[string]any)["projects"].([]any)[0].(map[string]any)
	if ov0["last_refresh_mode"] != "full" || !strings.Contains(ov0["content"].(string), "Overview (full)") {
		t.Fatalf("unexpected overview payload: %v", ov0)
	}

	// Day 10 02:00 (8 days later, > 7 days) with NO changes: MUST BE SKIPPED!
	day10_0200 := time.Date(2026, 6, 10, 2, 0, 0, 0, loc)
	if err := e.app.Scheduler.Tick(ctx, day10_0200); err != nil {
		t.Fatalf("Tick day10 failed: %v", err)
	}
	if got := e.hs.MentalModelRefreshes(bank); len(got) != 1 {
		t.Fatalf("unchanged project must skip even after 7+ days, got %+v", got)
	}

	// Day 10: save a project note via MCP -> new content after >= 7 days -> FULL rebuild on Day 11 02:00!
	noteRes, isErr := e.callOverviewMCP(ownerMCP, "save_memory_note", map[string]any{
		"scope":      "project",
		"project_id": pid,
		"title":      "支付网关架构决策",
		"content":    "决定统一通过网关层做幂等重试。",
	})
	if isErr {
		t.Fatalf("save_memory_note failed: %v", noteRes)
	}
	noteID := noteRes["note_id"].(string)

	day11_0200 := time.Date(2026, 6, 11, 2, 0, 0, 0, loc)
	if err := e.app.Scheduler.Tick(ctx, day11_0200); err != nil {
		t.Fatalf("Tick day11 failed: %v", err)
	}
	refreshes = e.hs.MentalModelRefreshes(bank)
	if len(refreshes) != 2 || refreshes[1].Mode != "full" {
		t.Fatalf("expected 7+ day change to trigger full rebuild, got %+v", refreshes)
	}

	// Day 11 (within 7 days of Day 11 full rebuild): update the item -> DELTA refresh on Day 12 02:00!
	if code, resp := e.do("PATCH", "/api/v1/items/"+itemID, owner.token, map[string]any{"state": "in_progress"}); code != 200 {
		t.Fatalf("update item failed: %d %v", code, resp)
	}
	day12_0200 := time.Date(2026, 6, 12, 2, 0, 0, 0, loc)
	if err := e.app.Scheduler.Tick(ctx, day12_0200); err != nil {
		t.Fatalf("Tick day12 failed: %v", err)
	}
	refreshes = e.hs.MentalModelRefreshes(bank)
	if len(refreshes) != 3 || refreshes[2].Mode != "delta" {
		t.Fatalf("expected change within 7 days to trigger delta refresh, got %+v", refreshes)
	}

	// Now remove dictation (move to Unassigned) AND delete the item -> only the project note remains!
	// Because Day 1's dictation moved out and item was deleted, Day 1's report also becomes empty and is removed.
	// Only 1 project note remains -> MUST trigger FULL rebuild (NOT clear!).
	if code, resp := e.do("PATCH", "/api/v1/assets/voice/take-ov-1", owner.token, map[string]any{"project_id": nil}); code != 200 {
		t.Fatalf("move dictation to unassigned failed: %d %v", code, resp)
	}
	if code, resp := e.do("DELETE", "/api/v1/items/"+itemID, owner.token, nil); code != 200 {
		t.Fatalf("delete item failed: %d %v", code, resp)
	}
	// Delete any remaining daily reports if item updated_at landed on wall-clock date outside day12.
	// First run day13 02:00 tick so events are consumed, reports regenerated/removed, and overview runs.
	day13_0200 := time.Date(2026, 6, 13, 2, 0, 0, 0, loc)
	if err := e.app.Scheduler.Tick(ctx, day13_0200); err != nil {
		t.Fatalf("Tick day13 failed: %v", err)
	}
	refreshes = e.hs.MentalModelRefreshes(bank)
	if len(refreshes) != 4 || refreshes[3].Mode != "full" {
		t.Fatalf("moving dictation out & deleting item with only note left must trigger full rebuild, got %+v", refreshes)
	}
	if clears := e.hs.MentalModelClears(bank); len(clears) != 0 {
		t.Fatalf("must NOT clear while a project note still exists, got %+v", clears)
	}
	if e.hs.HasDoc(bank, "daily_report:2026-06-01") {
		t.Fatalf("expected Day 1 daily report to be removed once its dictation left")
	}

	// Verify needs_full_rebuild was cleared in DB after full rebuild succeeded.
	code, ovResp = e.do("GET", "/api/v1/reports/overview?project_id="+pid, owner.token, nil)
	if code != 200 {
		t.Fatalf("GET overview failed: %d %v", code, ovResp)
	}
	ovAfterFull := ovResp["overview"].(map[string]any)["projects"].([]any)[0].(map[string]any)
	if needs, _ := ovAfterFull["needs_full_rebuild"].(bool); needs {
		t.Fatalf("expected needs_full_rebuild=false after full rebuild, got %v", ovAfterFull)
	}

	// Now delete the last remaining project note -> all 4 content kinds are empty -> CLEAR on Day 14 02:00!
	if code, resp := e.do("DELETE", "/api/v1/projects/"+pid+"/notes/"+noteID, owner.token, nil); code != 200 {
		t.Fatalf("delete note failed: %d %v", code, resp)
	}
	day14_0200 := time.Date(2026, 6, 14, 2, 0, 0, 0, loc)
	if err := e.app.Scheduler.Tick(ctx, day14_0200); err != nil {
		t.Fatalf("Tick day14 failed: %v", err)
	}
	if clears := e.hs.MentalModelClears(bank); len(clears) != 1 || clears[0].ModelID != "overview" {
		t.Fatalf("expected 1 clear when all 4 content kinds are empty, got %+v", clears)
	}
	if got := e.hs.MentalModelRefreshes(bank); len(got) != 4 {
		t.Fatalf("clear must not also call refresh, got %+v", got)
	}
	code, ovResp = e.do("GET", "/api/v1/reports/overview?project_id="+pid, owner.token, nil)
	if code != 200 {
		t.Fatalf("GET overview after clear failed: %d %v", code, ovResp)
	}
	ovCleared := ovResp["overview"].(map[string]any)["projects"].([]any)[0].(map[string]any)
	if ovCleared["last_refresh_mode"] != "clear" || ovCleared["content"] != "" {
		t.Fatalf("expected cleared overview state, got %v", ovCleared)
	}

	// Day 15 02:00: still empty and unchanged -> MUST skip (no duplicate clear)!
	day15_0200 := time.Date(2026, 6, 15, 2, 0, 0, 0, loc)
	if err := e.app.Scheduler.Tick(ctx, day15_0200); err != nil {
		t.Fatalf("Tick day15 failed: %v", err)
	}
	if clears := e.hs.MentalModelClears(bank); len(clears) != 1 {
		t.Fatalf("still-empty unchanged project must skip on next day, got %+v", clears)
	}
}

// TestProjectOverviewManualRefreshOwnerOnlyAndConsumesEvents verifies:
// - non-owners (public writer, admin non-owner) get 403
// - owner manual refresh consumes pending events first and runs even when unchanged
func TestProjectOverviewManualRefreshOwnerOnlyAndConsumesEvents(t *testing.T) {
	e := newReportEnv(t)
	owner := e.login("owner@company.com", "Owner")
	bob := e.login("bob@company.com", "Bob")
	admin := e.login("admin@company.com", "Admin")

	pid := e.createProject(owner, map[string]any{"name": "Billing", "visibility": "public"})["id"].(string)
	bank := memory.ProjectBankID(pid)
	e.setOverview(owner, pid, true)

	// Non-owners cannot manually refresh.
	for _, who := range []visMember{bob, admin} {
		if code, resp := e.do("POST", "/api/v1/reports/overview/refresh", who.token, map[string]any{"project_id": pid}); code != 403 {
			t.Fatalf("expected 403 for non-owner refresh, got %d %v", code, resp)
		}
	}

	// Add two items so there is content.
	code, r1 := e.do("POST", "/api/v1/items", owner.token, map[string]any{"project_id": pid, "project_shared": true, "title": "对账脚本", "kind": "task"})
	if code != 201 {
		t.Fatalf("create item 1 failed: %d %v", code, r1)
	}
	code, r2 := e.do("POST", "/api/v1/items", owner.token, map[string]any{"project_id": pid, "project_shared": true, "title": "退款接口", "kind": "task"})
	if code != 201 {
		t.Fatalf("create item 2 failed: %d %v", code, r2)
	}
	item2ID := r2["item"].(map[string]any)["id"].(string)

	// First manual refresh -> full.
	code, resp := e.do("POST", "/api/v1/reports/overview/refresh", owner.token, map[string]any{"project_id": pid})
	if code != 200 {
		t.Fatalf("owner manual refresh 1 failed: %d %v", code, resp)
	}
	if got := e.hs.MentalModelRefreshes(bank); len(got) != 1 || got[0].Mode != "full" {
		t.Fatalf("expected 1st manual refresh full, got %+v", got)
	}

	// Second manual refresh with NO changes -> NOT skipped; runs delta!
	code, resp = e.do("POST", "/api/v1/reports/overview/refresh", owner.token, map[string]any{"project_id": pid})
	if code != 200 {
		t.Fatalf("owner manual refresh 2 failed: %d %v", code, resp)
	}
	if got := e.hs.MentalModelRefreshes(bank); len(got) != 2 || got[1].Mode != "delta" {
		t.Fatalf("expected 2nd manual refresh (unchanged) to run delta, got %+v", got)
	}

	// Delete item 2 (records delete event with requires_overview_rebuild=true), then manual refresh immediately
	// -> MUST consume the pending event first and therefore run FULL rebuild (not delta)!
	if code, resp := e.do("DELETE", "/api/v1/items/"+item2ID, owner.token, nil); code != 200 {
		t.Fatalf("delete item 2 failed: %d %v", code, resp)
	}
	code, resp = e.do("POST", "/api/v1/reports/overview/refresh", owner.token, map[string]any{"project_id": pid})
	if code != 200 {
		t.Fatalf("owner manual refresh 3 failed: %d %v", code, resp)
	}
	if got := e.hs.MentalModelRefreshes(bank); len(got) != 3 || got[2].Mode != "full" {
		t.Fatalf("manual refresh after delete event must consume event and run full, got %+v", got)
	}
}

// TestProjectOverviewDegradedWhenHindsightDisabledOrUnreachable verifies:
// - When Hindsight is not configured: daily reports still work, overview HTTP & MCP return degraded: true.
// - When Hindsight is unreachable (503): overview HTTP & MCP return degraded: true; scheduled Tick returns error and retries on recovery.
func TestProjectOverviewDegradedWhenHindsightDisabledOrUnreachable(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		e := newReportEnvWith(t, false)
		ctx := context.Background()
		loc := e.app.Reports.Location()
		owner := e.login("owner@company.com", "Owner")
		ownerMCP := e.mcpToken(owner)

		pid := e.createProject(owner, map[string]any{"name": "NoHS", "visibility": "public"})["id"].(string)
		e.setDailyReport(owner, pid, true)
		e.setOverview(owner, pid, true)

		if code, resp := e.do("POST", "/api/v1/items", owner.token, map[string]any{"project_id": pid, "project_shared": true, "title": "无记忆引擎日报照常", "kind": "task"}); code != 201 {
			t.Fatalf("create item failed: %d %v", code, resp)
		}
		now := time.Now().In(loc)
		if err := e.app.Scheduler.Tick(ctx, now); err != nil {
			t.Fatalf("Tick with Hindsight disabled should not fail: %v", err)
		}
		// Daily report works normally.
		today := e.app.Reports.DateOf(now)
		code, rResp := e.do("GET", "/api/v1/reports/daily?date="+today+"&project_id="+pid, owner.token, nil)
		if code != 200 || len(rResp["report"].(map[string]any)["projects"].([]any)) != 1 {
			t.Fatalf("daily report should work without Hindsight: %d %v", code, rResp)
		}
		// Overview HTTP & MCP return degraded: true.
		code, ovResp := e.do("GET", "/api/v1/reports/overview?project_id="+pid, owner.token, nil)
		if code != 200 {
			t.Fatalf("GET overview degraded failed: %d %v", code, ovResp)
		}
		ov := ovResp["overview"].(map[string]any)
		if ov["degraded"] != true || ov["degraded_reason"] != "disabled" || ov["notice"] == "" {
			t.Fatalf("expected degraded disabled overview, got %v", ov)
		}
		code, refResp := e.do("POST", "/api/v1/reports/overview/refresh", owner.token, map[string]any{"project_id": pid})
		if code != 200 || refResp["overview"].(map[string]any)["degraded"] != true {
			t.Fatalf("expected degraded on manual refresh when disabled, got %d %v", code, refResp)
		}
		mcpRes, isErr := e.callOverviewMCP(ownerMCP, "get_project_overview", map[string]any{"project_id": pid})
		if isErr || mcpRes["degraded"] != true {
			t.Fatalf("expected degraded MCP overview, got isErr=%v %v", isErr, mcpRes)
		}
	})

	t.Run("unreachable_and_recovery", func(t *testing.T) {
		e := newReportEnv(t)
		ctx := context.Background()
		loc := e.app.Reports.Location()
		owner := e.login("owner@company.com", "Owner")

		pid := e.createProject(owner, map[string]any{"name": "FlakyHS", "visibility": "public"})["id"].(string)
		bank := memory.ProjectBankID(pid)
		e.setOverview(owner, pid, true)
		if code, resp := e.do("POST", "/api/v1/items", owner.token, map[string]any{"project_id": pid, "project_shared": true, "title": "恢复重试验证", "kind": "task"}); code != 201 {
			t.Fatalf("create item failed: %d %v", code, resp)
		}

		e.hs.SetDown(true)
		code, ovResp := e.do("GET", "/api/v1/reports/overview?project_id="+pid, owner.token, nil)
		if code != 200 || ovResp["overview"].(map[string]any)["degraded"] != true || ovResp["overview"].(map[string]any)["degraded_reason"] != "unreachable" {
			t.Fatalf("expected degraded unreachable on GET, got %d %v", code, ovResp)
		}
		day2_0200 := time.Date(2026, 6, 2, 2, 0, 0, 0, loc)
		if err := e.app.Scheduler.Tick(ctx, day2_0200); err == nil {
			t.Fatalf("expected Tick to return error while Hindsight is down")
		}

		// Hindsight recovers -> next round on same day retries and succeeds!
		e.hs.SetDown(false)
		day2_0230 := time.Date(2026, 6, 2, 2, 30, 0, 0, loc)
		if err := e.app.Scheduler.Tick(ctx, day2_0230); err != nil {
			t.Fatalf("expected recovery Tick to succeed, got %v", err)
		}
		if got := e.hs.MentalModelRefreshes(bank); len(got) != 1 || got[0].Mode != "full" {
			t.Fatalf("expected 1 full refresh after recovery, got %+v", got)
		}
	})
}

// TestFinalizedDailyReportRetriesMemoryWriteAfterHindsightOutage verifies the #11
// carried-over bug fix: if FinalizeReports marks a report finalized in Postgres
// while Hindsight is down, a later round retries writing daily_report:<date> to
// project_<pid> without calling the LLM again, and subsequent rounds skip.
func TestFinalizedDailyReportRetriesMemoryWriteAfterHindsightOutage(t *testing.T) {
	e := newReportEnv(t)
	ctx := context.Background()
	loc := e.app.Reports.Location()
	owner := e.login("owner@company.com", "Owner")

	pid := e.createProject(owner, map[string]any{"name": "RetryReport", "visibility": "public"})["id"].(string)
	bank := memory.ProjectBankID(pid)
	e.setDailyReport(owner, pid, true)

	day1_1000 := time.Date(2026, 6, 1, 10, 0, 0, 0, loc)
	e.finalize(owner, "take-retry-1", "完成了 [PROJ-2] 支付回调幂等校验", pid, day1_1000)
	if err := e.app.Memory.ProcessPendingEpisodes(ctx, true); err != nil {
		t.Fatalf("ProcessPendingEpisodes failed: %v", err)
	}

	// Intraday update on Day 1 generates the report once (1 LLM call).
	day1_1100 := time.Date(2026, 6, 1, 11, 0, 0, 0, loc)
	if err := e.app.Scheduler.Tick(ctx, day1_1100); err != nil {
		t.Fatalf("Day 1 Tick failed: %v", err)
	}
	if got := e.calls("RetryReport"); got != 1 {
		t.Fatalf("expected 1 report LLM call, got %d", got)
	}

	// Hindsight goes down right before 02:00 finalize!
	e.hs.SetDown(true)
	day2_0200 := time.Date(2026, 6, 2, 2, 0, 0, 0, loc)
	if err := e.app.Scheduler.Tick(ctx, day2_0200); err == nil {
		t.Fatalf("expected finalize Tick to report error while Hindsight is down")
	}
	if e.hs.HasDoc(bank, "daily_report:2026-06-01") {
		t.Fatalf("doc should not exist in Hindsight while down")
	}

	// Hindsight comes back up -> next round retries writing daily_report:2026-06-01
	// WITHOUT calling the LLM again!
	e.hs.SetDown(false)
	day2_0230 := time.Date(2026, 6, 2, 2, 30, 0, 0, loc)
	if err := e.app.Scheduler.Tick(ctx, day2_0230); err != nil {
		t.Fatalf("recovery finalize Tick failed: %v", err)
	}
	if !e.hs.HasDoc(bank, "daily_report:2026-06-01") {
		t.Fatalf("expected finalized daily_report:2026-06-01 to be retried and written to Hindsight")
	}
	if got := e.calls("RetryReport"); got != 1 {
		t.Fatalf("retry should not call LLM again, got %d calls", got)
	}
}

// TestProjectOverviewSyncsDriftedSpecAndHidesInsufficientSentinel verifies:
//   - an existing Hindsight mental model with an outdated source_query is patched via
//     PATCH /mental-models/overview and rebuilt in full mode even when source_watermark
//     has not changed, then subsequent unchanged rounds skip normally;
//   - when Hindsight writes the [[NO_OVERVIEW]] sentinel for a sparse project,
//     GET /api/v1/reports/overview and MCP get_project_overview expose content="" (never
//     leaking the sentinel), and the next refresh when new content arrives forces a full
//     rebuild rather than running delta ops against the sentinel.
func TestProjectOverviewSyncsDriftedSpecAndHidesInsufficientSentinel(t *testing.T) {
	e := newReportEnv(t)
	ctx := context.Background()
	loc := e.app.Reports.Location()
	owner := e.login("owner@company.com", "Owner")
	ownerMCP := e.mcpToken(owner)

	pid := e.createProject(owner, map[string]any{"name": "Alpha", "visibility": "public"})["id"].(string)
	bank := memory.ProjectBankID(pid)
	e.setOverview(owner, pid, true)

	if code, resp := e.do("POST", "/api/v1/items", owner.token, map[string]any{
		"project_id":     pid,
		"project_shared": true,
		"title":          "核心架构升级",
		"kind":           "task",
	}); code != 201 {
		t.Fatalf("create item failed: %d %v", code, resp)
	}

	// Day 1 02:00: initial full refresh succeeds with normal content.
	day1_0200 := time.Date(2026, 6, 2, 2, 0, 0, 0, loc)
	if err := e.app.Scheduler.Tick(ctx, day1_0200); err != nil {
		t.Fatalf("Day 1 Tick failed: %v", err)
	}
	if got := e.hs.MentalModelRefreshes(bank); len(got) != 1 || got[0].Mode != "full" {
		t.Fatalf("expected 1 full refresh on Day 1, got %+v", got)
	}

	// Simulate an existing production project whose Hindsight mental model still holds an old source_query.
	e.hs.SetMentalModelSourceQuery(bank, "overview", "legacy chronological prompt")

	// Day 2 02:00: even though source_watermark did NOT change, spec drift triggers PATCH + full rebuild.
	day2_0200 := time.Date(2026, 6, 3, 2, 0, 0, 0, loc)
	if err := e.app.Scheduler.Tick(ctx, day2_0200); err != nil {
		t.Fatalf("Day 2 Tick failed: %v", err)
	}
	if updates := e.hs.MentalModelUpdates(bank); len(updates) != 1 {
		t.Fatalf("expected 1 PATCH update for drifted spec, got %+v", updates)
	}
	if got := e.hs.MentalModelRefreshes(bank); len(got) != 2 || got[1].Mode != "full" {
		t.Fatalf("spec drift must force full rebuild, got %+v", got)
	}

	// Day 3 02:00: spec now matches and watermark unchanged -> skipped!
	day3_0200 := time.Date(2026, 6, 4, 2, 0, 0, 0, loc)
	if err := e.app.Scheduler.Tick(ctx, day3_0200); err != nil {
		t.Fatalf("Day 3 Tick failed: %v", err)
	}
	if got := e.hs.MentalModelRefreshes(bank); len(got) != 2 {
		t.Fatalf("unchanged synced project should skip on Day 3, got %+v", got)
	}

	// Now simulate Hindsight returning [[NO_OVERVIEW]] on a sparse project refresh.
	e.hs.SetNextMentalModelContent(bank, "[[NO_OVERVIEW]]")
	if code, resp := e.do("POST", "/api/v1/reports/overview/refresh", owner.token, map[string]any{"project_id": pid}); code != 200 {
		t.Fatalf("manual refresh returning sentinel failed: %d %v", code, resp)
	}

	// Both HTTP GET and MCP get_project_overview must normalize [[NO_OVERVIEW]] to "".
	code, ovResp := e.do("GET", "/api/v1/reports/overview?project_id="+pid, owner.token, nil)
	if code != 200 {
		t.Fatalf("GET overview failed: %d %v", code, ovResp)
	}
	ov := ovResp["overview"].(map[string]any)["projects"].([]any)[0].(map[string]any)
	if ov["content"] != "" {
		t.Fatalf("expected sentinel hidden as empty content on HTTP, got %q", ov["content"])
	}
	mcpRes, isErr := e.callOverviewMCP(ownerMCP, "get_project_overview", map[string]any{"project_id": pid})
	if isErr {
		t.Fatalf("MCP get_project_overview failed: %v", mcpRes)
	}
	mcpOv := mcpRes["projects"].([]any)[0].(map[string]any)
	if mcpOv["content"] != "" {
		t.Fatalf("expected sentinel hidden as empty content on MCP, got %q", mcpOv["content"])
	}

	// When new content arrives next day, refresh must force FULL (never run delta on [[NO_OVERVIEW]]).
	if code, resp := e.do("POST", "/api/v1/items", owner.token, map[string]any{
		"project_id":     pid,
		"project_shared": true,
		"title":          "持续推进的新主线",
		"kind":           "task",
	}); code != 201 {
		t.Fatalf("create second item failed: %d %v", code, resp)
	}
	day4_0200 := time.Date(2026, 6, 5, 2, 0, 0, 0, loc)
	if err := e.app.Scheduler.Tick(ctx, day4_0200); err != nil {
		t.Fatalf("Day 4 Tick failed: %v", err)
	}
	refreshes := e.hs.MentalModelRefreshes(bank)
	if last := refreshes[len(refreshes)-1]; last.Mode != "full" {
		t.Fatalf("refresh after [[NO_OVERVIEW]] sentinel must force full mode, got %+v", refreshes)
	}
}
