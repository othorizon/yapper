package server_test

import (
	"context"
	"strings"
	"testing"
	"time"
)

// moveDictation PATCHes a take's project; projectID nil moves it to Unassigned.
func (e *dictEnv) moveDictation(who visMember, takeID string, projectID any) (int, map[string]any) {
	e.t.Helper()
	return e.do("PATCH", "/api/v1/assets/voice/"+takeID, who.token, map[string]any{"project_id": projectID})
}

// bankMentions reports whether any document in bank contains text.
func (e *dictEnv) bankMentions(bank, text string) bool {
	e.hs.mu.Lock()
	defer e.hs.mu.Unlock()
	for _, d := range e.hs.docs[bank] {
		if strings.Contains(d.Content, text) {
			return true
		}
	}
	return false
}

// TestOnlyTheSpeakerMovesADictation: the speaker moves a take to a project they
// can write to or to Unassigned; nobody else can, and a project without write
// access is refused. The move shows at once; the old project's memory lets go of
// the take only when the next scheduler round runs, and the new project picks it
// up through its own filter.
func TestOnlyTheSpeakerMovesADictation(t *testing.T) {
	e := newDictationEnv(t)
	owner := e.login("owner@company.com", "Owner")
	bob := e.login("bob@company.com", "Bob")
	gateway := e.createProject(owner, map[string]any{"name": "Gateway", "visibility": "public"})["id"].(string)
	billing := e.createProject(owner, map[string]any{"name": "Billing", "visibility": "public"})["id"].(string)
	private := e.createProject(owner, map[string]any{"name": "Owner Only", "visibility": "private"})["id"].(string)

	t0 := time.Now().UTC().Add(-2 * time.Hour)
	e.finalize(bob, "bob-1", "修复 PROJ-41 的登录超时", gateway, t0)
	e.finalize(bob, "bob-2", "PROJ-42 的 PR 已经合了", gateway, t0.Add(time.Minute))
	e.processEpisodes()
	if !e.bankMentions("project_"+gateway, "PROJ-41") {
		t.Fatalf("setup: Gateway bank should hold Bob's take")
	}

	if code, _ := e.moveDictation(owner, "bob-1", billing); code != 404 {
		t.Fatalf("someone else moving Bob's dictation: want 404, got %d", code)
	}
	if code, _ := e.moveDictation(bob, "bob-1", private); code != 403 {
		t.Fatalf("moving into a project Bob cannot write to: want 403, got %d", code)
	}
	if code, _ := e.do("PATCH", "/api/v1/assets/voice/bob-1", bob.token, map[string]any{}); code != 400 {
		t.Fatalf("a move without project_id: want 400, got %d", code)
	}
	wantLanding(t, e.dictations(bob)["bob-1"], gateway, "Gateway", "included")

	code, resp := e.moveDictation(bob, "bob-1", billing)
	if code != 200 {
		t.Fatalf("move to Billing: %d %v", code, resp)
	}
	row := e.dictations(bob)["bob-1"]
	wantLanding(t, row, billing, "Billing", "pending")
	if s, _ := row["project_summary"].(string); s != "" {
		t.Fatalf("a moved take starts over without a summary, got %q", s)
	}

	// Nothing reaches memory until the next round.
	if !e.bankMentions("project_"+gateway, "PROJ-41") {
		t.Fatalf("the old project's memory changed before the scheduler ran")
	}
	e.tick(time.Now())
	if e.bankMentions("project_"+gateway, "PROJ-41") {
		t.Fatalf("Gateway bank still holds the moved take after a round")
	}
	if !e.bankMentions("project_"+gateway, "PROJ-42") {
		t.Fatalf("Gateway bank lost the take that stayed")
	}
	retagged := false
	e.hs.mu.Lock()
	for _, d := range e.hs.docs["user_"+bob.id] {
		retagged = retagged || (strings.Contains(d.Content, "PROJ-41") && hasTag(d, "project:"+billing))
	}
	e.hs.mu.Unlock()
	if !retagged {
		t.Fatalf("Bob's personal episode should be tagged with the take's new project")
	}
	e.processEpisodes()
	wantLanding(t, e.dictations(bob)["bob-1"], billing, "Billing", "included")
	if !e.bankMentions("project_"+billing, "PROJ-41") {
		t.Fatalf("Billing bank should pick up the moved take")
	}

	// Moving to Unassigned takes it out of every project.
	if code, resp := e.moveDictation(bob, "bob-1", nil); code != 200 {
		t.Fatalf("move to Unassigned: %d %v", code, resp)
	}
	wantLanding(t, e.dictations(bob)["bob-1"], "", "", "unassigned")
	e.tick(time.Now())
	if e.bankMentions("project_"+billing, "PROJ-41") {
		t.Fatalf("Billing bank still holds a take moved to Unassigned")
	}

	// A late edit naming the take's original project does not put it back.
	e.finalize(bob, "bob-1", "修复 PROJ-41 的登录超时", gateway, t0)
	wantLanding(t, e.dictations(bob)["bob-1"], "", "", "unassigned")
}

