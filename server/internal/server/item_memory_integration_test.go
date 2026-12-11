package server_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/blurt/team-server/internal/config"
	"github.com/blurt/team-server/internal/db"
	"github.com/blurt/team-server/internal/server"
)

// memEnv is a running team server with a mock Hindsight, driven over HTTP and MCP.
// Background workers are off: queued item syncs run when the test calls flush.
type memEnv struct {
	*visEnv
	hs *mockHindsightServer
}

func newItemMemoryEnv(t *testing.T) *memEnv { return newMemEnv(t, true) }

// newMemEnv starts the server with the mock Hindsight configured, or with no
// memory engine at all when withHindsight is false.
func newMemEnv(t *testing.T, withHindsight bool) *memEnv {
	t.Helper()
	dbURL := testDatabaseURL(t)
	ctx := context.Background()
	pool, err := db.Connect(ctx, dbURL)
	if err != nil {
		t.Skipf("PostgreSQL not reachable at %s (%v); start via `docker compose up -d postgres`", dbURL, err)
	}
	t.Cleanup(pool.Close)
	_, _ = pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}
	hs := newMockHindsightServer()
	t.Cleanup(hs.Close)
	cfg := &config.Config{
		Port:                    8080,
		PublicBaseURL:           "http://127.0.0.1:8080",
		JWTSigningKey:           "test-jwt-secret-item-memory",
		EncryptionKey:           "test-enc-secret-item-memory",
		InitialAdminEmails:      map[string]struct{}{"admin@company.com": {}},
		DevLocalAuth:            true,
		AccessTokenTTL:          15 * time.Minute,
		RefreshTokenTTL:         30 * 24 * time.Hour,
		DesktopCodeTTL:          60 * time.Second,
		HandoffTokenTTL:         24 * time.Hour,
		DefaultTokenLimit:       50_000_000,
		DefaultASRSecondsLimit:  360_000,
		DefaultASRModel:         "qwen3-asr-flash",
		DefaultTextModel:        "deepseek-v4.1-flash",
		DefaultVisionModel:      "qwen3.6-flash",
		DefaultEmbeddingModel:   "text-embedding-v3",
		HindsightBaseURL:        hs.srv.URL,
		HindsightInternalToken:  "blt_int_test_token_items",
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
	return &memEnv{visEnv: &visEnv{t: t, ts: ts, app: app}, hs: hs}
}

// tick runs one scheduler round now (it consumes move and delete events).
func (e *memEnv) tick() {
	e.t.Helper()
	if err := e.app.Scheduler.Tick(context.Background(), time.Now()); err != nil {
		e.t.Fatalf("Tick: %v", err)
	}
}

// flush runs the item syncs that requests queued.
func (e *memEnv) flush() {
	e.t.Helper()
	if err := e.app.Memory.FlushItemSyncs(context.Background()); err != nil {
		e.t.Fatalf("flush item syncs: %v", err)
	}
}

func (e *memEnv) mcpToken(m visMember) string {
	e.t.Helper()
	code, resp := e.do("POST", "/api/v1/auth/mcp-tokens", m.token, map[string]any{"name": "agent-" + m.id})
	if code != 200 && code != 201 {
		e.t.Fatalf("mint mcp token: %d %v", code, resp)
	}
	return resp["token"].(string)
}

