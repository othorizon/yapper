package server_test

import (
	"context"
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
	"github.com/blurt/team-server/internal/server"
)

// camelTerm is what the fake extractor treats as a domain term: a CamelCase word
// such as "NebulaSync".
var camelTerm = regexp.MustCompile(`\b[A-Z][a-z]+(?:[A-Z][a-z]+)+\b`)

// fakeVocabTerms returns every CamelCase word in the snippet lines of a prompt.
func fakeVocabTerms(prompt string) []map[string]any {
	seen := map[string]bool{}
	out := []map[string]any{}
	for _, m := range snippetLine.FindAllStringSubmatch(prompt, -1) {
		for _, term := range camelTerm.FindAllString(m[2], -1) {
			if !seen[term] {
				seen[term] = true
				out = append(out, map[string]any{"term": term, "sounds_like": []string{strings.ToLower(term)}})
			}
		}
	}
	return out
}

// newTeamVocabEnv is a team server whose mock DashScope keeps snippets that name
// a ticket ("PROJ-…") as work and offers every CamelCase word as a vocabulary
// candidate, both from the project work filter and from the personal-only
// vocabulary pass.
func newTeamVocabEnv(t *testing.T, capture ...func([]byte)) *dictEnv {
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
		for _, observe := range capture {
			observe(raw)
		}
		var req struct {
			Messages []struct {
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
		content := "## 日报\n- 无"
		switch {
		case strings.Contains(string(raw), "work_items"):
			var filtered map[string]any
			_ = json.Unmarshal([]byte(fakeWorkFilter(prompt.String())), &filtered)
			filtered["vocab"] = fakeVocabTerms(prompt.String())
			b, _ := json.Marshal(filtered)
			content = string(b)
		case strings.Contains(string(raw), "recognition vocabulary"):
			b, _ := json.Marshal(map[string]any{"vocab": fakeVocabTerms(prompt.String())})
			content = string(b)
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "multimodal-generation") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": map[string]any{"text": content},
				"usage":  map[string]any{"seconds": 1},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": content}}},
			"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
	}))
	t.Cleanup(dash.Close)

	cfg := &config.Config{
		Port:                    8080,
		PublicBaseURL:           "http://127.0.0.1:8080",
		JWTSigningKey:           "test-jwt-secret-team-vocab",
		EncryptionKey:           "test-enc-secret-team-vocab",
		InitialAdminEmails:      map[string]struct{}{"admin@company.com": {}},
		DevLocalAuth:            true,
		AccessTokenTTL:          15 * time.Minute,
		RefreshTokenTTL:         30 * 24 * time.Hour,
		DesktopCodeTTL:          60 * time.Second,
		HandoffTokenTTL:         24 * time.Hour,
		DefaultTokenLimit:       50_000_000,
		DefaultASRSecondsLimit:  360_000,
		DashScopeBaseURL:        dash.URL,
		DashScopeAPIKey:         "sk-team-vocab-test",
		DefaultASRModel:         "qwen3-asr-flash",
		DefaultTextModel:        "deepseek-v4.1-flash",
		DefaultVisionModel:      "qwen3.6-flash",
		DefaultEmbeddingModel:   "text-embedding-v3",
		HindsightBaseURL:        hs.srv.URL,
		HindsightInternalToken:  "blt_int_team_vocab",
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
	t.Cleanup(app.Close)
	ts := httptest.NewServer(app.Router)
	t.Cleanup(ts.Close)
	return &dictEnv{visEnv: &visEnv{t: t, ts: ts, app: app}, hs: hs}
}

// syncedVocab returns who's merged vocabulary from the sync endpoint, term → source.
func (e *dictEnv) syncedVocab(who visMember, upload ...map[string]any) map[string]string {
	e.t.Helper()
	terms := []any{}
	for _, u := range upload {
		terms = append(terms, u)
	}
	code, resp := e.do("POST", "/api/v1/vocab/sync", who.token, map[string]any{"terms": terms})
	if code != 200 {
		e.t.Fatalf("vocab sync failed: %d %v", code, resp)
	}
	out := map[string]string{}
	for _, raw := range resp["terms"].([]any) {
		term := raw.(map[string]any)
		out[term["term"].(string)] = term["source"].(string)
	}
	return out
}

func (e *dictEnv) tick(at time.Time) {
	e.t.Helper()
	if err := e.app.Scheduler.Tick(context.Background(), at); err != nil {
		e.t.Fatalf("Tick at %s failed: %v", at, err)
	}
}

