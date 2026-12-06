package server_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// callMCPTool calls an MCP tool over /mcp and returns the decoded JSON payload
// along with isError.
func (e *memEnv) callMCPTool(mcpTok, tool string, args map[string]any) (map[string]any, bool) {
	e.t.Helper()
	code, resp := e.do("POST", "/mcp", mcpTok, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  map[string]any{"name": tool, "arguments": args},
	})
	if code != 200 {
		e.t.Fatalf("mcp %s: HTTP %d %v", tool, code, resp)
	}
	res := resp["result"].(map[string]any)
	isErr, _ := res["isError"].(bool)
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	var body map[string]any
	if err := json.Unmarshal([]byte(text), &body); err != nil {
		e.t.Fatalf("mcp %s decode body %q: %v", tool, text, err)
	}
	return body, isErr
}

func (e *memEnv) saveProjectNote(mcpTok, projectID, title, content string) (map[string]any, bool) {
	e.t.Helper()
	return e.callMCPTool(mcpTok, "save_memory_note", map[string]any{
		"scope":      "project",
		"project_id": projectID,
		"title":      title,
		"content":    content,
	})
}

func (e *memEnv) listNotes(who visMember, projectID string) (int, []map[string]any) {
	e.t.Helper()
	code, resp := e.do("GET", "/api/v1/projects/"+projectID+"/notes", who.token, nil)
	if code != 200 {
		return code, nil
	}
	raw, _ := resp["notes"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, r := range raw {
		out = append(out, r.(map[string]any))
	}
	return code, out
}

// TestProjectNotesSaveListAndACL verifies that project notes are written only via
// MCP with write permission, persisted in memory_notes and the project bank,
// listed read-only with member-side read ACL (no admin bypass), and personal notes
// stay in the caller's personal bank only.
func TestProjectNotesSaveListAndACL(t *testing.T) {
	e := newItemMemoryEnv(t)
	owner := e.login("owner@company.com", "Owner")
	writer := e.login("writer@company.com", "Writer")
	reader := e.login("reader@company.com", "Reader")
	stranger := e.login("stranger@company.com", "Stranger")
	admin := e.login("admin@company.com", "Admin")

	ownerMCP := e.mcpToken(owner)
	writerMCP := e.mcpToken(writer)
	readerMCP := e.mcpToken(reader)
	strangerMCP := e.mcpToken(stranger)
	adminMCP := e.mcpToken(admin)

	pub := e.createProject(owner, map[string]any{"name": "Public", "visibility": "public"})["id"].(string)
	inv := e.createProject(owner, map[string]any{"name": "Invite", "visibility": "invite_only"})["id"].(string)
	priv := e.createProject(owner, map[string]any{"name": "Private", "visibility": "private"})["id"].(string)
	e.invite(owner, inv, writer, "write")
	e.invite(owner, inv, reader, "read")

	// Owner saves to private project -> persisted + written to project_<priv>.
	privSave, isErr := e.saveProjectNote(ownerMCP, priv, "Private ADR", "Use Postgres advisory locks for cron")
	if isErr || privSave["ok"] != true {
		t.Fatalf("owner save to private project failed: err=%v resp=%v", isErr, privSave)
	}
	privNoteID, _ := privSave["note_id"].(string)
	privDocID, _ := privSave["document_id"].(string)
	if privNoteID == "" || privDocID != "note_"+privNoteID {
		t.Fatalf("expected note_id and document_id=note_<id>, got note_id=%q doc=%q", privNoteID, privDocID)
	}
	if !e.hs.HasDoc("project_"+priv, privDocID) {
		t.Fatalf("expected %s in project_%s bank", privDocID, priv)
	}

	// Invited writer saves to invite_only project -> succeeds.
	invSave, isErr := e.saveProjectNote(writerMCP, inv, "Deploy checklist", "Run migrations before rollout")
	if isErr || invSave["ok"] != true {
		t.Fatalf("writer save to invite_only project failed: err=%v resp=%v", isErr, invSave)
	}
	invNoteID := invSave["note_id"].(string)
	invDocID := invSave["document_id"].(string)
	if !e.hs.HasDoc("project_"+inv, invDocID) {
		t.Fatalf("expected %s in project_%s bank", invDocID, inv)
	}

	// Public project allows any member to save a note.
	pubSave, isErr := e.saveProjectNote(strangerMCP, pub, "Release note", "Shipped v1.5")
	if isErr || pubSave["ok"] != true {
		t.Fatalf("member save to public project failed: err=%v resp=%v", isErr, pubSave)
	}

	// Read-only member, non-member, and admin (no member access) are all rejected.
	if _, isErr := e.saveProjectNote(readerMCP, inv, "Nope", "Reader cannot write"); !isErr {
		t.Fatalf("read-only member should be rejected from saving project note")
	}
	if _, isErr := e.saveProjectNote(strangerMCP, priv, "Nope", "Stranger cannot write"); !isErr {
		t.Fatalf("stranger should be rejected from saving project note")
	}
	if _, isErr := e.saveProjectNote(adminMCP, priv, "Nope", "Admin has no member bypass"); !isErr {
		t.Fatalf("admin without project access should be rejected from saving project note")
	}

	// scope=mine writes to personal bank only, never to any project's notes list.
	mineSave, isErr := e.callMCPTool(readerMCP, "save_memory_note", map[string]any{
		"scope":   "mine",
		"title":   "My scratchpad",
		"content": "Personal note only",
	})
	if isErr || mineSave["ok"] != true {
		t.Fatalf("scope=mine save failed: err=%v resp=%v", isErr, mineSave)
	}
	mineDocID := mineSave["document_id"].(string)
	if !e.hs.HasDoc("user_"+reader.id, mineDocID) {
		t.Fatalf("expected personal note %s in user_%s bank", mineDocID, reader.id)
	}

	// List notes on invite_only project: owner, writer, reader see it; can_delete matches author/owner.
	code, ownerNotes := e.listNotes(owner, inv)
	if code != 200 || len(ownerNotes) != 1 || ownerNotes[0]["id"] != invNoteID {
		t.Fatalf("owner list inv notes: code=%d notes=%v", code, ownerNotes)
	}
	if ownerNotes[0]["can_delete"] != true {
		t.Fatalf("project owner should have can_delete=true, got %v", ownerNotes[0])
	}
	if ownerNotes[0]["author_name"] != "Writer" || ownerNotes[0]["title"] != "Deploy checklist" {
		t.Fatalf("unexpected note metadata: %v", ownerNotes[0])
	}

	code, writerNotes := e.listNotes(writer, inv)
	if code != 200 || len(writerNotes) != 1 || writerNotes[0]["can_delete"] != true {
		t.Fatalf("note author should have can_delete=true: code=%d notes=%v", code, writerNotes)
	}

	code, readerNotes := e.listNotes(reader, inv)
	if code != 200 || len(readerNotes) != 1 || readerNotes[0]["can_delete"] != false {
		t.Fatalf("read-only member should see note with can_delete=false: code=%d notes=%v", code, readerNotes)
	}

	// Stranger and admin cannot list notes on projects they lack read access to.
	if code, _ := e.listNotes(stranger, inv); code != 403 {
		t.Fatalf("stranger list inv notes: want 403, got %d", code)
	}
	if code, _ := e.listNotes(admin, priv); code != 403 {
		t.Fatalf("admin list private project notes (member endpoint): want 403, got %d", code)
	}
	if code, _ := e.listNotes(owner, "nonexistent-project-id"); code != 404 {
		t.Fatalf("list notes for nonexistent project: want 404, got %d", code)
	}

	// Reader can recall the project note via MCP; admin cannot recall private project's note.
	found, ok := e.recall(readerMCP, map[string]any{"scope": "project", "project_id": inv, "query": "migrations"}, "migrations")
	if !ok || len(found) != 1 {
		t.Fatalf("reader should recall project note: ok=%v found=%v", ok, found)
	}
	if _, ok := e.recall(adminMCP, map[string]any{"scope": "project", "project_id": priv, "query": "advisory"}); ok {
		t.Fatalf("admin without access must not recall private project via MCP")
	}

	// If Hindsight fails while enabled, save_memory_note fails and leaves no orphan row in memory_notes.
	e.hs.mu.Lock()
	e.hs.down = true
	e.hs.mu.Unlock()
	_, failedSave := e.saveProjectNote(ownerMCP, priv, "Should rollback", "Must not persist if Hindsight fails")
	e.hs.mu.Lock()
	e.hs.down = false
	e.hs.mu.Unlock()
	if !failedSave {
		t.Fatalf("expected save_memory_note to fail when Hindsight is unreachable")
	}
	code, privNotes := e.listNotes(owner, priv)
	if code != 200 || len(privNotes) != 1 {
		t.Fatalf("failed Hindsight write should roll back memory_notes row; got code=%d notes=%v", code, privNotes)
	}
}

// TestProjectNotesDeleteAndSchedulerCleanup verifies that only the note's author
// or the project owner can delete a note, that deletion is a soft delete recording
// a delete event (with requires_overview_rebuild=true), and that the project bank
// document is removed on the next scheduler round (and retried if Hindsight is down).
func TestProjectNotesDeleteAndSchedulerCleanup(t *testing.T) {
	e := newItemMemoryEnv(t)
	owner := e.login("owner@company.com", "Owner")
	writer1 := e.login("writer1@company.com", "Writer1")
	writer2 := e.login("writer2@company.com", "Writer2")
	reader := e.login("reader@company.com", "Reader")
	admin := e.login("admin@company.com", "Admin")

	inv := e.createProject(owner, map[string]any{"name": "Platform", "visibility": "invite_only"})["id"].(string)
	e.invite(owner, inv, writer1, "write")
	e.invite(owner, inv, writer2, "write")
	e.invite(owner, inv, reader, "read")

	s1, err1 := e.saveProjectNote(e.mcpToken(writer1), inv, "Note 1", "Alpha conclusion")
	if err1 {
		t.Fatalf("save note 1 failed: %v", s1)
	}
	n1 := s1["note_id"].(string)
	doc1 := s1["document_id"].(string)

	s2, err2 := e.saveProjectNote(e.mcpToken(writer2), inv, "Note 2", "Beta conclusion")
	if err2 {
		t.Fatalf("save note 2 failed: %v", s2)
	}
	n2 := s2["note_id"].(string)
	doc2 := s2["document_id"].(string)

	// Non-author / non-owner (reader, another writer, admin) are refused with 403.
	if code, _ := e.do("DELETE", "/api/v1/projects/"+inv+"/notes/"+n1, reader.token, nil); code != 403 {
		t.Fatalf("reader deleting note: want 403, got %d", code)
	}
	if code, _ := e.do("DELETE", "/api/v1/projects/"+inv+"/notes/"+n1, writer2.token, nil); code != 403 {
		t.Fatalf("other writer deleting writer1's note: want 403, got %d", code)
	}
	if code, _ := e.do("DELETE", "/api/v1/projects/"+inv+"/notes/"+n1, admin.token, nil); code != 403 {
		t.Fatalf("admin deleting note on member endpoint: want 403, got %d", code)
	}

	// Author deletes their own note -> soft deleted immediately, bank cleaned on next round.
	if code, resp := e.do("DELETE", "/api/v1/projects/"+inv+"/notes/"+n1, writer1.token, nil); code != 200 {
		t.Fatalf("author delete note 1: %d %v", code, resp)
	}
	code, remaining := e.listNotes(owner, inv)
	if code != 200 || len(remaining) != 1 || remaining[0]["id"] != n2 {
		t.Fatalf("expected only note 2 after deleting note 1: code=%d notes=%v", code, remaining)
	}
	if !e.hs.HasDoc("project_"+inv, doc1) {
		t.Fatalf("project bank should not change before the scheduler round runs")
	}

	// ProcessPendingEvents reports RebuildOverview=true (for #14) and removes doc1 from project bank.
	evRes, err := e.app.Reports.ProcessPendingEvents(context.Background(), inv, time.Now())
	if err != nil {
		t.Fatalf("ProcessPendingEvents: %v", err)
	}
	if len(evRes) != 1 || !evRes[0].RebuildOverview {
		t.Fatalf("expected RebuildOverview=true for note delete event, got %+v", evRes)
	}
	if e.hs.HasDoc("project_"+inv, doc1) {
		t.Fatalf("project bank still holds deleted note %s after event round", doc1)
	}
	if !e.hs.HasDoc("project_"+inv, doc2) {
		t.Fatalf("project bank lost surviving note %s", doc2)
	}

	// Deleting an already-deleted note returns 404.
	if code, _ := e.do("DELETE", "/api/v1/projects/"+inv+"/notes/"+n1, writer1.token, nil); code != 404 {
		t.Fatalf("second delete of note 1: want 404, got %d", code)
	}

	// Project owner deletes another member's note (n2); verify retry when Hindsight is down.
	if code, resp := e.do("DELETE", "/api/v1/projects/"+inv+"/notes/"+n2, owner.token, nil); code != 200 {
		t.Fatalf("owner delete note 2: %d %v", code, resp)
	}
	if code, notes := e.listNotes(owner, inv); code != 200 || len(notes) != 0 {
		t.Fatalf("expected 0 notes after deleting note 2: code=%d notes=%v", code, notes)
	}

	e.hs.mu.Lock()
	e.hs.down = true
	e.hs.mu.Unlock()
	if err := e.app.Scheduler.Tick(context.Background(), time.Now()); err == nil {
		t.Fatalf("expected scheduler tick to error when Hindsight is down")
	}
	e.hs.mu.Lock()
	e.hs.down = false
	e.hs.mu.Unlock()
	if !e.hs.HasDoc("project_"+inv, doc2) {
		t.Fatalf("doc2 should still be in bank while Hindsight was down")
	}

	e.tick()
	if e.hs.HasDoc("project_"+inv, doc2) {
		t.Fatalf("project bank still holds %s after recovery tick", doc2)
	}
}

// TestProjectNotesAuthorCanDeleteAfterLosingAccess verifies that a note's author
// can still delete their own note even after being removed from an invite-only project.
func TestProjectNotesAuthorCanDeleteAfterLosingAccess(t *testing.T) {
	e := newItemMemoryEnv(t)
	owner := e.login("owner@company.com", "Owner")
	writer := e.login("writer@company.com", "Writer")

	inv := e.createProject(owner, map[string]any{"name": "Secret", "visibility": "invite_only"})["id"].(string)
	e.invite(owner, inv, writer, "write")

	saved, isErr := e.saveProjectNote(e.mcpToken(writer), inv, "My note", "Written before removal")
	if isErr {
		t.Fatalf("save failed: %v", saved)
	}
	noteID := saved["note_id"].(string)
	docID := saved["document_id"].(string)

	if code, resp := e.do("DELETE", "/api/v1/projects/"+inv+"/shares/"+writer.id, owner.token, nil); code != 200 {
		t.Fatalf("remove writer: %d %v", code, resp)
	}
	if code, _ := e.listNotes(writer, inv); code != 403 {
		t.Fatalf("removed writer listing notes: want 403, got %d", code)
	}
	if code, resp := e.do("DELETE", "/api/v1/projects/"+inv+"/notes/"+noteID, writer.token, nil); code != 200 {
		t.Fatalf("author deleting own note after losing project access: want 200, got %d %v", code, resp)
	}
	e.tick()
	if e.hs.HasDoc("project_"+inv, docID) {
		t.Fatalf("project bank still holds note deleted by former member")
	}
}

// TestProjectNotesCountInVisibilityWidening verifies that active project notes
// are included in collab.countProjectContent when widening visibility.
func TestProjectNotesCountInVisibilityWidening(t *testing.T) {
	e := newItemMemoryEnv(t)
	owner := e.login("owner@company.com", "Owner")
	ownerMCP := e.mcpToken(owner)
	priv := e.createProject(owner, map[string]any{"name": "Private", "visibility": "private"})["id"].(string)

	s1, err1 := e.saveProjectNote(ownerMCP, priv, "Note A", "First finding")
	s2, err2 := e.saveProjectNote(ownerMCP, priv, "Note B", "Second finding")
	if err1 || err2 {
		t.Fatalf("save notes failed: %v %v", s1, s2)
	}

	code, resp := e.do("PATCH", "/api/v1/projects/"+priv, owner.token, map[string]any{"visibility": "public"})
	if code != 409 || resp["code"] != "confirm_required" || int(resp["affected"].(float64)) != 2 {
		t.Fatalf("widening with 2 notes: want 409 affected=2, got %d %v", code, resp)
	}

	if code, _ := e.do("DELETE", "/api/v1/projects/"+priv+"/notes/"+s1["note_id"].(string), owner.token, nil); code != 200 {
		t.Fatalf("delete note A: %d", code)
	}
	code, resp = e.do("PATCH", "/api/v1/projects/"+priv, owner.token, map[string]any{"visibility": "public"})
	if code != 409 || int(resp["affected"].(float64)) != 1 {
		t.Fatalf("widening after deleting 1 note: want 409 affected=1, got %d %v", code, resp)
	}

	if code, _ := e.do("DELETE", "/api/v1/projects/"+priv+"/notes/"+s2["note_id"].(string), owner.token, nil); code != 200 {
		t.Fatalf("delete note B: %d", code)
	}
	code, resp = e.do("PATCH", "/api/v1/projects/"+priv, owner.token, map[string]any{"visibility": "public"})
	if code != 409 || int(resp["affected"].(float64)) != 0 {
		t.Fatalf("widening after deleting all notes: want 409 affected=0, got %d %v", code, resp)
	}
}

// TestProjectNotesWithoutHindsightDegradedMode verifies that when Hindsight is
// not configured, project notes still persist to PostgreSQL, appear in the list,
// are searchable via PostgreSQL fallback recall, and soft-delete cleanly.
func TestProjectNotesWithoutHindsightDegradedMode(t *testing.T) {
	e := newMemEnv(t, false)
	owner := e.login("owner@company.com", "Owner")
	ownerMCP := e.mcpToken(owner)
	pub := e.createProject(owner, map[string]any{"name": "Public", "visibility": "public"})["id"].(string)

	saved, isErr := e.saveProjectNote(ownerMCP, pub, "Fallback ADR", "Zebra architecture decision")
	if isErr || saved["ok"] != true || saved["degraded"] != true {
		t.Fatalf("degraded project note save: err=%v resp=%v", isErr, saved)
	}
	noteID := saved["note_id"].(string)

	code, notes := e.listNotes(owner, pub)
	if code != 200 || len(notes) != 1 || notes[0]["id"] != noteID {
		t.Fatalf("degraded list notes: code=%d notes=%v", code, notes)
	}

	found, ok := e.recall(ownerMCP, map[string]any{"scope": "project", "project_id": pub, "query": "Zebra"}, "Zebra")
	if !ok || len(found) != 1 {
		t.Fatalf("degraded PG fallback recall should find project note: ok=%v found=%v", ok, found)
	}

	if code, _ := e.do("DELETE", "/api/v1/projects/"+pub+"/notes/"+noteID, owner.token, nil); code != 200 {
		t.Fatalf("degraded delete note: %d", code)
	}
	e.tick()
	foundAfter, ok := e.recall(ownerMCP, map[string]any{"scope": "project", "project_id": pub, "query": "Zebra"}, "Zebra")
	if !ok || len(foundAfter) != 0 {
		t.Fatalf("deleted note should not appear in PG fallback recall: ok=%v found=%v", ok, foundAfter)
	}

	mineSaved, isErr := e.callMCPTool(ownerMCP, "save_memory_note", map[string]any{
		"scope":   "mine",
		"content": "Personal note without Hindsight",
	})
	if isErr || mineSaved["ok"] != false || mineSaved["degraded"] != true {
		t.Fatalf("degraded personal note should return ok=false degraded=true: err=%v resp=%v", isErr, mineSaved)
	}
}
