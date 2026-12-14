package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/blurt/team-server/internal/db"
	"github.com/blurt/team-server/internal/memory"
	"github.com/blurt/team-server/internal/scheduler"
)

// TestSchedulerEventTimeoutDoesNotStarveFinalizeAndPurge verifies H1:
// when consumeProjectEvents times out on a slow project event step, later steps
// in the same Tick (FinalizeReports, PurgeDeletedProjects) still get their own
// independent timeout budgets and complete cleanly.
func TestSchedulerEventTimeoutDoesNotStarveFinalizeAndPurge(t *testing.T) {
	e := newReportEnv(t)
	ctx := context.Background()
	loc := e.app.Reports.Location()
	owner := e.login("owner@company.com", "Owner")

	slowProj := e.createProject(owner, map[string]any{"name": "SlowEvents", "visibility": "private"})["id"].(string)
	finProj := e.createProject(owner, map[string]any{"name": "ReadyFinalize", "visibility": "private"})["id"].(string)
	delProj := e.createProject(owner, map[string]any{"name": "ToPurge", "visibility": "private"})["id"].(string)

	e.setDailyReport(owner, slowProj, true)
	e.setDailyReport(owner, finProj, true)

	day0 := time.Date(2026, 5, 30, 10, 0, 0, 0, loc)
	day1 := time.Date(2026, 6, 1, 10, 0, 0, 0, loc)
	day1Str := "2026-06-01"
	e.finalize(owner, "take-slow-1", "修复 PROJ-10 缓慢事件", slowProj, day0)
	e.finalize(owner, "take-slow-2", "修复 PROJ-11 准备移走", slowProj, day0.Add(time.Minute))
	e.finalize(owner, "take-fin-1", "完成 PROJ-20 准备定稿", finProj, day1)
	e.finalize(owner, "take-del-1", "完成 PROJ-30 待删除项目", delProj, day1)
	e.processEpisodes()

	// Create Day 0 report for slowProj and Day 1 updating report for finProj.
	e.tick(time.Date(2026, 5, 30, 11, 0, 0, 0, loc))
	e.tick(time.Date(2026, 6, 1, 11, 0, 0, 0, loc))
	if st := e.day(owner, finProj, day1Str)["status"]; st != "updating" {
		t.Fatalf("setup: want finProj updating, got %v", st)
	}

	// Delete delProj while Hindsight is down so its purge waits for the scheduler.
	e.hs.SetDown(true)
	if code, resp := e.do("DELETE", "/api/v1/projects/"+delProj, owner.token, nil); code != 200 {
		t.Fatalf("delete delProj: %d %v", code, resp)
	}
	_ = e.app.Memory.FlushItemSyncs(ctx)
	e.hs.SetDown(false)
	if e.hs.DocCount(memory.ProjectBankID(delProj)) == 0 {
		t.Fatalf("setup: expected delProj bank still populated before scheduler purge")
	}

	// Record a pending event on slowProj (move take-slow-2 out).
	if code, resp := e.moveDictation(owner, "take-slow-2", nil); code != 200 {
		t.Fatalf("move take-slow-2 out: %d %v", code, resp)
	}

	// Give the event step a tight timeout and stall slowProj's LLM call until its context expires.
	e.app.Scheduler.SetStepTimeouts(scheduler.StepTimeouts{
		Events:   80 * time.Millisecond,
		Update:   5 * time.Second,
		Finalize: 5 * time.Second,
		Overview: 5 * time.Second,
		Vocab:    5 * time.Second,
		Purge:    5 * time.Second,
	})
	e.mu.Lock()
	e.reportHook = func(rctx context.Context, project, date string) (int, string, bool) {
		if project == "SlowEvents" {
			<-rctx.Done()
			return http.StatusGatewayTimeout, "timeout", true
		}
		return 0, "", false
	}
	e.mu.Unlock()

	// Run Day 2 02:00 Tick: event step times out, yet FinalizeReports and PurgeDeletedProjects succeed!
	day2_0200 := time.Date(2026, 6, 2, 2, 0, 0, 0, loc)
	err := e.app.Scheduler.Tick(ctx, day2_0200)
	if err == nil {
		t.Fatalf("expected Tick to report event-step timeout error")
	}

	// finProj MUST be finalized and written to Hindsight in the same round.
	if st := e.day(owner, finProj, day1Str)["status"]; st != "finalized" {
		t.Fatalf("event timeout starved FinalizeReports: finProj status = %v, want finalized", st)
	}
	if !e.hs.HasDoc(memory.ProjectBankID(finProj), "daily_report:"+day1Str) {
		t.Fatalf("finProj finalized report missing from Hindsight after event-step timeout")
	}

	// delProj MUST be purged in the same round.
	if n := e.hs.DocCount(memory.ProjectBankID(delProj)); n != 0 || !slices.Contains(e.hs.BankDeletes(), memory.ProjectBankID(delProj)) {
		t.Fatalf("event timeout starved PurgeDeletedProjects: docs=%d bankDeletes=%v", n, e.hs.BankDeletes())
	}
}