// TestALostProjectStillLetsTheSpeakerMoveOut: after losing access to a project,
// the speaker can still move their take to Unassigned, but not to that project.
func TestALostProjectStillLetsTheSpeakerMoveOut(t *testing.T) {
	e := newDictationEnv(t)
	owner := e.login("owner@company.com", "Owner")
	bob := e.login("bob@company.com", "Bob")
	team := e.createProject(owner, map[string]any{"name": "Team", "visibility": "invite_only"})["id"].(string)
	e.invite(owner, team, bob, "write")
	e.finalize(bob, "bob-team", "PROJ-51 进展", team, time.Now().UTC().Add(-time.Hour))
	e.processEpisodes()

	if code, resp := e.do("DELETE", "/api/v1/projects/"+team+"/shares/"+bob.id, owner.token, nil); code != 200 {
		t.Fatalf("remove Bob: %d %v", code, resp)
	}
	if code, _ := e.moveDictation(bob, "bob-team", team); code != 403 {
		t.Fatalf("moving back into a project Bob left: want 403, got %d", code)
	}
	if code, resp := e.moveDictation(bob, "bob-team", nil); code != 200 {
		t.Fatalf("move to Unassigned after losing access: %d %v", code, resp)
	}
	wantLanding(t, e.dictations(bob)["bob-team"], "", "", "unassigned")
	e.tick(time.Now())
	if e.bankMentions("project_"+team, "PROJ-51") {
		t.Fatalf("project bank still holds the take Bob moved out")
	}
}

// TestDeletingADictationClearsItsProjectAtTheNextRound: a deleted take is gone
// from the speaker's history at once; the project's memory lets go of it in the
// next scheduler round, keeping the rest of the episode.
func TestDeletingADictationClearsItsProjectAtTheNextRound(t *testing.T) {
	e := newDictationEnv(t)
	owner := e.login("owner@company.com", "Owner")
	bob := e.login("bob@company.com", "Bob")
	gateway := e.createProject(owner, map[string]any{"name": "Gateway", "visibility": "public"})["id"].(string)
	t0 := time.Now().UTC().Add(-2 * time.Hour)
	e.finalize(bob, "bob-keep", "PROJ-61 已上线", gateway, t0)
	e.finalize(bob, "bob-drop", "PROJ-62 有个密钥要换", gateway, t0.Add(time.Minute))
	e.processEpisodes()

	if code, resp := e.do("DELETE", "/api/v1/assets/voice/bob-drop", bob.token, nil); code != 200 {
		t.Fatalf("delete: %d %v", code, resp)
	}
	if _, ok := e.dictations(bob)["bob-drop"]; ok {
		t.Fatalf("a deleted dictation should leave the history at once")
	}
	if !e.bankMentions("project_"+gateway, "PROJ-62") {
		t.Fatalf("the project's memory changed before the scheduler ran")
	}
	e.tick(time.Now())
	if e.bankMentions("project_"+gateway, "PROJ-62") {
		t.Fatalf("Gateway bank still holds the deleted take after a round")
	}
	if !e.bankMentions("project_"+gateway, "PROJ-61") {
		t.Fatalf("Gateway bank lost the take that stayed")
	}
}