// recall calls recall_memory over MCP and returns which of words appear in the
// recalled facts (sorted), or ok=false when the tool reported an error.
func (e *memEnv) recall(mcpTok string, args map[string]any, words ...string) (found []string, ok bool) {
	e.t.Helper()
	if _, has := args["query"]; !has {
		args["query"] = "what is going on"
	}
	code, resp := e.do("POST", "/mcp", mcpTok, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "recall_memory", "arguments": args},
	})
	if code != 200 {
		e.t.Fatalf("mcp recall_memory: %d %v", code, resp)
	}
	result := resp["result"].(map[string]any)
	if result["isError"] == true {
		return nil, false
	}
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	var out struct {
		Facts []struct {
			Text string `json:"text"`
		} `json:"facts"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		e.t.Fatalf("decode recall output %q: %v", text, err)
	}
	found = []string{}
	for _, w := range words {
		for _, f := range out.Facts {
			if strings.Contains(f.Text, w) {
				found = append(found, w)
				break
			}
		}
	}
	sort.Strings(found)
	return found, true
}

func (e *memEnv) createItemIn(who visMember, projectID, title string) string {
	e.t.Helper()
	body := map[string]any{"title": title, "kind": "task"}
	if projectID != "" {
		body["project_id"] = projectID
		body["project_shared"] = true
	}
	code, resp := e.do("POST", "/api/v1/items", who.token, body)
	if code != 201 {
		e.t.Fatalf("create item %q: %d %v", title, code, resp)
	}
	return resp["item"].(map[string]any)["id"].(string)
}

func (e *memEnv) createPrivateItemIn(who visMember, projectID, title string) string {
	e.t.Helper()
	body := map[string]any{"title": title, "kind": "task"}
	if projectID != "" {
		body["project_id"] = projectID
	}
	code, resp := e.do("POST", "/api/v1/items", who.token, body)
	if code != 201 {
		e.t.Fatalf("create private item %q: %d %v", title, code, resp)
	}
	return resp["item"].(map[string]any)["id"].(string)
}

func (e *memEnv) shareItem(owner visMember, itemID string, who visMember) {
	e.t.Helper()
	code, resp := e.do("PUT", "/api/v1/items/"+itemID+"/shares", owner.token, map[string]any{"target_user_id": who.id, "permission": "read"})
	if code != 200 {
		e.t.Fatalf("share item: %d %v", code, resp)
	}
}

// Each item's title carries one code word, so a recall shows which items it reached.
var itemWords = []string{"Apple", "Birch", "Cedar", "Dune", "Ember", "Fjord", "Glacier"}

func sameWords(got []string, want ...string) bool {
	w := append([]string{}, want...)
	sort.Strings(w)
	return slices.Equal(got, w)
}

// TestItemsReachProjectBanksAndRecallFollowsAccess: items land in their owner's
// personal bank and their project's bank; items in Unassigned, private or
// invite-only projects that are directly shared land in shared_items; and
// recall_memory's mine / project / all scopes reach exactly what the caller may read.
func TestItemsReachProjectBanksAndRecallFollowsAccess(t *testing.T) {
	e := newItemMemoryEnv(t)
	olivia := e.login("owner@company.com", "Olivia")
	ivan := e.login("invitee@company.com", "Ivan")
	dora := e.login("direct@company.com", "Dora")
	pat := e.login("other@company.com", "Pat")
	admin := e.login("admin@company.com", "Admin")

	pub := e.createProject(olivia, map[string]any{"name": "Public", "visibility": "public"})["id"].(string)
	inv := e.createProject(olivia, map[string]any{"name": "Invite", "visibility": "invite_only"})["id"].(string)
	priv := e.createProject(olivia, map[string]any{"name": "Private"})["id"].(string)
	e.invite(olivia, inv, ivan, "read")

	apple := e.createItemIn(olivia, pub, "Apple rollout")
	birch := e.createItemIn(olivia, inv, "Birch migration")
	cedar := e.createItemIn(olivia, priv, "Cedar budget")
	dune := e.createItemIn(olivia, "", "Dune errands")
	ember := e.createItemIn(olivia, "", "Ember handover")
	fjord := e.createItemIn(olivia, priv, "Fjord contract")
	glacier := e.createItemIn(olivia, inv, "Glacier review")
	e.shareItem(olivia, ember, dora)
	e.shareItem(olivia, fjord, dora)
	e.shareItem(olivia, glacier, dora)
	e.flush()

	// Where each item landed in Hindsight.
	oliviaBank := "user_" + olivia.id

	// A private (unshared) item in a public project stays only in its owner's personal bank
	// and is never placed into project_<pub> or recalled by teammates.
	hidden := e.createPrivateItemIn(olivia, pub, "Hazel private note")
	e.flush()
	if !e.hs.HasDoc(oliviaBank, "item_"+hidden) {
		t.Errorf("private item %s missing from owner's personal bank", hidden)
	}
	if e.hs.HasDoc("project_"+pub, "item_"+hidden) {
		t.Errorf("private item %s leaked into public project bank", hidden)
	}
	for _, id := range []string{apple, birch, cedar, dune, ember, fjord, glacier} {
		if !e.hs.HasDoc(oliviaBank, "item_"+id) {
			t.Errorf("item %s missing from its owner's personal bank", id)
		}
	}
	for bank, ids := range map[string][]string{
		"project_" + pub:  {apple},
		"project_" + inv:  {birch, glacier},
		"project_" + priv: {cedar, fjord},
		"shared_items":    {ember, fjord, glacier},
	} {
		if n := e.hs.DocCount(bank); n != len(ids) {
			t.Errorf("%s holds %d docs, want %d", bank, n, len(ids))
		}
		for _, id := range ids {
			if !e.hs.HasDoc(bank, "item_"+id) {
				t.Errorf("item %s missing from %s", id, bank)
			}
		}
	}
	appleTags := e.hs.DocTags("project_"+pub, "item_"+apple)
	for _, want := range []string{"project:" + pub, "author:" + olivia.id, "source:item"} {
		if !slices.Contains(appleTags, want) {
			t.Errorf("project bank item tags %v lack %s", appleTags, want)
		}
	}
	emberTags := e.hs.DocTags("shared_items", "item_"+ember)
	for _, want := range []string{"item:" + ember, "author:" + olivia.id, "source:item"} {
		if !slices.Contains(emberTags, want) {
			t.Errorf("shared_items tags %v lack %s", emberTags, want)
		}
	}
	if banks := e.hs.BanksOutside("user_", "project_", "shared_items"); len(banks) != 0 {
		t.Errorf("items reached unexpected banks %v", banks)
	}

	// What each member recalls, per scope.
	toks := map[string]string{}
	for name, m := range map[string]visMember{"olivia": olivia, "ivan": ivan, "dora": dora, "pat": pat, "admin": admin} {
		toks[name] = e.mcpToken(m)
	}
	cases := []struct {
		who   string
		args  map[string]any
		want  []string
		error bool
	}{
		{"olivia", map[string]any{"scope": "mine"}, itemWords, false},
		{"olivia", map[string]any{"scope": "project"}, []string{"Apple", "Birch", "Cedar", "Fjord", "Glacier"}, false},
		{"olivia", map[string]any{"scope": "project", "project_id": priv}, []string{"Cedar", "Fjord"}, false},
		{"olivia", map[string]any{}, itemWords, false}, // all is the default
		{"ivan", map[string]any{"scope": "mine"}, nil, false},
		{"ivan", map[string]any{"scope": "project"}, []string{"Apple", "Birch", "Glacier"}, false},
		{"ivan", map[string]any{"scope": "project", "project_id": inv}, []string{"Birch", "Glacier"}, false},
		{"ivan", map[string]any{"scope": "project", "project_id": priv}, nil, true},
		{"ivan", map[string]any{"scope": "all"}, []string{"Apple", "Birch", "Glacier"}, false},
		{"dora", map[string]any{"scope": "project"}, []string{"Apple", "Ember", "Fjord", "Glacier"}, false},
		{"dora", map[string]any{"scope": "all"}, []string{"Apple", "Ember", "Fjord", "Glacier"}, false},
		{"dora", map[string]any{"scope": "project", "project_id": inv}, nil, true},
		{"pat", map[string]any{"scope": "all"}, []string{"Apple"}, false},
		{"pat", map[string]any{"scope": "project", "project_id": pub}, []string{"Apple"}, false},
		{"pat", map[string]any{"scope": "project", "project_id": priv}, nil, true},
		{"admin", map[string]any{"scope": "all"}, []string{"Apple"}, false},
		{"admin", map[string]any{"scope": "project", "project_id": priv}, nil, true},
	}
	for _, c := range cases {
		got, ok := e.recall(toks[c.who], c.args, itemWords...)
		if c.error {
			if ok {
				t.Errorf("%s recall %v: want an error, got %v", c.who, c.args, got)
			}
			continue
		}
		if !ok {
			t.Errorf("%s recall %v: unexpected error", c.who, c.args)
			continue
		}
		if !sameWords(got, c.want...) {
			t.Errorf("%s recall %v: got %v, want %v", c.who, c.args, got, c.want)
		}
	}

	// recall_memory offers exactly mine / project / all.
	_, list := e.do("POST", "/mcp", toks["pat"], map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	for _, tl := range list["result"].(map[string]any)["tools"].([]any) {
		tm := tl.(map[string]any)
		if tm["name"] != "recall_memory" {
			continue
		}
		enum := tm["inputSchema"].(map[string]any)["properties"].(map[string]any)["scope"].(map[string]any)["enum"].([]any)
		if len(enum) != 3 || enum[0] != "mine" || enum[1] != "project" || enum[2] != "all" {
			t.Errorf("recall_memory scope enum = %v, want [mine project all]", enum)
		}
	}
}

// TestItemChangesReachItsBanks: editing, changing state, recording work, unsharing,
// moving, discarding, deleting and changing project visibility each reach the
// item's banks once the queued syncs run, and recall follows.
func TestItemChangesReachItsBanks(t *testing.T) {
	e := newItemMemoryEnv(t)
	olivia := e.login("owner@company.com", "Olivia")
	dora := e.login("direct@company.com", "Dora")
	pat := e.login("other@company.com", "Pat")
	pub := e.createProject(olivia, map[string]any{"name": "Public", "visibility": "public"})["id"].(string)
	priv := e.createProject(olivia, map[string]any{"name": "Private"})["id"].(string)
	pubBank, privBank := "project_"+pub, "project_"+priv

	apple := e.createItemIn(olivia, pub, "Apple rollout")
	e.flush()
	patTok, doraTok := e.mcpToken(pat), e.mcpToken(dora)

	// Edit, state change and work info all refresh the project's copy.
	if c, r := e.do("PATCH", "/api/v1/items/"+apple, pat.token, map[string]any{"body_md": "canary at 20 percent"}); c != 200 {
		t.Fatalf("public writer edit: %d %v", c, r)
	}
	e.flush()
	if got := e.hs.DocContent(pubBank, "item_"+apple); !strings.Contains(got, "canary at 20 percent") {
		t.Errorf("edit not synced to project bank: %q", got)
	}
	if c, r := e.do("POST", "/api/v1/items/"+apple+"/state", olivia.token, map[string]any{"state": "done", "pr": "PR-4242"}); c != 200 {
		t.Fatalf("state change: %d %v", c, r)
	}
	e.flush()
	got := e.hs.DocContent(pubBank, "item_"+apple)
	if !strings.Contains(got, "done") || !strings.Contains(got, "PR-4242") {
		t.Errorf("state and work info not synced to project bank: %q", got)
	}
	if got := e.hs.DocContent("user_"+olivia.id, "item_"+apple); !strings.Contains(got, "PR-4242") {
		t.Errorf("work info not synced to personal bank: %q", got)
	}

	// A directly shared item in a public project needs no shared_items copy;
	// once the project turns private, Dora still recalls it and Pat no longer does.
	e.shareItem(olivia, apple, dora)
	e.flush()
	if e.hs.HasDoc("shared_items", "item_"+apple) {
		t.Errorf("item in a public project should not be copied to shared_items")
	}
	if c, r := e.do("PATCH", "/api/v1/projects/"+pub, olivia.token, map[string]any{"visibility": "private"}); c != 200 {
		t.Fatalf("make project private: %d %v", c, r)
	}
	e.flush()
	if w, _ := e.recall(doraTok, map[string]any{"scope": "project"}, "Apple"); !sameWords(w, "Apple") {
		t.Errorf("Dora lost her directly shared item when its project went private: %v", w)
	}
	if w, _ := e.recall(patTok, map[string]any{"scope": "all"}, "Apple"); len(w) != 0 {
		t.Errorf("Pat still recalls an item of a now private project: %v", w)
	}

	// Removing the share takes it out of shared_items.
	if c, r := e.do("DELETE", "/api/v1/items/"+apple+"/shares/"+dora.id, olivia.token, nil); c != 200 {
		t.Fatalf("unshare: %d %v", c, r)
	}
	e.flush()
	if e.hs.HasDoc("shared_items", "item_"+apple) {
		t.Errorf("unshared item still in shared_items")
	}
	if w, _ := e.recall(doraTok, map[string]any{"scope": "all"}, "Apple"); len(w) != 0 {
		t.Errorf("Dora still recalls an item no longer shared with her: %v", w)
	}

	// Moving the item to another project leaves the old project's bank at the next round,
	// and passing project_shared: true shares it into the destination project's bank.
	if c, r := e.do("PATCH", "/api/v1/items/"+apple, olivia.token, map[string]any{"project_id": priv, "project_shared": true}); c != 200 {
		t.Fatalf("move to private: %d %v", c, r)
	}
	e.flush()
	e.tick()
	if e.hs.HasDoc(pubBank, "item_"+apple) || !e.hs.HasDoc(privBank, "item_"+apple) {
		t.Errorf("move: in old bank=%v, in new bank=%v", e.hs.HasDoc(pubBank, "item_"+apple), e.hs.HasDoc(privBank, "item_"+apple))
	}
	// Moving it to Unassigned leaves every project bank; the personal copy stays.
	if c, r := e.do("PATCH", "/api/v1/items/"+apple, olivia.token, map[string]any{"project_id": ""}); c != 200 {
		t.Fatalf("move to Unassigned: %d %v", c, r)
	}
	e.flush()
	e.tick()
	if e.hs.HasDoc(privBank, "item_"+apple) || !e.hs.HasDoc("user_"+olivia.id, "item_"+apple) {
		t.Errorf("move to Unassigned: still in project bank=%v, in personal bank=%v",
			e.hs.HasDoc(privBank, "item_"+apple), e.hs.HasDoc("user_"+olivia.id, "item_"+apple))
	}
	if tags := e.hs.DocTags("user_"+olivia.id, "item_"+apple); !slices.Contains(tags, "project:unassigned") {
		t.Errorf("personal copy of an Unassigned item tagged %v, want project:unassigned", tags)
	}

	// Discarding or deleting removes it from every bank.
	birch := e.createItemIn(olivia, priv, "Birch cleanup")
	e.shareItem(olivia, birch, dora)
	e.flush()
	if !e.hs.HasDoc(privBank, "item_"+birch) || !e.hs.HasDoc("shared_items", "item_"+birch) {
		t.Fatalf("shared private item not synced")
	}
	if c, r := e.do("POST", "/api/v1/items/"+birch+"/state", olivia.token, map[string]any{"state": "discarded"}); c != 200 {
		t.Fatalf("discard: %d %v", c, r)
	}
	if c, r := e.do("DELETE", "/api/v1/items/"+apple, olivia.token, nil); c != 200 {
		t.Fatalf("delete: %d %v", c, r)
	}
	e.flush()
	for _, bank := range []string{"user_" + olivia.id, privBank, "shared_items"} {
		for _, id := range []string{apple, birch} {
			if e.hs.HasDoc(bank, "item_"+id) {
				t.Errorf("discarded/deleted item %s still in %s", id, bank)
			}
		}
	}
}

// TestRecallWithoutHindsightKeepsTheSameReach: with no memory engine, recall_memory
// falls back to searching PostgreSQL and still reaches only what each scope allows.
func TestRecallWithoutHindsightKeepsTheSameReach(t *testing.T) {
	e := newMemEnv(t, false)
	olivia := e.login("owner@company.com", "Olivia")
	dora := e.login("direct@company.com", "Dora")
	pat := e.login("other@company.com", "Pat")
	pub := e.createProject(olivia, map[string]any{"name": "Public", "visibility": "public"})["id"].(string)
	priv := e.createProject(olivia, map[string]any{"name": "Private"})["id"].(string)
	e.createItemIn(olivia, pub, "Lantern Apple")
	e.createItemIn(olivia, priv, "Lantern Cedar")
	e.createItemIn(olivia, "", "Lantern Dune")
	ember := e.createItemIn(olivia, "", "Lantern Ember")
	e.shareItem(olivia, ember, dora)
	oTok, dTok, pTok := e.mcpToken(olivia), e.mcpToken(dora), e.mcpToken(pat)

	words := []string{"Apple", "Cedar", "Dune", "Ember"}
	cases := []struct {
		tok, who string
		scope    string
		want     []string
	}{
		{oTok, "olivia", "mine", words},
		{oTok, "olivia", "project", []string{"Apple", "Cedar"}},
		{oTok, "olivia", "all", words},
		{dTok, "dora", "mine", nil},
		{dTok, "dora", "project", []string{"Apple", "Ember"}},
		{pTok, "pat", "all", []string{"Apple"}},
	}
	for _, c := range cases {
		got, ok := e.recall(c.tok, map[string]any{"query": "Lantern", "scope": c.scope}, words...)
		if !ok || !sameWords(got, c.want...) {
			t.Errorf("%s recall scope=%s without Hindsight: got %v (ok=%v), want %v", c.who, c.scope, got, ok, c.want)
		}
	}
}