// TestResumableBoundedCascadeAcrossRounds verifies H1:
// when a cascade exceeds the per-round regeneration cap, each round checkpoints
// completed dates and persists remaining cascade dates so subsequent rounds
// resume without restarting from D1.
func TestResumableBoundedCascadeAcrossRounds(t *testing.T) {
	e := newReportEnv(t)
	owner := e.login("owner@company.com", "Owner")
	pid := e.createProject(owner, map[string]any{"name": "Gateway", "visibility": "private"})["id"].(string)
	e.setDailyReport(owner, pid, true)
	e.cite = citeLatest(true)
	c := newReportChain(t)
	e.buildChain(owner, pid, c)

	// Cap regenerations to 1 per round so the 3-day cascade spans 3 rounds cleanly.
	e.app.Reports.SetMaxCascadeRegenerations(1)

	if code, resp := e.moveDictation(owner, "d1-b", nil); code != 200 {
		t.Fatalf("move d1-b out: %d %v", code, resp)
	}

	// Round 1 -> D1 only
	before := e.callCount()
	e.tick(time.Now())
	if got := e.datesSince(before); !slices.Equal(got, []string{c.d1}) {
		t.Fatalf("round 1 want [%s], got %v", c.d1, got)
	}

	// Round 2 -> D2 only (never redoes D1!)
	before = e.callCount()
	e.tick(time.Now().Add(time.Minute))
	if got := e.datesSince(before); !slices.Equal(got, []string{c.d2}) {
		t.Fatalf("round 2 want [%s], got %v", c.d2, got)
	}

	// Round 3 -> D3 only
	before = e.callCount()
	e.tick(time.Now().Add(2 * time.Minute))
	if got := e.datesSince(before); !slices.Equal(got, []string{c.d3}) {
		t.Fatalf("round 3 want [%s], got %v", c.d3, got)
	}

	// Round 4 -> nothing left
	before = e.callCount()
	e.tick(time.Now().Add(3 * time.Minute))
	if got := e.datesSince(before); len(got) != 0 {
		t.Fatalf("round 4 want no regenerations, got %v", got)
	}

	for _, date := range []string{c.d1, c.d2, c.d3} {
		day := e.day(owner, pid, date)
		if day["status"] != "finalized" || strings.Contains(day["content_md"].(string), "PROJ-2") {
			t.Fatalf("%s: want finalized report without PROJ-2, got status=%v md=%s", date, day["status"], day["content_md"])
		}
	}
}

