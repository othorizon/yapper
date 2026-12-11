package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/blurt/team-server/internal/config"
	"github.com/blurt/team-server/internal/db"
	"github.com/blurt/team-server/internal/server"
)

// visEnv is a running team server on a fresh schema, driven over HTTP and MCP.
type visEnv struct {
	t   *testing.T
	ts  *httptest.Server
	app *server.App
}

func newVisibilityEnv(t *testing.T) *visEnv {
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
	cfg := &config.Config{
		Port:                    8080,
		PublicBaseURL:           "http://127.0.0.1:8080",
		JWTSigningKey:           "test-jwt-secret-visibility",
		EncryptionKey:           "test-enc-secret-visibility",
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
	return &visEnv{t: t, ts: ts, app: app}
}

func (e *visEnv) do(method, path, token string, body any) (int, map[string]any) {
	e.t.Helper()
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.ts.URL+path, rdr)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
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

type visMember struct {
	id    string
	token string
}

func (e *visEnv) login(email, name string) visMember {
	e.t.Helper()
	out := devLogin(e.t, e.ts.URL, email, name)
	return visMember{
		id:    out.User.UserID.String(),
		token: out.Tokens.AccessToken,
	}
}

func (e *visEnv) createProject(owner visMember, body map[string]any) map[string]any {
	e.t.Helper()
	code, resp := e.do("POST", "/api/v1/projects", owner.token, body)
	if code != 201 {
		e.t.Fatalf("create project %v failed: %d %v", body, code, resp)
	}
	return resp["project"].(map[string]any)
}

func (e *visEnv) invite(owner visMember, projectID string, who visMember, perm string) {
	e.t.Helper()
	code, resp := e.do("PUT", "/api/v1/projects/"+projectID+"/shares", owner.token, map[string]any{"target_user_id": who.id, "permission": perm})
	if code != 200 {
		e.t.Fatalf("invite %s (%s) failed: %d %v", who.id, perm, code, resp)
	}
}

func (e *visEnv) createItem(who visMember, projectID, title string) (int, string) {
	e.t.Helper()
	code, resp := e.do("POST", "/api/v1/items", who.token, map[string]any{"project_id": projectID, "title": title, "kind": "task"})
	if code != 201 {
		return code, ""
	}
	return code, resp["item"].(map[string]any)["id"].(string)
}

func (e *visEnv) createSharedItem(who visMember, projectID, title string) (int, string) {
	e.t.Helper()
	code, resp := e.do("POST", "/api/v1/items", who.token, map[string]any{"project_id": projectID, "project_shared": true, "title": title, "kind": "task"})
	if code != 201 {
		return code, ""
	}
	return code, resp["item"].(map[string]any)["id"].(string)
}

func (e *visEnv) setProjectShared(who visMember, itemIDs []string, shared bool) (int, map[string]any) {
	e.t.Helper()
	return e.do("POST", "/api/v1/items/project-share", who.token, map[string]any{
		"item_ids":       itemIDs,
		"project_shared": shared,
	})
}

// listedProject returns the project as it appears in who's project list, or nil.
func (e *visEnv) listedProject(who visMember, projectID string) map[string]any {
	e.t.Helper()
	code, resp := e.do("GET", "/api/v1/projects", who.token, nil)
	if code != 200 {
		e.t.Fatalf("list projects failed: %d %v", code, resp)
	}
	for _, p := range resp["projects"].([]any) {
		pm := p.(map[string]any)
		if pm["id"] == projectID {
			return pm
		}
	}
	return nil
}

// access is what one member can do in one project, observed from outside.
type visAccess struct {
	listed     string // permission shown in the project list, "" when not listed
	readsItem  bool   // can open the owner's item
	listsItem  bool   // the owner's item shows when listing the project's items
	writes     bool   // can add an item to the project
	editsItem  bool   // can edit the owner's item
}

func (e *visEnv) observe(who visMember, projectID, ownerItemID string) visAccess {
	e.t.Helper()
	var a visAccess
	if p := e.listedProject(who, projectID); p != nil {
		a.listed, _ = p["permission"].(string)
	}
	code, _ := e.do("GET", "/api/v1/items/"+ownerItemID, who.token, nil)
	a.readsItem = code == 200
	code, resp := e.do("GET", "/api/v1/items?project_id="+projectID, who.token, nil)
	if code == 200 {
		for _, it := range resp["items"].([]any) {
			if it.(map[string]any)["id"] == ownerItemID {
				a.listsItem = true
			}
		}
	}
	code, itemID := e.createItem(who, projectID, "written by member")
	a.writes = code == 201
	if a.writes {
		// Keep the project as it was for the next observation.
		if c, r := e.do("DELETE", "/api/v1/items/"+itemID, who.token, nil); c != 200 {
			e.t.Fatalf("cleanup item failed: %d %v", c, r)
		}
	}
	code, _ = e.do("PATCH", "/api/v1/items/"+ownerItemID, who.token, map[string]any{"body_md": "edited by " + who.id})
	a.editsItem = code == 200
	return a
}

var (
	visNone   = visAccess{}
	visReader = visAccess{listed: "read", readsItem: true, listsItem: true}
	visWriter = visAccess{listed: "write", readsItem: true, listsItem: true, writes: true, editsItem: true}
	visOwner  = visAccess{listed: "owner", readsItem: true, listsItem: true, writes: true, editsItem: true}
)

// TestProjectVisibilityDecidesWhoReadsAndWrites checks the member-side rule:
// owner → owner; public → everyone writes; invite_only → by invitation;
// private → nobody else. Being a team admin changes nothing here.
func TestProjectVisibilityDecidesWhoReadsAndWrites(t *testing.T) {
	e := newVisibilityEnv(t)
	admin := e.login("admin@company.com", "Admin") // first account: team admin
	owner := e.login("owner@company.com", "Olivia")
	viewer := e.login("viewer@company.com", "Victor")
	editor := e.login("editor@company.com", "Edith")
	other := e.login("other@company.com", "Oscar")

	cases := []struct {
		visibility string
		want       map[string]visAccess
	}{
		{"public", map[string]visAccess{"owner": visOwner, "viewer": visWriter, "editor": visWriter, "other": visWriter, "admin": visWriter}},
		{"invite_only", map[string]visAccess{"owner": visOwner, "viewer": visReader, "editor": visWriter, "other": visNone, "admin": visNone}},
		{"private", map[string]visAccess{"owner": visOwner, "viewer": visNone, "editor": visNone, "other": visNone, "admin": visNone}},
	}
	for _, tc := range cases {
		t.Run(tc.visibility, func(t *testing.T) {
			p := e.createProject(owner, map[string]any{"name": "Proj " + tc.visibility, "visibility": tc.visibility})
			if p["visibility"] != tc.visibility {
				t.Fatalf("created project visibility = %v, want %s", p["visibility"], tc.visibility)
			}
			pid := p["id"].(string)
			// Invitations exist on every project; only invite_only honours them.
			e.invite(owner, pid, viewer, "read")
			e.invite(owner, pid, editor, "write")
			_, ownerItem := e.createItem(owner, pid, "owner's item")
			if ownerItem == "" {
				t.Fatalf("owner could not create item in own %s project", tc.visibility)
			}
			members := map[string]visMember{"owner": owner, "viewer": viewer, "editor": editor, "other": other, "admin": admin}
			// Before sharing within the project, the item is private to its owner.
			for name, m := range members {
				got := e.observe(m, pid, ownerItem)
				wantPrivate := tc.want[name]
				if name != "owner" {
					wantPrivate.readsItem = false
					wantPrivate.listsItem = false
					wantPrivate.editsItem = false
				}
				if got != wantPrivate {
					t.Errorf("%s project (unshared item), %s: got %+v, want %+v", tc.visibility, name, got, wantPrivate)
				}
			}
			// Once shared within the project, project visibility decides access.
			if c, r := e.setProjectShared(owner, []string{ownerItem}, true); c != 200 {
				t.Fatalf("setProjectShared(true): %d %v", c, r)
			}
			for name, m := range members {
				got := e.observe(m, pid, ownerItem)
				if got != tc.want[name] {
					t.Errorf("%s project (shared item), %s: got %+v, want %+v", tc.visibility, name, got, tc.want[name])
				}
			}
		})
	}
}

// TestChangingVisibilityKeepsInvitationsAndAsksBeforeWidening covers the owner
// switching a project between the three visibilities.
func TestChangingVisibilityKeepsInvitationsAndAsksBeforeWidening(t *testing.T) {
	e := newVisibilityEnv(t)
	_ = e.login("admin@company.com", "Admin")
	owner := e.login("owner@company.com", "Olivia")
	viewer := e.login("viewer@company.com", "Victor")
	other := e.login("other@company.com", "Oscar")

	// An invite-only project with nobody invited yet is fine.
	p := e.createProject(owner, map[string]any{"name": "Roadmap", "visibility": "invite_only"})
	pid := p["id"].(string)
	if p["visibility"] != "invite_only" {
		t.Fatalf("visibility = %v, want invite_only", p["visibility"])
	}
	_, ownerItem := e.createSharedItem(owner, pid, "plan Q3")
	_, _ = e.createSharedItem(owner, pid, "hire designer")
	// A private (unshared) item in the project must not count as affected when widening.
	_, _ = e.createItem(owner, pid, "private scratchpad")

	// Inviting and removing members never changes the visibility.
	e.invite(owner, pid, viewer, "read")
	if got := e.listedProject(owner, pid)["visibility"]; got != "invite_only" {
		t.Fatalf("after invite visibility = %v, want invite_only", got)
	}
	e.invite(owner, pid, other, "write")
	if c, r := e.do("DELETE", "/api/v1/projects/"+pid+"/shares/"+other.id, owner.token, nil); c != 200 {
		t.Fatalf("remove invite failed: %d %v", c, r)
	}
	if got := e.listedProject(owner, pid)["visibility"]; got != "invite_only" {
		t.Fatalf("after removing invite visibility = %v, want invite_only", got)
	}
	if got := e.observe(viewer, pid, ownerItem); got != visReader {
		t.Fatalf("invited viewer: got %+v, want %+v", got, visReader)
	}

	patch := func(body map[string]any) (int, map[string]any) {
		return e.do("PATCH", "/api/v1/projects/"+pid, owner.token, body)
	}

	// Narrowing (invite_only → private) needs no confirmation; the invitation stops counting.
	code, resp := patch(map[string]any{"visibility": "private"})
	if code != 200 || resp["project"].(map[string]any)["visibility"] != "private" {
		t.Fatalf("narrow to private: %d %v", code, resp)
	}
	if got := e.observe(viewer, pid, ownerItem); got != visNone {
		t.Fatalf("viewer after private: got %+v, want none", got)
	}
	// The invitation is still there for the owner to see.
	code, resp = e.do("GET", "/api/v1/projects/"+pid+"/shares", owner.token, nil)
	if code != 200 || len(resp["shares"].([]any)) != 1 {
		t.Fatalf("invitations kept while private: %d %v", code, resp)
	}

	// Widening (private → invite_only) first asks, with how many entries become visible.
	code, resp = patch(map[string]any{"visibility": "invite_only"})
	if code != 409 || resp["code"] != "confirm_required" {
		t.Fatalf("widen without confirm: want 409 confirm_required, got %d %v", code, resp)
	}
	if resp["affected"] != float64(2) {
		t.Fatalf("affected = %v, want 2 (the project's items)", resp["affected"])
	}
	if got := e.listedProject(owner, pid)["visibility"]; got != "private" {
		t.Fatalf("unconfirmed widen changed visibility to %v", got)
	}
	code, resp = patch(map[string]any{"visibility": "invite_only", "confirm": true})
	if code != 200 || resp["project"].(map[string]any)["visibility"] != "invite_only" {
		t.Fatalf("confirmed widen: %d %v", code, resp)
	}
	// Back to invite-only: the old invitation applies again.
	if got := e.observe(viewer, pid, ownerItem); got != visReader {
		t.Fatalf("viewer after switching back: got %+v, want %+v", got, visReader)
	}

	// invite_only → public also widens; so does private → public.
	code, resp = patch(map[string]any{"visibility": "public"})
	if code != 409 || resp["code"] != "confirm_required" {
		t.Fatalf("invite_only → public without confirm: %d %v", code, resp)
	}
	code, _ = patch(map[string]any{"visibility": "public", "confirm": true})
	if code != 200 {
		t.Fatalf("confirmed invite_only → public: %d", code)
	}
	if got := e.observe(other, pid, ownerItem); got != visWriter {
		t.Fatalf("other member on public project: got %+v, want %+v", got, visWriter)
	}
	// public → private narrows; private → public widens.
	if code, resp = patch(map[string]any{"visibility": "private"}); code != 200 {
		t.Fatalf("public → private: %d %v", code, resp)
	}
	if code, resp = patch(map[string]any{"visibility": "public"}); code != 409 || resp["affected"] != float64(2) {
		t.Fatalf("private → public without confirm: %d %v", code, resp)
	}
	// Setting the same visibility again, or only renaming, is not widening.
	if code, resp = patch(map[string]any{"visibility": "private", "name": "Roadmap 2"}); code != 200 {
		t.Fatalf("same visibility + rename: %d %v", code, resp)
	}
	if code, resp = patch(map[string]any{"visibility": "everyone"}); code != 400 {
		t.Fatalf("unknown visibility: want 400, got %d %v", code, resp)
	}
	if code, resp = e.do("POST", "/api/v1/projects", owner.token, map[string]any{"name": "Bad", "visibility": "shared"}); code != 400 {
		t.Fatalf("create with old visibility name: want 400, got %d %v", code, resp)
	}
}

// TestOnlyTheOwnerChangesTheProject: name, visibility, invitations and deletion
// are the owner's, even for members who can write in the project.
func TestOnlyTheOwnerChangesTheProject(t *testing.T) {
	e := newVisibilityEnv(t)
	admin := e.login("admin@company.com", "Admin")
	owner := e.login("owner@company.com", "Olivia")
	editor := e.login("editor@company.com", "Edith")
	other := e.login("other@company.com", "Oscar")

	pub := e.createProject(owner, map[string]any{"name": "Public", "visibility": "public"})["id"].(string)
	inv := e.createProject(owner, map[string]any{"name": "Invite", "visibility": "invite_only"})["id"].(string)
	e.invite(owner, inv, editor, "write")

	for _, tc := range []struct {
		pid string
		who visMember
		why string
	}{
		{pub, other, "writer on a public project"},
		{pub, admin, "team admin on a public project"},
		{inv, editor, "invited editor"},
	} {
		if c, r := e.do("PATCH", "/api/v1/projects/"+tc.pid, tc.who.token, map[string]any{"name": "Hijacked"}); c != 403 {
			t.Errorf("%s renaming: want 403, got %d %v", tc.why, c, r)
		}
		if c, r := e.do("PATCH", "/api/v1/projects/"+tc.pid, tc.who.token, map[string]any{"visibility": "private", "confirm": true}); c != 403 {
			t.Errorf("%s changing visibility: want 403, got %d %v", tc.why, c, r)
		}
		if c, r := e.do("PUT", "/api/v1/projects/"+tc.pid+"/shares", tc.who.token, map[string]any{"target_user_id": admin.id, "permission": "write"}); c != 403 && tc.who.id != admin.id {
			t.Errorf("%s inviting: want 403, got %d %v", tc.why, c, r)
		}
		if c, r := e.do("DELETE", "/api/v1/projects/"+tc.pid, tc.who.token, nil); c != 403 {
			t.Errorf("%s deleting: want 403, got %d %v", tc.why, c, r)
		}
	}
	if c, r := e.do("PUT", "/api/v1/projects/"+pub+"/shares", other.token, map[string]any{"target_user_id": editor.id, "permission": "write"}); c != 403 {
		t.Errorf("public writer inviting: want 403, got %d %v", c, r)
	}
	if c, r := e.do("DELETE", "/api/v1/projects/"+inv+"/shares/"+editor.id, editor.token, nil); c != 403 {
		t.Errorf("editor removing invitations: want 403, got %d %v", c, r)
	}
}

// TestMCPListProjectsReportsVisibility: agents see each project's visibility and
// the caller's permission, with admins treated like any member.
func TestMCPListProjectsReportsVisibility(t *testing.T) {
	e := newVisibilityEnv(t)
	admin := e.login("admin@company.com", "Admin")
	owner := e.login("owner@company.com", "Olivia")
	pub := e.createProject(owner, map[string]any{"name": "Public", "visibility": "public"})["id"].(string)
	inv := e.createProject(owner, map[string]any{"name": "Invite", "visibility": "invite_only"})["id"].(string)
	priv := e.createProject(owner, map[string]any{"name": "Private"})["id"].(string)
	e.invite(owner, inv, admin, "read")

	_, tok := e.do("POST", "/api/v1/auth/mcp-tokens", admin.token, map[string]any{"name": "admin-agent"})
	code, resp := e.do("POST", "/mcp", tok["token"].(string), map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "list_projects", "arguments": map[string]any{}},
	})
	if code != 200 {
		t.Fatalf("mcp list_projects: %d %v", code, resp)
	}
	result := resp["result"].(map[string]any)
	if result["isError"] == true {
		t.Fatalf("mcp list_projects error: %v", result)
	}
	var out struct {
		Projects []struct {
			ID         string `json:"id"`
			Visibility string `json:"visibility"`
			Permission string `json:"permission"`
		} `json:"projects"`
	}
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("decode list_projects: %v (%s)", err, text)
	}
	got := map[string]string{}
	for _, p := range out.Projects {
		got[p.ID] = p.Visibility + "/" + p.Permission
	}
	want := map[string]string{pub: "public/write", inv: "invite_only/read"}
	if len(got) != len(want) || got[pub] != want[pub] || got[inv] != want[inv] {
		t.Fatalf("list_projects = %v, want %v (private %s hidden)", got, want, priv)
	}
}

