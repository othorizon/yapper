package server_test

import (
	"context"
	"net/url"
	"sort"
	"testing"
	"time"
)

// historyIDs lists who's live takes matching the query string, sorted.
func (e *dictEnv) historyIDs(who visMember, query url.Values) []string {
	e.t.Helper()
	code, resp := e.do("GET", "/api/v1/assets/voice?"+query.Encode(), who.token, nil)
	if code != 200 {
		e.t.Fatalf("list history failed: %d %v", code, resp)
	}
	var ids []string
	for _, raw := range resp["assets"].([]any) {
		ids = append(ids, raw.(map[string]any)["take_id"].(string))
	}
	sort.Strings(ids)
	return ids
}

// listedAt is the server_time of who's history list, as the web page sends it
// with a filter.
func (e *dictEnv) listedAt(who visMember) string {
	e.t.Helper()
	code, resp := e.do("GET", "/api/v1/assets/voice?page_size=1", who.token, nil)
	if code != 200 {
		e.t.Fatalf("list history failed: %d %v", code, resp)
	}
	return resp["server_time"].(string)
}

func wantIDs(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%s: got %v, want %v", what, got, want)
		}
	}
}

// TestDictationHistoryFilters: the member's history narrows by project
// (Unassigned too), words in the text or app name, date range and type, and
// never shows anyone else's takes.
func TestDictationHistoryFilters(t *testing.T) {
	e := newDictationEnv(t)
	owner := e.login("owner@company.com", "Owner")
	bob := e.login("bob@company.com", "Bob")
	gateway := e.createProject(owner, map[string]any{"name": "Gateway", "visibility": "public"})["id"].(string)

	day1 := time.Date(2026, 11, 2, 3, 0, 0, 0, time.UTC)
	day2 := day1.Add(24 * time.Hour)
	e.finalize(bob, "b-gw-1", "修复 PROJ-1 的登录超时", gateway, day1)
	e.finalize(bob, "b-gw-2", "下午开会 50%_done", gateway, day2)
	e.finalize(bob, "b-un-1", "买牛奶", nil, day2)
	e.finalize(owner, "o-gw-1", "PROJ-1 我也看了", gateway, day1)
	if code, resp := e.do("POST", "/api/v1/assets/voice/finalize", bob.token, map[string]any{
		"take_id": "b-memo", "source_type": "voice_memo", "raw_text": "PROJ-1 备注", "timestamp": day1.Format(time.RFC3339),
	}); code != 200 {
		t.Fatalf("finalize memo: %d %v", code, resp)
	}

	wantIDs(t, "all of Bob's dictations", e.historyIDs(bob, url.Values{"source_type": {"dictation"}}), "b-gw-1", "b-gw-2", "b-un-1")
	wantIDs(t, "every type", e.historyIDs(bob, url.Values{}), "b-gw-1", "b-gw-2", "b-un-1", "b-memo")
	wantIDs(t, "voice memos", e.historyIDs(bob, url.Values{"source_type": {"voice_memo"}}), "b-memo")
	wantIDs(t, "in Gateway", e.historyIDs(bob, url.Values{"source_type": {"dictation"}, "project_id": {gateway}}), "b-gw-1", "b-gw-2")
	wantIDs(t, "Unassigned", e.historyIDs(bob, url.Values{"source_type": {"dictation"}, "project_id": {"unassigned"}}), "b-un-1")
	wantIDs(t, "words", e.historyIDs(bob, url.Values{"q": {"proj-1"}}), "b-gw-1", "b-memo")
	wantIDs(t, "app name", e.historyIDs(bob, url.Values{"source_type": {"dictation"}, "q": {"cursor"}}), "b-gw-1", "b-gw-2", "b-un-1")
	wantIDs(t, "% and _ match literally", e.historyIDs(bob, url.Values{"q": {"%_"}}), "b-gw-2")
	wantIDs(t, "one day", e.historyIDs(bob, url.Values{
		"source_type": {"dictation"},
		"from":        {day2.Add(-time.Hour).Format(time.RFC3339)},
		"to":          {day2.Add(time.Hour).Format(time.RFC3339)},
	}), "b-gw-2", "b-un-1")
	wantIDs(t, "a bare to date covers the day", e.historyIDs(bob, url.Values{"source_type": {"dictation"}, "to": {"2026-11-02"}}), "b-gw-1")
}