// TestAttachmentOwnershipAndSharedFileAccessBeyond20Items verifies H3 + L1:
//   - a public-project member or removed invite-only project member cannot plant
//     another user's file_id or voice_file_id into a new or updated item to gain
//     download access via CanUserAccessSharedFile;
//   - an editor updating an existing item may keep attachments already on that
//     item while adding their own files, but cannot add unowned foreign files;
//   - CanUserAccessSharedFile finds a readable item even when >20 unreadable
//     items also reference the same file_id.
func TestAttachmentOwnershipAndSharedFileAccessBeyond20Items(t *testing.T) {
	e := newReportEnv(t)
	ctx := context.Background()
	alice := e.login("alice@company.com", "Alice")
	bob := e.login("bob@company.com", "Bob")
	carol := e.login("carol@company.com", "Carol")

	// Seed committed user_files owned by Alice and Bob.
	seedFile := func(owner visMember, fileID, cat string) {
		t.Helper()
		_, err := e.app.Pool.Exec(ctx, `
			INSERT INTO user_files (id, user_id, category, object_key, filename, size_bytes, content_type, status, committed_at)
			VALUES ($1, $2, $3, $4, $5, 64, 'application/octet-stream', 'committed', now())
		`, fileID, uuid.MustParse(owner.id), cat, "users/"+owner.id+"/"+fileID, fileID+".bin")
		if err != nil {
			t.Fatalf("seed file %s: %v", fileID, err)
		}
	}
	aliceFrameID := "01ALICEFRAME00000000000001"
	aliceVoiceID := "01ALICEVOICE00000000000002"
	bobFrameID := "01BOBFRAME0000000000000003"
	seedFile(alice, aliceFrameID, "screenshot")
	seedFile(alice, aliceVoiceID, "voice_memo")
	seedFile(bob, bobFrameID, "screenshot")

	pubProj := e.createProject(alice, map[string]any{"name": "OpenProj", "visibility": "public"})["id"].(string)
	invProj := e.createProject(alice, map[string]any{"name": "SecretProj", "visibility": "invite_only"})["id"].(string)
	e.invite(alice, invProj, carol, "write")
	// Remove Carol from the invite-only project.
	if code, resp := e.do("DELETE", "/api/v1/projects/"+invProj+"/shares/"+carol.id, alice.token, nil); code != 200 {
		t.Fatalf("remove carol share: %d %v", code, resp)
	}

	// 1. Public-project member Bob cannot create an item planting Alice's file_id or voice_file_id.
	if code, resp := e.do("POST", "/api/v1/items", bob.token, map[string]any{
		"project_id":  pubProj,
		"title":       "Steal frame",
		"attachments": []map[string]any{{"file_id": aliceFrameID, "kind": "frame"}},
	}); code != 403 {
		t.Fatalf("bob planting alice file_id on create: want 403, got %d %v", code, resp)
	}
	if code, resp := e.do("POST", "/api/v1/items", bob.token, map[string]any{
		"title":       "Steal voice",
		"attachments": []map[string]any{{"file_id": bobFrameID, "voice_file_id": aliceVoiceID, "kind": "frame"}},
	}); code != 403 {
		t.Fatalf("bob planting alice voice_file_id on create: want 403, got %d %v", code, resp)
	}

	// 2. Removed project member Carol cannot plant Alice's file_id into her own item to download it.
	if code, resp := e.do("POST", "/api/v1/items", carol.token, map[string]any{
		"title":       "Carol exfil",
		"attachments": []map[string]any{{"file_id": aliceFrameID, "kind": "frame"}},
	}); code != 403 {
		t.Fatalf("removed member carol planting alice file_id: want 403, got %d %v", code, resp)
	}
	if code, resp := e.do("GET", "/api/v1/storage/presign-download?file_id="+aliceFrameID, carol.token, nil); code != 403 {
		t.Fatalf("carol presign-download of alice file: want 403, got %d %v", code, resp)
	}

	// 3. Bob cannot PATCH an item he owns to attach Alice's file_id or voice_file_id.
	code, bobItemResp := e.do("POST", "/api/v1/items", bob.token, map[string]any{"title": "Bob clean item"})
	if code != 201 {
		t.Fatalf("bob create clean item: %d %v", code, bobItemResp)
	}
	bobItemID := bobItemResp["item"].(map[string]any)["id"].(string)
	if code, resp := e.do("PATCH", "/api/v1/items/"+bobItemID, bob.token, map[string]any{
		"attachments": []map[string]any{{"file_id": aliceFrameID, "kind": "frame"}},
	}); code != 403 {
		t.Fatalf("bob patching alice file_id onto own item: want 403, got %d %v", code, resp)
	}
	if code, resp := e.do("PATCH", "/api/v1/items/"+bobItemID, bob.token, map[string]any{
		"attachments": []map[string]any{{"file_id": bobFrameID, "voice_file_id": aliceVoiceID, "kind": "frame"}},
	}); code != 403 {
		t.Fatalf("bob patching alice voice_file_id onto own item: want 403, got %d %v", code, resp)
	}

	// 4. Bob editing Alice's project-shared public-project item MAY keep Alice's existing attachment and add his own,
	//    but still CANNOT sneak in Alice's other unattached file (aliceVoiceID).
	code, alicePubItem := e.do("POST", "/api/v1/items", alice.token, map[string]any{
		"project_id":     pubProj,
		"project_shared": true,
		"title":          "Alice shared item",
		"attachments":    []map[string]any{{"file_id": aliceFrameID, "kind": "frame"}},
	})
	if code != 201 {
		t.Fatalf("alice create public item: %d %v", code, alicePubItem)
	}
	alicePubItemID := alicePubItem["item"].(map[string]any)["id"].(string)
	if code, resp := e.do("PATCH", "/api/v1/items/"+alicePubItemID, bob.token, map[string]any{
		"attachments": []map[string]any{
			{"file_id": aliceFrameID, "kind": "frame"},
			{"file_id": bobFrameID, "kind": "frame"},
		},
	}); code != 200 {
		t.Fatalf("bob keeping existing alice attachment + adding own file: want 200, got %d %v", code, resp)
	}
	if code, resp := e.do("PATCH", "/api/v1/items/"+alicePubItemID, bob.token, map[string]any{
		"attachments": []map[string]any{
			{"file_id": aliceFrameID, "voice_file_id": aliceVoiceID, "kind": "frame"},
		},
	}); code != 403 {
		t.Fatalf("bob sneaking alice voice_file_id into public item: want 403, got %d %v", code, resp)
	}

	// 5. L1: CanUserAccessSharedFile succeeds even when >20 unreadable items reference aliceVoiceID.
	for i := 0; i < 25; i++ {
		code, resp := e.do("POST", "/api/v1/items", alice.token, map[string]any{
			"title":       fmt.Sprintf("Alice private voice item %d", i),
			"attachments": []map[string]any{{"file_id": aliceFrameID, "voice_file_id": aliceVoiceID, "kind": "frame"}},
		})
		if code != 201 {
			t.Fatalf("alice private item %d: %d %v", i, code, resp)
		}
	}
	// Before sharing any of them, Carol still cannot download aliceVoiceID.
	if code, _ := e.do("GET", "/api/v1/storage/presign-download?file_id="+aliceVoiceID, carol.token, nil); code != 403 {
		t.Fatalf("carol before share: want 403, got %d", code)
	}
	// Create 26th item referencing aliceVoiceID and share it directly with Carol.
	code, sharedResp := e.do("POST", "/api/v1/items", alice.token, map[string]any{
		"title":       "Alice 26th item shared with Carol",
		"attachments": []map[string]any{{"file_id": aliceFrameID, "voice_file_id": aliceVoiceID, "kind": "frame"}},
	})
	if code != 201 {
		t.Fatalf("alice 26th item: %d %v", code, sharedResp)
	}
	sharedID := sharedResp["item"].(map[string]any)["id"].(string)
	if code, resp := e.do("PUT", "/api/v1/items/"+sharedID+"/shares", alice.token, map[string]any{
		"target_user_id": carol.id,
		"permission":     "read",
	}); code != 200 {
		t.Fatalf("share 26th item with carol: %d %v", code, resp)
	}
	if code, resp := e.do("GET", "/api/v1/storage/presign-download?file_id="+aliceVoiceID, carol.token, nil); code != 200 {
		t.Fatalf("L1: carol must access shared file referenced by >20 items, got %d %v", code, resp)
	}
}