func wantTerms(t *testing.T, who string, got map[string]string, want map[string]string) {
	t.Helper()
	for term, source := range want {
		if source == "" {
			if s, ok := got[term]; ok {
				t.Errorf("%s: %q should not be in the vocabulary, got source %q", who, term, s)
			}
			continue
		}
		if got[term] != source {
			t.Errorf("%s: %q source = %q, want %q (vocabulary %v)", who, term, got[term], source, got)
		}
	}
}

// TestTeamVocabComesOnlyFromPublicProjects: team terms are learned only from
// work kept in public projects and remember which projects they came from; the
// nightly round drops a term once none of its projects is public, and keeps one
// another public project still backs. Personal vocabulary is not affected.
func TestTeamVocabComesOnlyFromPublicProjects(t *testing.T) {
	e := newTeamVocabEnv(t)
	alice := e.login("alice@company.com", "Alice")
	bob := e.login("bob@company.com", "Bob")
	carol := e.login("carol@company.com", "Carol")

	apollo := e.createProject(alice, map[string]any{"name": "ApolloDeck", "visibility": "public"})["id"].(string)
	gemini := e.createProject(bob, map[string]any{"name": "GeminiBoard", "visibility": "public"})["id"].(string)
	vault := e.createProject(alice, map[string]any{"name": "VaultRoom", "visibility": "invite_only"})["id"].(string)
	e.invite(alice, vault, bob, "write")

	day := time.Date(2026, 6, 1, 2, 0, 0, 0, time.UTC) // 10:00 in Asia/Shanghai
	// Two members say each term, so it is promoted to the team list.
	e.finalize(alice, "a-1", "修复 PROJ-1 的 NebulaSync 和 QuasarLink 超时", apollo, day)
	e.finalize(bob, "b-1", "跟进 PROJ-2 NebulaSync 重试", apollo, day.Add(time.Minute))
	e.finalize(bob, "b-2", "PROJ-3 的 QuasarLink 也接上了", gemini, day.Add(2*time.Minute))
	// The same in an invite-only project never reaches the team list.
	e.finalize(alice, "a-2", "PROJ-4 SecretOrbit 方案评审", vault, day.Add(3*time.Minute))
	e.finalize(bob, "b-3", "PROJ-5 SecretOrbit 压测", vault, day.Add(4*time.Minute))
	e.processEpisodes()
	if err := e.app.Vocab.RunMiningCycle(context.Background()); err != nil {
		t.Fatalf("RunMiningCycle: %v", err)
	}
	e.tick(day.Add(30 * time.Minute))

	wantTerms(t, "carol before", e.syncedVocab(carol), map[string]string{
		"NebulaSync":  "team",
		"QuasarLink":  "team",
		"ApolloDeck":  "team",
		"GeminiBoard": "team",
		"SecretOrbit": "",
		"VaultRoom":   "",
	})
	wantTerms(t, "bob before", e.syncedVocab(bob), map[string]string{"SecretOrbit": "auto"})

	// Apollo goes private. The team list changes in the next nightly round, not right away.
	if c, r := e.do("PATCH", "/api/v1/projects/"+apollo, alice.token, map[string]any{"visibility": "private"}); c != 200 {
		t.Fatalf("make Apollo private: %d %v", c, r)
	}
	e.tick(day.Add(90 * time.Minute))
	wantTerms(t, "carol same day", e.syncedVocab(carol), map[string]string{"NebulaSync": "team"})

	nextNight := time.Date(2026, 6, 1, 18, 0, 0, 0, time.UTC) // 02:00 on June 2 in Asia/Shanghai
	e.tick(nextNight)
	wantTerms(t, "carol next day", e.syncedVocab(carol), map[string]string{
		"NebulaSync":  "",     // only Apollo backed it
		"ApolloDeck":  "",     // Apollo's own name
		"QuasarLink":  "team", // Gemini is still public
		"GeminiBoard": "team",
	})
	// Personal vocabulary does not follow project visibility.
	wantTerms(t, "alice next day", e.syncedVocab(alice), map[string]string{"NebulaSync": "auto", "SecretOrbit": "auto"})
	// A member's tombstone still wins over the team list.
	wantTerms(t, "carol tombstone", e.syncedVocab(carol, map[string]any{"term": "QuasarLink", "source": "team", "state": "removed"}),
		map[string]string{"QuasarLink": ""})
	e.tick(nextNight.Add(24 * time.Hour))
	wantTerms(t, "carol after tombstone", e.syncedVocab(carol), map[string]string{"QuasarLink": ""})
	wantTerms(t, "bob after tombstone", e.syncedVocab(bob), map[string]string{"QuasarLink": "team"})
}