// TestBatchMoveDictations: the speaker moves several takes at once, by id or by
// filter. Takes that are not theirs are skipped, a project they cannot write to
// refuses the whole batch, and the old project's memory lets go at the next round
// exactly as for single moves.
func TestBatchMoveDictations(t *testing.T) {
	e := newDictationEnv(t)
	owner := e.login("owner@company.com", "Owner")
	bob := e.login("bob@company.com", "Bob")
	gateway := e.createProject(owner, map[string]any{"name": "Gateway", "visibility": "public"})["id"].(string)
	billing := e.createProject(owner, map[string]any{"name": "Billing", "visibility": "public"})["id"].(string)
	private := e.createProject(owner, map[string]any{"name": "Owner Only", "visibility": "private"})["id"].(string)

	t0 := time.Now().UTC().Add(-3 * time.Hour)
	e.finalize(bob, "bob-1", "PROJ-71 登录超时", gateway, t0)
	e.finalize(bob, "bob-2", "PROJ-72 发布说明", gateway, t0.Add(time.Minute))
	e.finalize(bob, "bob-3", "PROJ-73 账单导出", gateway, t0.Add(2*time.Minute))
	e.finalize(owner, "owner-1", "PROJ-74 我的", gateway, t0)
	e.processEpisodes()

	if code, _ := e.do("POST", "/api/v1/assets/voice/batch-move", bob.token, map[string]any{"take_ids": []string{"bob-1"}}); code != 400 {
		t.Fatalf("a batch move without project_id: want 400, got %d", code)
	}
	if code, _ := e.do("POST", "/api/v1/assets/voice/batch-move", bob.token, map[string]any{
		"take_ids": []string{"bob-1"}, "project_id": private,
	}); code != 403 {
		t.Fatalf("batch move into a project Bob cannot write to: want 403, got %d", code)
	}

	code, resp := e.do("POST", "/api/v1/assets/voice/batch-move", bob.token, map[string]any{
		"take_ids": []string{"bob-1", "bob-2", "bob-2", "owner-1", "missing"}, "project_id": billing,
	})
	if code != 200 || resp["moved_count"].(float64) != 2 {
		t.Fatalf("batch move by id: %d %v", code, resp)
	}
	rows := e.dictations(bob)
	wantLanding(t, rows["bob-1"], billing, "Billing", "pending")
	wantLanding(t, rows["bob-2"], billing, "Billing", "pending")
	wantLanding(t, rows["bob-3"], gateway, "Gateway", "included")
	wantLanding(t, e.dictations(owner)["owner-1"], gateway, "Gateway", "included")

	e.tick(time.Now())
	if e.bankMentions("project_"+gateway, "PROJ-71") || e.bankMentions("project_"+gateway, "PROJ-72") {
		t.Fatalf("Gateway bank still holds takes moved out by a batch")
	}
	if !e.bankMentions("project_"+gateway, "PROJ-73") {
		t.Fatalf("Gateway bank lost the take that stayed")
	}

	// By filter: everything of Bob's in Billing goes to Unassigned.
	code, resp = e.do("POST", "/api/v1/assets/voice/batch-move", bob.token, map[string]any{
		"filter": map[string]string{"source_type": "dictation", "project_id": billing, "listed_at": e.listedAt(bob)}, "project_id": nil,
	})
	if code != 200 || resp["moved_count"].(float64) != 2 {
		t.Fatalf("batch move by filter: %d %v", code, resp)
	}
	rows = e.dictations(bob)
	wantLanding(t, rows["bob-1"], "", "", "unassigned")
	wantLanding(t, rows["bob-2"], "", "", "unassigned")
	wantLanding(t, rows["bob-3"], gateway, "Gateway", "included")
}