// TestOverviewRefreshPreservesConcurrentNeedsFullRebuild verifies M2:
// if needs_full_rebuild / dirty_dates arrives while a manual full overview
// refresh is in flight, saveOverviewSuccess must NOT clobber the newly arrived
// needs_full_rebuild flag or dirty_dates.
func TestOverviewRefreshPreservesConcurrentNeedsFullRebuild(t *testing.T) {
	e := newReportEnv(t)
	ctx := context.Background()
	owner := e.login("owner@company.com", "Owner")

	pid := e.createProject(owner, map[string]any{"name": "RaceOverview", "visibility": "public"})["id"].(string)
	e.setOverview(owner, pid, true)
	if code, _ := e.createSharedItem(owner, pid, "Initial item"); code != 201 {
		t.Fatalf("create item failed: %d", code)
	}

	// While Hindsight executes the full refresh, simulate a concurrent content-left
	// update setting needs_full_rebuild = true and dirty_dates = ["2026-06-05"].
	var injected atomic.Bool
	e.hs.mu.Lock()
	e.hs.onMentalModelRefresh = func(bank, modelID, mode string) {
		if bank == memory.ProjectBankID(pid) && injected.CompareAndSwap(false, true) {
			_, err := e.app.Pool.Exec(ctx, `
				UPDATE mental_model_states
				SET needs_full_rebuild = true,
				    dirty_dates = '["2026-06-05"]'::jsonb,
				    updated_at = GREATEST(clock_timestamp(), updated_at + interval '1 microsecond')
				WHERE project_id = $1
			`, pid)
			if err != nil {
				t.Errorf("inject concurrent needs_full_rebuild: %v", err)
			}
		}
	}
	e.hs.mu.Unlock()

	code, resp := e.do("POST", "/api/v1/reports/overview/refresh", owner.token, map[string]any{"project_id": pid})
	if code != 200 {
		t.Fatalf("manual overview refresh failed: %d %v", code, resp)
	}
	if !injected.Load() {
		t.Fatalf("expected onMentalModelRefresh hook to run")
	}

	var needsFull bool
	var dirtyBuf []byte
	var lastMode string
	if err := e.app.Pool.QueryRow(ctx, `
		SELECT needs_full_rebuild, dirty_dates, last_refresh_mode
		FROM mental_model_states WHERE project_id = $1
	`, pid).Scan(&needsFull, &dirtyBuf, &lastMode); err != nil {
		t.Fatalf("query mental_model_states: %v", err)
	}
	if lastMode != "full" {
		t.Fatalf("expected last_refresh_mode=full, got %q", lastMode)
	}
	var dirty []string
	_ = json.Unmarshal(dirtyBuf, &dirty)
	if !needsFull || !slices.Equal(dirty, []string{"2026-06-05"}) {
		t.Fatalf("M2: concurrent needs_full_rebuild / dirty_dates was clobbered: needs=%v dirty=%v", needsFull, dirty)
	}
}