// TestPersonalVocabLearnsFromAllDictations: unassigned dictations and snippets
// the work filter left out still teach the speaker's own vocabulary, but never
// reach the team list, even when two members say the same term.
func TestPersonalVocabLearnsFromAllDictations(t *testing.T) {
	e := newTeamVocabEnv(t)
	alice := e.login("alice@company.com", "Alice")
	bob := e.login("bob@company.com", "Bob")
	carol := e.login("carol@company.com", "Carol")
	open := e.createProject(alice, map[string]any{"name": "OpenYard", "visibility": "public"})["id"].(string)

	day := time.Date(2026, 6, 1, 2, 0, 0, 0, time.UTC)
	e.finalize(alice, "a-1", "周末去 HarborCafe 喝咖啡", nil, day)
	e.finalize(bob, "b-1", "HarborCafe 的拿铁不错", nil, day.Add(time.Minute))
	// Said in a public project but left out by the work filter (no ticket): personal only.
	e.finalize(alice, "a-2", "晚上和 MaplePark 的朋友吃饭", open, day.Add(2*time.Minute))
	e.finalize(bob, "b-2", "MaplePark 那边下雨了", open, day.Add(3*time.Minute))
	e.processEpisodes()
	e.tick(day.Add(30 * time.Minute))

	wantTerms(t, "alice", e.syncedVocab(alice), map[string]string{"HarborCafe": "auto", "MaplePark": "auto"})
	wantTerms(t, "bob", e.syncedVocab(bob), map[string]string{"HarborCafe": "auto", "MaplePark": "auto"})
	wantTerms(t, "carol", e.syncedVocab(carol), map[string]string{"HarborCafe": "", "MaplePark": ""})
}

func TestMemberRestoresHiddenTeamWord(t *testing.T) {
	e := newTeamVocabEnv(t)
	admin := e.login("admin@company.com", "Admin")
	alice := e.login("alice@company.com", "Alice")
	bob := e.login("bob@company.com", "Bob")
	created, data := e.do("POST", "/api/v1/admin/vocab/team", admin.token, map[string]any{"term": "Lookee", "sounds_like": []string{"lucky"}})
	if created != 201 {
		t.Fatal(created, data)
	}
	id := data["term"].(map[string]any)["id"].(string)
	hidden := map[string]any{"term": "lookee", "source": "learned", "state": "rejected"}
	e.syncedVocab(alice, hidden)
	list := func(member visMember, count int) {
		t.Helper()
		code, res := e.do("GET", "/api/v1/vocab/hidden", member.token, nil)
		if code != 200 {
			t.Fatal(code, res)
		}
		words := res["terms"].([]any)
		if len(words) != count || count == 1 && words[0].(map[string]any)["term"] != "Lookee" {
			t.Fatal(words)
		}
	}
	restore := func(member visMember) {
		t.Helper()
		code, res := e.do("POST", "/api/v1/vocab/hidden/"+id+"/restore", member.token, nil)
		if code != 200 {
			t.Fatal(code, res)
		}
	}
	list(bob, 0)
	restore(bob)
	list(alice, 1)
	restore(alice)
	restore(alice)
	list(alice, 0)
	// An old device still sends its rejected lowercase spelling on every sync.
	code, res := e.do("POST", "/api/v1/vocab/sync", alice.token, map[string]any{"terms": []any{hidden}})
	if code != 200 {
		t.Fatal(code, res)
	}
	words := res["terms"].([]any)
	if len(words) != 1 {
		t.Fatal(res)
	}
	word := words[0].(map[string]any)
	if word["term"] != "Lookee" || word["scope"] != "team" || word["restore_revision"] != float64(1) {
		t.Fatal(word)
	}
	// A local correction waiting for review must not displace the restored team spelling.
	wantTerms(t, "restored", e.syncedVocab(alice, map[string]any{"term": "lookee", "source": "learned", "state": "suggested"}), map[string]string{"Lookee": "manual"})
	hidden["restore_revision"] = word["restore_revision"]
	e.syncedVocab(alice, hidden)
	list(alice, 1)
	// Metadata from a stale active copy cannot undo an intentional hide.
	e.syncedVocab(alice, map[string]any{"term": "Lookee", "source": "team", "state": "active", "hits": 3})
	list(alice, 1)
	restore(alice)
	wantTerms(t, "second restore", e.syncedVocab(alice, hidden), map[string]string{"Lookee": "manual"})
	wantTerms(t, "personal spelling", e.syncedVocab(alice, map[string]any{"term": "LOOKee", "source": "manual", "state": "active"}), map[string]string{"LOOKee": "manual"})
}
