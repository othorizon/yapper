package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/blurt/team-server/internal/config"
	"github.com/blurt/team-server/internal/db"
	"github.com/blurt/team-server/internal/server"
)

// TestSchedulerTickDrivesDailyReportsAtGivenTime runs scheduler rounds at chosen
// times instead of waiting on the real clock: a round during the day keeps the
// day's report updating, a round before the finalize hour leaves it open, and the
// first round at or after 02:00 the next day finalizes it.
func TestSchedulerTickDrivesDailyReportsAtGivenTime(t *testing.T) {
	dbURL := testDatabaseURL(t)
	ctx := context.Background()
	pool, err := db.Connect(ctx, dbURL)
	if err != nil {
		t.Skipf("PostgreSQL not reachable at %s (%v); start via `docker compose up -d postgres`", dbURL, err)
	}
	defer pool.Close()
	_, _ = pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	mockHS := newMockHindsightServer()
	defer mockHS.Close()

	mockDashScope := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		content := "## 日报\n- 把灰度发布推进到 20%"
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": content}}},
			"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": 10, "total_tokens": 20},
		})
	}))
	defer mockDashScope.Close()

	cfg := &config.Config{
		Port:                    8080,
		PublicBaseURL:           "http://127.0.0.1:8080",
		JWTSigningKey:           "test-jwt-secret-scheduler",
		EncryptionKey:           "test-enc-secret-scheduler",
		InitialAdminEmails:      map[string]struct{}{"alice@company.com": {}},
		DevLocalAuth:            true,
		AccessTokenTTL:          15 * time.Minute,
		RefreshTokenTTL:         30 * 24 * time.Hour,
		DesktopCodeTTL:          60 * time.Second,
		HandoffTokenTTL:         24 * time.Hour,
		DefaultTokenLimit:       50_000_000,
		DefaultASRSecondsLimit:  360_000,
		DashScopeBaseURL:        mockDashScope.URL,
		DashScopeAPIKey:         "sk-scheduler-test",
		DefaultASRModel:         "qwen3-asr-flash",
		DefaultTextModel:        "deepseek-v4.1-flash",
		DefaultVisionModel:      "qwen3.6-flash",
		DefaultEmbeddingModel:   "text-embedding-v3",
		HindsightBaseURL:        mockHS.srv.URL,
		HindsightInternalToken:  "blt_int_test_token_sched",
		TeamTimezone:            "Asia/Shanghai",
		DailyReportFinalizeHour: 2,
		MemoryWindowIdle:        10 * time.Minute,
		MemoryWindowMaxSpan:     15 * time.Minute,
		MemoryWorkerEnabled:     false, // rounds run only when the test calls Tick
		OSSPresignTTL:           10 * time.Minute,
		AssetWorkers:            1,
		OrganizeWorkers:         1,
	}
	app := server.NewApp(cfg, pool, newMemOSS(), nil)
	defer app.Close()
	ts := httptest.NewServer(app.Router)
	defer ts.Close()

	doJSON := func(method, path, token string, body any) (int, map[string]any) {
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, ts.URL+path, rdr)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s failed: %v", method, path, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	_, login := doJSON("POST", "/api/v1/auth/dev-login", "", map[string]any{"email": "alice@company.com", "display_name": "Alice"})
	token := login["tokens"].(map[string]any)["access_token"].(string)

	shanghai, _ := time.LoadLocation("Asia/Shanghai")
	at := func(s string) time.Time {
		tm, err := time.ParseInLocation("2006-01-02 15:04", s, shanghai)
		if err != nil {
			t.Fatalf("bad time %q: %v", s, err)
		}
		return tm
	}
	const day = "2026-03-10"

	// The day's activity: an item in an invite-only project shared with Bob, dated that day.
	_, bobLogin := doJSON("POST", "/api/v1/auth/dev-login", "", map[string]any{"email": "bob@company.com", "display_name": "Bob"})
	bobID := bobLogin["user"].(map[string]any)["id"].(string)
	code, proj := doJSON("POST", "/api/v1/projects", token, map[string]any{"name": "Rollout", "key": "RO", "visibility": "invite_only"})
	if code != 201 && code != 200 {
		t.Fatalf("create project failed: %d %v", code, proj)
	}
	projID := proj["project"].(map[string]any)["id"].(string)
	if code, resp := doJSON("PATCH", "/api/v1/projects/"+projID, token, map[string]any{"daily_report_enabled": true}); code != 200 {
		t.Fatalf("turn on daily report: %d %v", code, resp)
	}
	if code, resp := doJSON("PUT", "/api/v1/projects/"+projID+"/shares", token, map[string]any{"target_user_id": bobID, "permission": "read"}); code != 200 {
		t.Fatalf("share project failed: %d %v", code, resp)
	}
	code, item := doJSON("POST", "/api/v1/items", token, map[string]any{
		"project_id": projID, "title": "灰度发布推进到 20%", "kind": "task", "state": "in_progress",
	})
	if code != 201 && code != 200 {
		t.Fatalf("create item failed: %d %v", code, item)
	}
	// Fixture: date the item to that day (there is no API to backdate an edit).
	if _, err := pool.Exec(ctx, `UPDATE items SET updated_at = $2 WHERE id = $1`,
		item["item"].(map[string]any)["id"], at(day+" 10:00")); err != nil {
		t.Fatalf("backdate item: %v", err)
	}
	projBank := "project_" + projID

	// reportOf returns the project's report for date ({"status": "none"} when there is none).
	reportOf := func(date string) map[string]any {
		code, resp := doJSON("GET", "/api/v1/reports/daily?date="+date+"&project_id="+projID, token, nil)
		if code != 200 {
			t.Fatalf("GET report %s failed: %d %v", date, code, resp)
		}
		for _, p := range resp["report"].(map[string]any)["projects"].([]any) {
			for _, d := range p.(map[string]any)["days"].([]any) {
				return d.(map[string]any)
			}
		}
		return map[string]any{"status": "none"}
	}

	if st := reportOf(day)["status"]; st != "none" {
		t.Fatalf("no round has run yet, want no report, got %v", st)
	}

	// A round during the day writes the day's report without finalizing it.
	if err := app.Scheduler.Tick(ctx, at(day+" 10:30")); err != nil {
		t.Fatalf("Tick 10:30 failed: %v", err)
	}
	rpt := reportOf(day)
	if rpt["status"] != "updating" || !strings.Contains(rpt["content_md"].(string), "灰度发布") {
		t.Fatalf("after the 10:30 round want an updating report with the dictation, got %v", rpt)
	}

	// The next day, before the finalize hour, the report stays open.
	if err := app.Scheduler.Tick(ctx, at("2026-03-11 01:59")); err != nil {
		t.Fatalf("Tick 01:59 failed: %v", err)
	}
	if st := reportOf(day)["status"]; st != "updating" {
		t.Fatalf("before 02:00 want yesterday's report still updating, got %v", st)
	}
	if mockHS.HasDoc(projBank, "daily_report:"+day) {
		t.Fatalf("report must not reach Hindsight before it is finalized")
	}

	// The first round at 02:00 finalizes yesterday's report and writes it to memory.
	if err := app.Scheduler.Tick(ctx, at("2026-03-11 02:00")); err != nil {
		t.Fatalf("Tick 02:00 failed: %v", err)
	}
	if st := reportOf(day)["status"]; st != "finalized" {
		t.Fatalf("after the 02:00 round want yesterday's report finalized, got %v", st)
	}
	if !mockHS.HasDoc(projBank, "daily_report:"+day) {
		t.Fatalf("expected finalized report daily_report:%s in Hindsight", day)
	}
}