// TestDegradedFallbackRetriesAndOverviewWaitsForFinalize verifies M4 + M5:
//   - when an existing non-degraded report already exists and the LLM fails
//     transiently at finalize time, generate returns an error instead of
//     overwriting/freezing a degraded fallback;
//   - the overview refresh for that project is skipped in that round (M5);
//   - once the LLM recovers, the next round finalizes the report and then
//     refreshes the project overview.
func TestDegradedFallbackRetriesAndOverviewWaitsForFinalize(t *testing.T) {
	e := newReportEnv(t)
	ctx := context.Background()
	loc := e.app.Reports.Location()
	owner := e.login("owner@company.com", "Owner")

	pid := e.createProject(owner, map[string]any{"name": "WaitFinalize", "visibility": "public"})["id"].(string)
	bank := memory.ProjectBankID(pid)
	e.setDailyReport(owner, pid, true)
	e.setOverview(owner, pid, true)

	day1_0100 := time.Date(2026, 6, 1, 1, 0, 0, 0, loc)
	e.finalize(owner, "take-wf-1", "完成 PROJ-40 第一版", pid, day1_0100)
	e.processEpisodes()

	// Intraday Tick before 02:00 succeeds with real LLM -> non-degraded updating report, no overview yet.
	e.tick(time.Date(2026, 6, 1, 1, 30, 0, 0, loc))
	dayBefore := e.day(owner, pid, "2026-06-01")
	if dayBefore["summary"] != "WaitFinalize 今天有进展" {
		t.Fatalf("setup: want organized summary, got %v", dayBefore["summary"])
	}
	if got := e.hs.MentalModelRefreshes(bank); len(got) != 0 {
		t.Fatalf("setup: overview should not refresh before 02:00, got %+v", got)
	}

	// Add a second Day 1 dictation so 02:00 finalize must re-run the LLM.
	e.finalize(owner, "take-wf-2", "完成 PROJ-41 补充单测", pid, time.Date(2026, 6, 1, 15, 0, 0, 0, loc))
	e.processEpisodes()

	// Make LLM fail with 500 during 02:00 finalize!
	var failLLM atomic.Bool
	failLLM.Store(true)
	e.mu.Lock()
	e.reportHook = func(rctx context.Context, project, date string) (int, string, bool) {
		if project == "WaitFinalize" && failLLM.Load() {
			return http.StatusInternalServerError, "llm down", true
		}
		return 0, "", false
	}
	e.mu.Unlock()

	day2_0200 := time.Date(2026, 6, 2, 2, 0, 0, 0, loc)
	if err := e.app.Scheduler.Tick(ctx, day2_0200); err == nil {
		t.Fatalf("expected 02:00 Tick to fail while LLM is down")
	}
	// M4: existing non-degraded report must NOT be overwritten with raw fallback or finalized.
	dayAfterFail := e.day(owner, pid, "2026-06-01")
	if dayAfterFail["status"] != "updating" || dayAfterFail["summary"] != "WaitFinalize 今天有进展" {
		t.Fatalf("M4: existing non-degraded report was clobbered: status=%v summary=%v", dayAfterFail["status"], dayAfterFail["summary"])
	}
	// M5: overview MUST NOT have refreshed while finalize failed!
	if got := e.hs.MentalModelRefreshes(bank); len(got) != 0 {
		t.Fatalf("M5: overview refreshed despite finalize failure: %+v", got)
	}

	// LLM recovers -> 02:30 round finalizes Day 1 and THEN refreshes overview!
	failLLM.Store(false)
	day2_0230 := time.Date(2026, 6, 2, 2, 30, 0, 0, loc)
	if err := e.app.Scheduler.Tick(ctx, day2_0230); err != nil {
		t.Fatalf("02:30 recovery Tick failed: %v", err)
	}
	dayRecovered := e.day(owner, pid, "2026-06-01")
	if dayRecovered["status"] != "finalized" || !strings.Contains(highlightText(dayRecovered), "PROJ-41") {
		t.Fatalf("expected finalized report with PROJ-41 after recovery, got %v", dayRecovered)
	}
	if !e.hs.HasDoc(bank, "daily_report:2026-06-01") {
		t.Fatalf("expected finalized daily_report:2026-06-01 in project bank")
	}
	if got := e.hs.MentalModelRefreshes(bank); len(got) != 1 || got[0].Mode != "full" {
		t.Fatalf("M5: expected overview to refresh once finalize succeeded, got %+v", got)
	}
}

