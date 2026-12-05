package server_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/blurt/team-server/internal/config"
	"github.com/blurt/team-server/internal/db"
	"github.com/blurt/team-server/internal/memory"
	"github.com/blurt/team-server/internal/server"
)

// dictEnv is a team server with a mock Hindsight and a mock DashScope whose
// work filter keeps a snippet only when its text names a ticket ("PROJ-…").
type dictEnv struct {
	*visEnv
	hs *mockHindsightServer
}

// fakeWorkFilter answers the work-signal prompt: every snippet whose text
// contains a ticket code is work, summarised as "工作摘要：<ticket>"; the rest
// is left out (filtered as non-work).
var (
	snippetLine = regexp.MustCompile(`take_id=(\S+) \|[^\n]*text=([^\n]*)`)
	ticketCode  = regexp.MustCompile(`PROJ-\d+`)
)

func fakeWorkFilter(prompt string) string {
	type wi struct {
		TakeID  string `json:"take_id"`
		Summary string `json:"summary"`
	}
	items := []wi{}
	for _, m := range snippetLine.FindAllStringSubmatch(prompt, -1) {
		if code := ticketCode.FindString(m[2]); code != "" {
			items = append(items, wi{TakeID: m[1], Summary: "工作摘要：" + code})
		}
	}
	b, _ := json.Marshal(map[string]any{"work_items": items, "vocab": []any{}})
	return string(b)
}