// TestBatchDeleteDictationsByFilter: a filter deletes only the matching takes of
// the caller; explicit ids keep working for the desktop apps.
func TestBatchDeleteDictationsByFilter(t *testing.T) {
	e := newDictationEnv(t)
	owner := e.login("owner@company.com", "Owner")
	bob := e.login("bob@company.com", "Bob")
	gateway := e.createProject(owner, map[string]any{"name": "Gateway", "visibility": "public"})["id"].(string)
	t0 := time.Now().UTC().Add(-time.Hour)
	e.finalize(bob, "bob-a", "测试一下麦克风", nil, t0)
	e.finalize(bob, "bob-b", "测试一下网络", nil, t0.Add(time.Minute))
	e.finalize(bob, "bob-c", "PROJ-81 已合并", gateway, t0.Add(2*time.Minute))
	e.finalize(bob, "bob-d", "晚饭吃什么", nil, t0.Add(3*time.Minute))
	e.finalize(owner, "owner-a", "测试一下", nil, t0)

	code, resp := e.do("POST", "/api/v1/assets/voice/batch-delete", bob.token, map[string]any{
		"filter": map[string]string{"source_type": "dictation", "project_id": "unassigned", "q": "测试", "listed_at": e.listedAt(bob)},
	})
	if code != 200 || resp["deleted_count"].(float64) != 2 {
		t.Fatalf("batch delete by filter: %d %v", code, resp)
	}
	wantIDs(t, "Bob's history after the delete", e.historyIDs(bob, url.Values{}), "bob-c", "bob-d")
	wantIDs(t, "the owner's history", e.historyIDs(owner, url.Values{}), "owner-a")

	code, resp = e.do("POST", "/api/v1/assets/voice/batch-delete", bob.token, map[string]any{"take_ids": []string{"bob-c", "bob-d", "owner-a"}})
	if code != 200 || resp["deleted_count"].(float64) != 2 {
		t.Fatalf("batch delete by id: %d %v", code, resp)
	}
	wantIDs(t, "Bob's history after deleting the rest", e.historyIDs(bob, url.Values{}))
	wantIDs(t, "the owner's history is untouched", e.historyIDs(owner, url.Values{}), "owner-a")
}

// TestFilteredBatchHasALimit: a filter matching more than 500 takes is refused
// with too_many, and nothing changes.
func TestFilteredBatchHasALimit(t *testing.T) {
	e := newDictationEnv(t)
	bob := e.login("bob@company.com", "Bob")
	if _, err := e.app.Pool.Exec(context.Background(), `
		INSERT INTO voice_assets (id, take_id, user_id, timestamp, source_type, raw_text)
		SELECT 'va-' || g, 'bulk-' || g, $1::uuid, now() - (g || ' minutes')::interval, 'dictation', '批量 ' || g
		FROM generate_series(1, 501) g
	`, bob.id); err != nil {
		t.Fatalf("seed: %v", err)
	}
	for _, path := range []string{"/api/v1/assets/voice/batch-delete", "/api/v1/assets/voice/batch-move"} {
		code, resp := e.do("POST", path, bob.token, map[string]any{
			"filter": map[string]string{"source_type": "dictation", "listed_at": e.listedAt(bob)}, "project_id": nil,
		})
		if code != 422 || resp["code"] != "too_many" || resp["limit"].(float64) != 500 {
			t.Fatalf("%s over the limit: want 422 too_many, got %d %v", path, code, resp)
		}
	}
	code, resp := e.do("GET", "/api/v1/assets/voice?source_type=dictation&page_size=1", bob.token, nil)
	if code != 200 || resp["total"].(float64) != 501 {
		t.Fatalf("nothing should change after a refused batch: %d %v", code, resp)
	}
	code, resp = e.do("POST", "/api/v1/assets/voice/batch-delete", bob.token, map[string]any{
		"filter": map[string]string{"source_type": "dictation", "q": "批量 50", "listed_at": e.listedAt(bob)},
	})
	if code != 200 || resp["deleted_count"].(float64) != 3 { // 批量 50, 500 and 501
		t.Fatalf("a filter under the limit still works: %d %v", code, resp)
	}
}