// TestVerifySchemaRejectsMissing150Elements verifies M7:
// VerifySchema fails with a clear error referencing docs/release/team-cloud-reset.md
// when a required 1.5.0 table or column is missing.
func TestVerifySchemaRejectsMissing150Elements(t *testing.T) {
	e := newReportEnv(t)
	ctx := context.Background()

	if err := db.VerifySchema(ctx, e.app.Pool); err != nil {
		t.Fatalf("fresh migrated DB should pass VerifySchema, got %v", err)
	}

	if _, err := e.app.Pool.Exec(ctx, `DROP TABLE mental_model_states`); err != nil {
		t.Fatalf("drop mental_model_states: %v", err)
	}
	err := db.VerifySchema(ctx, e.app.Pool)
	if err == nil {
		t.Fatalf("expected VerifySchema to fail when mental_model_states is missing")
	}
	if !strings.Contains(err.Error(), "mental_model_states") || !strings.Contains(err.Error(), "docs/release/team-cloud-reset.md") {
		t.Fatalf("unexpected VerifySchema error: %v", err)
	}
}

// TestCorrectingIncludedTakeRequeuesProjectMemoryAndReport verifies L4:
// correcting a dictation whose project_memory_status is 'included' resets it to
// 'pending' and records a project report event so the correction flows into
// project memory and daily reports.
func TestCorrectingIncludedTakeRequeuesProjectMemoryAndReport(t *testing.T) {
	e := newReportEnv(t)
	ctx := context.Background()
	owner := e.login("owner@company.com", "Owner")

	pid := e.createProject(owner, map[string]any{"name": "CorrectTake", "visibility": "private"})["id"].(string)
	e.setDailyReport(owner, pid, true)

	now := time.Now().UTC()
	e.finalize(owner, "take-corr-1", "修复 PROJ-50 登录超时", pid, now)
	e.processEpisodes()

	row := e.dictations(owner)["take-corr-1"]
	if row["project_memory_status"] != "included" {
		t.Fatalf("setup: want included, got %v", row["project_memory_status"])
	}

	// Correct the take -> must reset project_memory_status to pending and record a change event.
	code, resp := e.do("POST", "/api/v1/assets/voice/finalize", owner.token, map[string]any{
		"take_id":        "take-corr-1",
		"corrected_text": "修复 PROJ-55 支付超时",
	})
	if code != 200 {
		t.Fatalf("correct take failed: %d %v", code, resp)
	}
	row = e.dictations(owner)["take-corr-1"]
	if row["project_memory_status"] != "pending" {
		t.Fatalf("L4: corrected included take must reset to pending, got %v", row["project_memory_status"])
	}
	var pendingEvents int
	if err := e.app.Pool.QueryRow(ctx, `
		SELECT count(*) FROM project_report_events
		WHERE project_id = $1 AND subject_type = 'voice' AND subject_id = 'take-corr-1' AND status = 'pending'
	`, pid).Scan(&pendingEvents); err != nil {
		t.Fatalf("count pending events: %v", err)
	}
	if pendingEvents != 1 {
		t.Fatalf("L4: expected 1 pending voice change event, got %d", pendingEvents)
	}

	// Next episode pass re-filters the corrected text into project_summary.
	e.processEpisodes()
	row = e.dictations(owner)["take-corr-1"]
	if row["project_memory_status"] != "included" || !strings.Contains(row["project_summary"].(string), "PROJ-55") {
		t.Fatalf("L4: expected corrected take re-included with PROJ-55, got %v", row)
	}
}