// TestItemPrivateByDefaultAndBatchProjectShare verifies that items inside a project
// default to private (owner-only, invisible even to the project owner), and that
// batch project-share toggling and move-reset behave as specified.
func TestItemPrivateByDefaultAndBatchProjectShare(t *testing.T) {
	e := newVisibilityEnv(t)
	_ = e.login("admin@company.com", "Admin")
	projOwner := e.login("owner@company.com", "Olivia")
	member := e.login("member@company.com", "Maya")
	teammate := e.login("teammate@company.com", "Theo")

	pub := e.createProject(projOwner, map[string]any{"name": "Public", "visibility": "public"})["id"].(string)
	pub2 := e.createProject(projOwner, map[string]any{"name": "Public 2", "visibility": "public"})["id"].(string)

	// Member creates two items in projOwner's public project: both default to private.
	_, it1 := e.createItem(member, pub, "Maya private 1")
	_, it2 := e.createItem(member, pub, "Maya private 2")
	code, resp := e.do("POST", "/api/v1/items", member.token, map[string]any{"title": "Unassigned item", "kind": "task"})
	if code != 201 {
		t.Fatalf("create unassigned: %d %v", code, resp)
	}
	unassigned := resp["item"].(map[string]any)["id"].(string)

	// Neither the project owner nor another teammate can see Maya's private items.
	for _, id := range []string{it1, it2} {
		if c, _ := e.do("GET", "/api/v1/items/"+id, projOwner.token, nil); c != 403 {
			t.Fatalf("project owner read private item %s: want 403, got %d", id, c)
		}
		if c, _ := e.do("GET", "/api/v1/items/"+id, teammate.token, nil); c != 403 {
			t.Fatalf("teammate read private item %s: want 403, got %d", id, c)
		}
	}

	// Non-owner cannot toggle project_shared.
	if c, r := e.setProjectShared(projOwner, []string{it1}, true); c != 403 {
		t.Fatalf("non-owner batch project-share: want 403, got %d %v", c, r)
	}
	// Cannot share an unassigned item with a project.
	if c, r := e.setProjectShared(member, []string{it1, unassigned}, true); c != 400 {
		t.Fatalf("unassigned batch project-share: want 400, got %d %v", c, r)
	}

	// Batch set both items to project_shared = true.
	c, r := e.setProjectShared(member, []string{it1, it2}, true)
	if c != 200 {
		t.Fatalf("batch project-share true: %d %v", c, r)
	}
	returned := r["items"].([]any)
	if len(returned) != 2 {
		t.Fatalf("batch project-share returned %d items, want 2", len(returned))
	}
	for _, raw := range returned {
		if raw.(map[string]any)["project_shared"] != true {
			t.Fatalf("expected project_shared=true in response: %v", raw)
		}
	}
	for _, id := range []string{it1, it2} {
		if c, _ := e.do("GET", "/api/v1/items/"+id, projOwner.token, nil); c != 200 {
			t.Fatalf("project owner read shared item %s: want 200, got %d", id, c)
		}
		if c, _ := e.do("GET", "/api/v1/items/"+id, teammate.token, nil); c != 200 {
			t.Fatalf("teammate read shared item %s: want 200, got %d", id, c)
		}
	}

	// Moving a shared item to another project resets project_shared to false.
	if c, r := e.do("PATCH", "/api/v1/items/"+it1, member.token, map[string]any{"project_id": pub2}); c != 200 {
		t.Fatalf("move it1 to pub2: %d %v", c, r)
	} else if r["item"].(map[string]any)["project_shared"] != false {
		t.Fatalf("moving item to another project must reset project_shared to false: %v", r["item"])
	}
	if c, _ := e.do("GET", "/api/v1/items/"+it1, teammate.token, nil); c != 403 {
		t.Fatalf("teammate read moved item %s: want 403, got %d", it1, c)
	}

	// Batch unshare it2 back to private.
	if c, r := e.setProjectShared(member, []string{it2}, false); c != 200 {
		t.Fatalf("batch project-share false: %d %v", c, r)
	}
	if c, _ := e.do("GET", "/api/v1/items/"+it2, teammate.token, nil); c != 403 {
		t.Fatalf("teammate read unshared item %s: want 403, got %d", it2, c)
	}
}