// TestFilteredBatchOnlyTakesWhatWasListed: a take the server stores after the
// list was loaded is left alone even when it is dated earlier (an offline device
// or a long upload finishing late), and a filter the server cannot read exactly
// is refused instead of matching more.
func TestFilteredBatchOnlyTakesWhatWasListed(t *testing.T) {
	e := newDictationEnv(t)
	bob := e.login("bob@company.com", "Bob")
	t0 := time.Now().UTC().Add(-2 * time.Hour)
	e.finalize(bob, "seen-1", "看到的第一条", nil, t0)
	e.finalize(bob, "seen-2", "看到的第二条", nil, t0.Add(time.Minute))
	listed := e.listedAt(bob)
	time.Sleep(10 * time.Millisecond)
	e.finalize(bob, "late", "晚到的一条", nil, t0.Add(30*time.Second))

	for name, filter := range map[string]map[string]any{
		"no listed_at":  {"source_type": "dictation"},
		"unknown field": {"projectId": "unassigned", "listed_at": listed},
		"bad date":      {"to": "2026-12-06T10:00:00", "listed_at": listed},
		"null value":    {"project_id": nil, "listed_at": listed},
	} {
		code, resp := e.do("POST", "/api/v1/assets/voice/batch-delete", bob.token, map[string]any{"filter": filter})
		if code != 400 || resp["code"] != "bad_filter" {
			t.Fatalf("%s: want 400 bad_filter, got %d %v", name, code, resp)
		}
	}
	code, resp := e.do("POST", "/api/v1/assets/voice/batch-delete", bob.token, map[string]any{
		"take_ids": []string{"seen-1"}, "filter": map[string]string{"listed_at": listed},
	})
	if code != 400 {
		t.Fatalf("take_ids and filter together: want 400, got %d %v", code, resp)
	}
	wantIDs(t, "nothing deleted by refused requests", e.historyIDs(bob, url.Values{}), "seen-1", "seen-2", "late")

	code, resp = e.do("POST", "/api/v1/assets/voice/batch-delete", bob.token, map[string]any{
		"filter": map[string]string{"source_type": "dictation", "listed_at": listed},
	})
	if code != 200 || resp["deleted_count"].(float64) != 2 {
		t.Fatalf("batch delete by filter: %d %v", code, resp)
	}
	wantIDs(t, "the late take survives", e.historyIDs(bob, url.Values{}), "late")
}

// TestBatchMoveCountsOnlyRealMoves: takes already in the target are not counted.
func TestBatchMoveCountsOnlyRealMoves(t *testing.T) {
	e := newDictationEnv(t)
	owner := e.login("owner@company.com", "Owner")
	bob := e.login("bob@company.com", "Bob")
	gateway := e.createProject(owner, map[string]any{"name": "Gateway", "visibility": "public"})["id"].(string)
	t0 := time.Now().UTC().Add(-time.Hour)
	e.finalize(bob, "in-gw", "PROJ-91", gateway, t0)
	e.finalize(bob, "loose", "PROJ-92", nil, t0.Add(time.Minute))
	code, resp := e.do("POST", "/api/v1/assets/voice/batch-move", bob.token, map[string]any{
		"take_ids": []string{"in-gw", "loose"}, "project_id": gateway,
	})
	if code != 200 || resp["moved_count"].(float64) != 1 {
		t.Fatalf("want moved_count 1 (one was already there), got %d %v", code, resp)
	}
}