// TestFallbackRecallEscapesLikeWildcards verifies L5:
// PostgreSQL fallback recall escapes %, _, and \ so literal wildcard characters
// in the query do not match unrelated records.
func TestFallbackRecallEscapesLikeWildcards(t *testing.T) {
	e := newReportEnvWith(t, false)
	owner := e.login("owner@company.com", "Owner")

	now := time.Now().UTC()
	e.finalize(owner, "take-pct", "Release rollout reached 100% today", nil, now)
	e.finalize(owner, "take-num", "Release rollout reached 1000 users today", nil, now.Add(time.Second))

	res := e.mcpTool(owner, "recall_memory", map[string]any{
		"query": "100%",
		"scope": "mine",
	})
	if res == nil {
		t.Fatalf("fallback recall_memory returned error")
	}
	facts, _ := res["facts"].([]any)
	if len(facts) != 1 {
		t.Fatalf("L5: expected exactly 1 fact matching literal '100%%', got %d: %v", len(facts), facts)
	}
	txt := facts[0].(map[string]any)["text"].(string)
	if !strings.Contains(txt, "100%") {
		t.Fatalf("L5: unexpected matched fact: %q", txt)
	}
}

// A large historical day used to block every later event and every overview
// refresh when the model ran out of output tokens mid-JSON.
func TestTruncatedHistoricalReportDrainsEventsAndRefreshesOverview(t *testing.T) {
	for _, tc := range []struct {
		name    string
		records int
		split   bool
		budgets []int
	}{
		{"retry", 3, false, []int{4096, 8192}},
		{"split", 3, true, []int{4096, 8192, 8192, 8192}},
		{"large", 47, false, []int{8192}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newReportEnv(t)
			owner := e.login("owner@company.com", "Owner")
			pid := e.createProject(owner, map[string]any{"name": "LongDay", "visibility": "private"})["id"].(string)
			e.setDailyReport(owner, pid, true)
			e.setOverview(owner, pid, true)
			day := time.Date(2026, 12, 7, 10, 0, 0, 0, e.app.Reports.Location())
			for i := 0; i <= tc.records; i++ {
				e.finalize(owner, fmt.Sprintf("long-%d", i), fmt.Sprintf("完成 PROJ-%d 修复", i+10), pid, day.Add(time.Duration(i)*time.Minute))
			}
			e.processEpisodes()
			e.tick(day.Add(time.Hour))
			if code, resp := e.moveDictation(owner, fmt.Sprintf("long-%d", tc.records), nil); code != 200 {
				t.Fatalf("move: %d %v", code, resp)
			}
			ctx := context.Background()
			cutoff := time.Now().Add(time.Minute)
			if pending, err := e.app.Reports.HasPendingEventsBefore(ctx, cutoff); err != nil || !pending {
				t.Fatalf("catch-up missed pending events: %v", err)
			}
			var budgets []int
			e.mu.Lock()
			e.truncateReport = func(n, budget int) bool {
				e.mu.Lock()
				defer e.mu.Unlock()
				budgets = append(budgets, budget)
				return budget < 8192 || (tc.split && n > 2)
			}
			e.mu.Unlock()
			e.tick(day.AddDate(0, 0, 7))
			d := e.day(owner, pid, "2026-12-07")
			if d["status"] != "finalized" || len(d["highlights"].([]any)) != tc.records || strings.Contains(highlightText(d), fmt.Sprintf("PROJ-%d", tc.records+10)) {
				t.Fatalf("stale report: %v", d)
			}
			if len(e.hs.MentalModelRefreshes(memory.ProjectBankID(pid))) != 2 {
				t.Fatal("overview did not catch up")
			}
			if pending, err := e.app.Reports.HasPendingEventsBefore(ctx, cutoff); err != nil || pending {
				t.Fatalf("catch-up left pending events: %v", err)
			}
			e.mu.Lock()
			defer e.mu.Unlock()
			want := tc.budgets
			if !slices.Equal(budgets, want) {
				t.Fatalf("budgets %v want %v", budgets, want)
			}
		})
	}
}