// TestOnlyItemOrProjectOwnersMoveItems: the item's owner or its project's owner
// can move an item (into a project they can write to, or Unassigned); other
// writers can edit it but not move it. The old project's bank lets go of it in
// the next scheduler round.
func TestOnlyItemOrProjectOwnersMoveItems(t *testing.T) {
	e := newItemMemoryEnv(t)
	olivia := e.login("owner@company.com", "Olivia")
	pat := e.login("pat@company.com", "Pat")
	dora := e.login("dora@company.com", "Dora")
	pub := e.createProject(olivia, map[string]any{"name": "Public", "visibility": "public"})["id"].(string)
	other := e.createProject(olivia, map[string]any{"name": "Other", "visibility": "public"})["id"].(string)
	patOnly := e.createProject(pat, map[string]any{"name": "Pat's", "visibility": "private"})["id"].(string)
	tick := e.tick

	item := e.createItemIn(pat, pub, "Apple rollout")
	e.flush()

	if c, _ := e.do("PATCH", "/api/v1/items/"+item, dora.token, map[string]any{"project_id": other}); c != 403 {
		t.Fatalf("a writer who owns neither the item nor the project moved it: %d", c)
	}
	if c, _ := e.do("PATCH", "/api/v1/items/"+item, dora.token, map[string]any{"body_md": "canary"}); c != 200 {
		t.Fatalf("a writer should still edit the item: %d", c)
	}
	if c, _ := e.do("PATCH", "/api/v1/items/"+item, olivia.token, map[string]any{"project_id": patOnly}); c != 403 {
		t.Fatalf("the project owner moved the item into a project she cannot write to: %d", c)
	}

	// The project owner moves Pat's shared item to another project; moving resets project_shared to false
	// so the item does not enter the new project's bank until its owner shares it there.
	if c, r := e.do("PATCH", "/api/v1/items/"+item, olivia.token, map[string]any{"project_id": other}); c != 200 {
		t.Fatalf("project owner move: %d %v", c, r)
	}
	e.flush()
	if e.hs.HasDoc("project_"+other, "item_"+item) {
		t.Fatalf("moved item must stay private in the new project's bank until its owner shares it")
	}
	if !e.hs.HasDoc("project_"+pub, "item_"+item) {
		t.Fatalf("the old project's bank changed before the scheduler ran")
	}
	tick()
	if e.hs.HasDoc("project_"+pub, "item_"+item) {
		t.Fatalf("the old project's bank still holds the moved item after a round")
	}
	// Once the item's owner shares it in the new project, it enters the new project's bank.
	if c, r := e.setProjectShared(pat, []string{item}, true); c != 200 {
		t.Fatalf("owner share in new project: %d %v", c, r)
	}
	e.flush()
	if !e.hs.HasDoc("project_"+other, "item_"+item) {
		t.Fatalf("the new project's bank should get the item once shared")
	}

	// The item's owner moves it to Unassigned, even out of a project they do not own.
	if c, r := e.do("PATCH", "/api/v1/items/"+item, pat.token, map[string]any{"project_id": ""}); c != 200 {
		t.Fatalf("item owner move to Unassigned: %d %v", c, r)
	}
	e.flush()
	tick()
	if e.hs.HasDoc("project_"+other, "item_"+item) {
		t.Fatalf("an item moved to Unassigned is still in its old project's bank")
	}

	// A discarded item leaves its project's bank too, and stays out after a round.
	birch := e.createItemIn(pat, pub, "Birch cleanup")
	e.flush()
	if c, r := e.do("POST", "/api/v1/items/"+birch+"/state", pat.token, map[string]any{"state": "discarded"}); c != 200 {
		t.Fatalf("discard: %d %v", c, r)
	}
	e.flush()
	tick()
	if e.hs.HasDoc("project_"+pub, "item_"+birch) {
		t.Fatalf("a discarded item is still in its project's bank")
	}
}

// TestEventsAreConsumedOnceAndKeptWhenMemoryIsDown: a round that cannot reach
// Hindsight keeps the project's events for the next round; once consumed, a
// later round does not apply them again.
func TestEventsAreConsumedOnceAndKeptWhenMemoryIsDown(t *testing.T) {
	e := newDictationEnv(t)
	owner := e.login("owner@company.com", "Owner")
	bob := e.login("bob@company.com", "Bob")
	gateway := e.createProject(owner, map[string]any{"name": "Gateway", "visibility": "public"})["id"].(string)
	e.finalize(bob, "bob-gone", "PROJ-71 的回滚方案", gateway, time.Now().UTC().Add(-time.Hour))
	e.processEpisodes()
	if code, resp := e.do("DELETE", "/api/v1/assets/voice/bob-gone", bob.token, nil); code != 200 {
		t.Fatalf("delete: %d %v", code, resp)
	}

	e.hs.mu.Lock()
	e.hs.down = true
	e.hs.mu.Unlock()
	if err := e.app.Scheduler.Tick(context.Background(), time.Now()); err == nil {
		t.Fatalf("a round that cannot reach Hindsight should report it")
	}
	e.hs.mu.Lock()
	e.hs.down = false
	e.hs.mu.Unlock()
	if !e.bankMentions("project_"+gateway, "PROJ-71") {
		t.Fatalf("setup: the bank should still hold the take while Hindsight was down")
	}

	e.tick(time.Now())
	if e.bankMentions("project_"+gateway, "PROJ-71") {
		t.Fatalf("the next round should consume the events the failed round kept")
	}
	e.hs.mu.Lock()
	calls := len(e.hs.deletedCalls)
	e.hs.mu.Unlock()
	e.tick(time.Now())
	e.hs.mu.Lock()
	again := len(e.hs.deletedCalls)
	e.hs.mu.Unlock()
	if again != calls {
		t.Fatalf("a consumed event was applied again: %d delete calls, then %d", calls, again)
	}
}