func newDictationEnv(t *testing.T) *dictEnv {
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

	hs := newMockHindsightServer()
	t.Cleanup(hs.Close)
	dash := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Model    string `json:"model"`
			Messages []struct {
				Content any `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(raw, &req)
		content := "ok"
		switch {
		case strings.Contains(string(raw), "work_items"):
			var prompt strings.Builder
			for _, m := range req.Messages {
				if s, ok := m.Content.(string); ok {
					prompt.WriteString(s + "\n")
				}
			}
			content = fakeWorkFilter(prompt.String())
		case req.Model == "qwen3-asr-flash":
			content = "ASR 识别：修复 PROJ-7 的登录超时"
		default:
			content = "润色：修复 PROJ-7 的登录超时。"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": content}}},
			"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
	}))
	t.Cleanup(dash.Close)

	cfg := &config.Config{
		Port:                    8080,
		PublicBaseURL:           "http://127.0.0.1:8080",
		JWTSigningKey:           "test-jwt-secret-dictation",
		EncryptionKey:           "test-enc-secret-dictation",
		InitialAdminEmails:      map[string]struct{}{"admin@company.com": {}},
		DevLocalAuth:            true,
		AccessTokenTTL:          15 * time.Minute,
		RefreshTokenTTL:         30 * 24 * time.Hour,
		DesktopCodeTTL:          60 * time.Second,
		HandoffTokenTTL:         24 * time.Hour,
		DefaultTokenLimit:       50_000_000,
		DefaultASRSecondsLimit:  360_000,
		DashScopeBaseURL:        dash.URL,
		DashScopeAPIKey:         "sk-dictation-test",
		DefaultASRModel:         "qwen3-asr-flash",
		DefaultTextModel:        "deepseek-v4.1-flash",
		DefaultVisionModel:      "qwen3.6-flash",
		DefaultEmbeddingModel:   "text-embedding-v3",
		HindsightBaseURL:        hs.srv.URL,
		HindsightInternalToken:  "blt_int_dictation",
		TeamTimezone:            "Asia/Shanghai",
		DailyReportFinalizeHour: 2,
		MemoryWindowIdle:        10 * time.Minute,
		MemoryWindowMaxSpan:     15 * time.Minute,
		MemoryWorkerEnabled:     false,
		OSSPresignTTL:           10 * time.Minute,
		AssetWorkers:            1,
		OrganizeWorkers:         1,
	}
	app := server.NewApp(cfg, pool, newMemOSS(), nil)
	t.Cleanup(app.Close)
	ts := httptest.NewServer(app.Router)
	t.Cleanup(ts.Close)
	return &dictEnv{visEnv: &visEnv{t: t, ts: ts, app: app}, hs: hs}
}

// doWithHeaders is do() plus extra request headers.
func (e *dictEnv) doWithHeaders(method, path, token string, body any, headers map[string]string) (int, map[string]any) {
	e.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, e.ts.URL+path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s failed: %v", method, path, err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (e *dictEnv) finalize(who visMember, takeID, text string, projectID any, at time.Time) {
	e.t.Helper()
	body := map[string]any{
		"take_id":       takeID,
		"source_type":   "dictation",
		"raw_text":      text,
		"polished_text": text,
		"app_name":      "Cursor",
		"timestamp":     at.UTC().Format(time.RFC3339),
	}
	if projectID != nil {
		body["project_id"] = projectID
	}
	code, resp := e.do("POST", "/api/v1/assets/voice/finalize", who.token, body)
	if code != 200 {
		e.t.Fatalf("finalize %s failed: %d %v", takeID, code, resp)
	}
}

// dictations returns who's dictation history keyed by take id.
func (e *dictEnv) dictations(who visMember) map[string]map[string]any {
	e.t.Helper()
	code, resp := e.do("GET", "/api/v1/assets/voice?source_type=dictation", who.token, nil)
	if code != 200 {
		e.t.Fatalf("list dictations failed: %d %v", code, resp)
	}
	out := map[string]map[string]any{}
	for _, raw := range resp["assets"].([]any) {
		row := raw.(map[string]any)
		out[row["take_id"].(string)] = row
	}
	return out
}

func (e *dictEnv) processEpisodes() {
	e.t.Helper()
	if err := e.app.Memory.ProcessPendingEpisodes(context.Background(), true); err != nil {
		e.t.Fatalf("ProcessPendingEpisodes failed: %v", err)
	}
}

func wantLanding(t *testing.T, row map[string]any, projectID, projectName, status string) {
	t.Helper()
	if row == nil {
		t.Fatalf("dictation missing from history")
	}
	gotPID, _ := row["project_id"].(string)
	gotName, _ := row["project_name"].(string)
	if gotPID != projectID || gotName != projectName || row["project_memory_status"] != status {
		t.Fatalf("want project_id=%q project_name=%q status=%q, got project_id=%v project_name=%v status=%v",
			projectID, projectName, status, row["project_id"], row["project_name"], row["project_memory_status"])
	}
}

// TestDictationLandsInTheCurrentProjectOnlyWithWriteAccess: a finalized
// dictation goes into the project the client names when the speaker can write
// there, and to Unassigned otherwise. It is never refused.
func TestDictationLandsInTheCurrentProjectOnlyWithWriteAccess(t *testing.T) {
	e := newDictationEnv(t)
	owner := e.login("owner@company.com", "Owner")
	bob := e.login("bob@company.com", "Bob")

	writable := e.createProject(owner, map[string]any{"name": "Gateway", "visibility": "invite_only"})["id"].(string)
	readOnly := e.createProject(owner, map[string]any{"name": "Billing", "visibility": "invite_only"})["id"].(string)
	private := e.createProject(owner, map[string]any{"name": "Owner Only", "visibility": "private"})["id"].(string)
	e.invite(owner, writable, bob, "write")
	e.invite(owner, readOnly, bob, "read")

	now := time.Now().UTC()
	e.finalize(bob, "take-writable", "修复 PROJ-1", writable, now)
	e.finalize(bob, "take-read-only", "修复 PROJ-2", readOnly, now.Add(time.Second))
	e.finalize(bob, "take-no-access", "修复 PROJ-3", private, now.Add(2*time.Second))
	e.finalize(bob, "take-missing", "修复 PROJ-4", "01NOPROJECTWITHTHISID0000", now.Add(3*time.Second))
	e.finalize(bob, "take-unassigned", "修复 PROJ-5", nil, now.Add(4*time.Second))

	got := e.dictations(bob)
	wantLanding(t, got["take-writable"], writable, "Gateway", "pending")
	wantLanding(t, got["take-read-only"], "", "", "unassigned")
	wantLanding(t, got["take-no-access"], "", "", "unassigned")
	wantLanding(t, got["take-missing"], "", "", "unassigned")
	wantLanding(t, got["take-unassigned"], "", "", "unassigned")

	// A later edit of the transcript (no project_id) keeps the project.
	code, _ := e.do("POST", "/api/v1/assets/voice/finalize", bob.token, map[string]any{"take_id": "take-writable", "corrected_text": "修复 PROJ-1 的超时"})
	if code != 200 {
		t.Fatalf("edit finalize failed: %d", code)
	}
	wantLanding(t, e.dictations(bob)["take-writable"], writable, "Gateway", "pending")
}

// waitForDictation polls who's history until takeID shows up (proxy archival is async).
func (e *dictEnv) waitForDictation(who visMember, takeID string, done func(map[string]any) bool) map[string]any {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		row := e.dictations(who)[takeID]
		if row != nil && done(row) {
			return row
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("dictation %s did not settle, last seen %v", takeID, row)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestProxiedTakesCarryTheProjectHeader: ASR and polish requests name the take's
// project in a header; the archived take lands there without the client waiting.
func TestProxiedTakesCarryTheProjectHeader(t *testing.T) {
	e := newDictationEnv(t)
	owner := e.login("owner@company.com", "Owner")
	bob := e.login("bob@company.com", "Bob")
	public := e.createProject(owner, map[string]any{"name": "Everyone", "visibility": "public"})["id"].(string)
	private := e.createProject(owner, map[string]any{"name": "Owner Only", "visibility": "private"})["id"].(string)

	wav := "data:audio/wav;base64," + base64.StdEncoding.EncodeToString(testWAVBytes())
	asr := func(takeID, header, projectID string) {
		code, resp := e.doWithHeaders("POST", "/api/v1/proxy/asr/chat/completions", bob.token, map[string]any{
			"model": "qwen3-asr-flash",
			"messages": []map[string]any{
				{"role": "user", "content": []map[string]any{{"type": "input_audio", "input_audio": map[string]string{"data": wav}}}},
			},
		}, map[string]string{"X-Blurt-Take-Id": takeID, "X-Blurt-Source-Type": "dictation", header: projectID})
		if code != 200 {
			t.Fatalf("ASR proxy failed: %d %v", code, resp)
		}
	}
	polish := func(takeID, header, projectID string) {
		code, resp := e.doWithHeaders("POST", "/api/v1/proxy/chat/completions", bob.token, map[string]any{
			"model":    "deepseek-v4.1-flash",
			"messages": []map[string]any{{"role": "user", "content": "修复 PROJ-7 的登录超时"}},
		}, map[string]string{"X-Yapper-Take-Id": takeID, "X-Yapper-Stage": "final", header: projectID})
		if code != 200 {
			t.Fatalf("polish proxy failed: %d %v", code, resp)
		}
	}

	asr("take-asr-public", "X-Blurt-Project-Id", public)
	polish("take-polish-public", "X-Yapper-Project-Id", public)
	asr("take-asr-private", "X-Blurt-Project-Id", private)

	settled := func(row map[string]any) bool { return row["polished_text"] != "" || row["raw_text"] != "" }
	wantLanding(t, e.waitForDictation(bob, "take-asr-public", settled), public, "Everyone", "pending")
	wantLanding(t, e.waitForDictation(bob, "take-polish-public", settled), public, "Everyone", "pending")
	wantLanding(t, e.waitForDictation(bob, "take-asr-private", settled), "", "", "unassigned")
}

// projectDocs returns what the mock Hindsight holds in a project's bank.
func (e *dictEnv) projectDocs(projectID string) []memory.DocumentItem {
	e.hs.mu.Lock()
	defer e.hs.mu.Unlock()
	var out []memory.DocumentItem
	for _, d := range e.hs.docs["project_"+projectID] {
		out = append(out, d)
	}
	return out
}

func hasTag(d memory.DocumentItem, tag string) bool {
	for _, t := range d.Tags {
		if t == tag {
			return true
		}
	}
	return false
}

// TestProjectDictationsReachProjectMemoryOnlyAsFilteredWorkContent: takes filed
// in a project are cut into episodes per (member, project); the work filter's
// summaries go to that project's bank, non-work takes are marked
// filtered_non_work, and the speaker's own text never reaches the project bank.
func TestProjectDictationsReachProjectMemoryOnlyAsFilteredWorkContent(t *testing.T) {
	e := newDictationEnv(t)
	owner := e.login("owner@company.com", "Owner")
	bob := e.login("bob@company.com", "Bob")
	carol := e.login("carol@company.com", "Carol")
	gateway := e.createProject(owner, map[string]any{"name": "Gateway", "visibility": "public"})["id"].(string)
	billing := e.createProject(owner, map[string]any{"name": "Billing", "visibility": "public"})["id"].(string)

	t0 := time.Now().UTC().Add(-time.Hour)
	longBillingTake := "跟进 PROJ-12 的对账脚本。" + strings.Repeat("账单明细逐行核对。", 400)
	e.finalize(bob, "bob-gw-1", "修复 PROJ-11 的登录超时，顺便说一句周末去钓鱼", gateway, t0)
	e.finalize(bob, "bob-billing", longBillingTake, billing, t0.Add(time.Minute))
	e.finalize(bob, "bob-gw-2", "今晚吃火锅吗", gateway, t0.Add(2*time.Minute))
	e.finalize(bob, "bob-gw-3", "PROJ-14 的 PR 已经合了", gateway, t0.Add(3*time.Minute))
	e.finalize(bob, "bob-unassigned", "PROJ-13 私下记一下", nil, t0.Add(4*time.Minute))
	e.finalize(carol, "carol-gw", "PROJ-15 回归通过", gateway, t0.Add(5*time.Minute))
	e.processEpisodes()

	got := e.dictations(bob)
	wantLanding(t, got["bob-gw-1"], gateway, "Gateway", "included")
	wantLanding(t, got["bob-gw-2"], gateway, "Gateway", "filtered_non_work")
	wantLanding(t, got["bob-gw-3"], gateway, "Gateway", "included")
	wantLanding(t, got["bob-billing"], billing, "Billing", "included")
	wantLanding(t, got["bob-unassigned"], "", "", "unassigned")
	if got["bob-gw-1"]["project_summary"] != "工作摘要：PROJ-11" {
		t.Fatalf("history should show the filtered summary, got %v", got["bob-gw-1"]["project_summary"])
	}
	if s, _ := got["bob-gw-2"]["project_summary"].(string); s != "" {
		t.Fatalf("a filtered take has no summary, got %q", s)
	}

	// Gateway: one episode per member, holding only the filter's summaries.
	gwDocs := e.projectDocs(gateway)
	if len(gwDocs) != 2 {
		t.Fatalf("want one Gateway episode for Bob and one for Carol, got %d: %v", len(gwDocs), gwDocs)
	}
	for _, d := range gwDocs {
		if !hasTag(d, "project:"+gateway) {
			t.Fatalf("project doc without its project tag: %v", d.Tags)
		}
		for _, leaked := range []string{"钓鱼", "火锅", "登录超时", "PROJ-12", "PROJ-13", "账单"} {
			if strings.Contains(d.Content, leaked) {
				t.Fatalf("Gateway bank received %q, which is not filtered work content of this project: %q", leaked, d.Content)
			}
		}
		switch {
		case hasTag(d, "author:"+bob.id):
			if !strings.Contains(d.Content, "工作摘要：PROJ-11") || !strings.Contains(d.Content, "工作摘要：PROJ-14") {
				t.Fatalf("Bob's Gateway episode should hold both his work takes, got %q", d.Content)
			}
		case hasTag(d, "author:"+carol.id):
			if !strings.Contains(d.Content, "工作摘要：PROJ-15") || strings.Contains(d.Content, "PROJ-11") {
				t.Fatalf("Carol's Gateway episode should hold only her take, got %q", d.Content)
			}
		default:
			t.Fatalf("project doc without an author tag: %v", d.Tags)
		}
	}
	billingDocs := e.projectDocs(billing)
	if len(billingDocs) != 1 || !strings.Contains(billingDocs[0].Content, "工作摘要：PROJ-12") || strings.Contains(billingDocs[0].Content, "账单明细") {
		t.Fatalf("Billing bank should hold only the filtered summary of Bob's billing take, got %v", billingDocs)
	}

	// The speaker's personal bank keeps the full text, tagged with where it was filed.
	personal := e.hs.docs["user_"+bob.id]
	var sawGatewayTag, sawUnassignedTag bool
	for _, d := range personal {
		sawGatewayTag = sawGatewayTag || hasTag(d, "project:"+gateway)
		sawUnassignedTag = sawUnassignedTag || hasTag(d, "project:unassigned")
	}
	if !sawGatewayTag || !sawUnassignedTag {
		t.Fatalf("personal episodes should carry project:<pid> / project:unassigned tags, got %v", personal)
	}
}

// TestWideningAProjectCountsItsDictations: the "N entries will be visible to
// more people" count includes dictations whose work content readers can see,
// not the ones the filter left out.
func TestWideningAProjectCountsItsDictations(t *testing.T) {
	e := newDictationEnv(t)
	owner := e.login("owner@company.com", "Owner")
	pid := e.createProject(owner, map[string]any{"name": "Solo", "visibility": "private"})["id"].(string)
	now := time.Now().UTC().Add(-time.Hour)
	e.finalize(owner, "solo-work", "PROJ-21 排查完毕", pid, now)
	e.finalize(owner, "solo-chat", "周末去爬山", pid, now.Add(time.Minute))
	e.processEpisodes()
	e.finalize(owner, "solo-pending", "PROJ-22 开始做", pid, now.Add(2*time.Minute))
	e.finalize(owner, "solo-elsewhere", "PROJ-23", nil, now.Add(3*time.Minute))
	if _, id := e.createItem(owner, pid, "an item"); id == "" {
		t.Fatalf("create item failed")
	}

	code, resp := e.do("PATCH", "/api/v1/projects/"+pid, owner.token, map[string]any{"visibility": "public"})
	if code != 409 || resp["code"] != "confirm_required" {
		t.Fatalf("widen without confirm: want 409 confirm_required, got %d %v", code, resp)
	}
	if resp["affected"] != float64(3) {
		t.Fatalf("affected = %v, want 3 (the item, the included and the pending dictation)", resp["affected"])
	}
}

// TestProjectDictationTextAndAudioStayTheSpeakers: filing a take into a public
// project shares only its filtered work content; the project owner sees neither
// the take in their history nor its audio.
func TestProjectDictationTextAndAudioStayTheSpeakers(t *testing.T) {
	e := newDictationEnv(t)
	owner := e.login("owner@company.com", "Owner")
	bob := e.login("bob@company.com", "Bob")
	pid := e.createProject(owner, map[string]any{"name": "Everyone", "visibility": "public"})["id"].(string)
	code, resp := e.do("POST", "/api/v1/assets/voice/finalize", bob.token, map[string]any{
		"take_id": "bob-audio", "raw_text": "PROJ-31 复现了", "project_id": pid,
		"audio_path": "users/" + bob.id + "/asr-audio/2026/12/05/bob-audio.wav",
	})
	if code != 200 {
		t.Fatalf("finalize failed: %d %v", code, resp)
	}
	if code, _ := e.do("GET", "/api/v1/assets/voice/bob-audio/audio-url", bob.token, nil); code != 200 {
		t.Fatalf("the speaker should get their audio, got %d", code)
	}
	if code, _ := e.do("GET", "/api/v1/assets/voice/bob-audio/audio-url", owner.token, nil); code == 200 {
		t.Fatalf("the project owner must not get a member's audio")
	}
	if _, ok := e.dictations(owner)["bob-audio"]; ok {
		t.Fatalf("the project owner must not see a member's dictation in their history")
	}
}
