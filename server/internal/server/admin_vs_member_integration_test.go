package server_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/blurt/team-server/internal/memory"
)

// TestAdminConsoleVsMemberSurfaceAndMCPIsolation verifies ticket #18 end to end:
//   - Member APIs and MCP never grant admin bypass: an admin cannot list, read,
//     write, recall, or refresh another member's private or uninvited invite-only
//     project (items, notes, dictations, audio, daily reports, or overviews).
//   - Admin console APIs (/api/v1/admin/*) are strictly admin-role gated (403 for
//     non-admins) and let an admin view all projects regardless of visibility,
//     all project notes, all daily reports, all project overviews, all voice assets
//     (with transcript, audio download, and project_id filtering including unassigned),
//     and refresh any project's daily report or overview (single project or all enabled).
func TestAdminConsoleVsMemberSurfaceAndMCPIsolation(t *testing.T) {
	e := newReportEnv(t)
	ctx := context.Background()

	owner := e.login("owner@company.com", "Owner")
	bob := e.login("bob@company.com", "Bob")
	admin := e.login("admin@company.com", "Admin")

	// Owner creates 4 projects across all 3 visibilities and toggle states.
	privID := e.createProject(owner, map[string]any{
		"name":                 "Secret Vault",
		"visibility":           "private",
		"daily_report_enabled": true,
		"overview_enabled":     true,
	})["id"].(string)
	invID := e.createProject(owner, map[string]any{
		"name":                 "Invite Lab",
		"visibility":           "invite_only",
		"daily_report_enabled": true,
		"overview_enabled":     true,
	})["id"].(string)
	e.invite(owner, invID, bob, "read") // bob invited, admin NOT invited
	pubID := e.createProject(owner, map[string]any{
		"name":                 "Open Commons",
		"visibility":           "public",
		"daily_report_enabled": true,
		"overview_enabled":     true,
	})["id"].(string)
	offID := e.createProject(owner, map[string]any{
		"name":                 "Quiet Archive",
		"visibility":           "private",
		"daily_report_enabled": false,
		"overview_enabled":     false,
	})["id"].(string)

	// Owner creates items in private, invite-only, and public projects.
	code, privItemID := e.createSharedItem(owner, privID, "Private key rotation secret-token-xyz")
	if code != http.StatusCreated {
		t.Fatalf("create priv item failed: %d", code)
	}
	if c, _ := e.createSharedItem(owner, invID, "Invite-only roadmap milestone"); c != http.StatusCreated {
		t.Fatalf("create inv item failed: %d", c)
	}
	if c, _ := e.createSharedItem(owner, pubID, "Public release checklist"); c != http.StatusCreated {
		t.Fatalf("create pub item failed: %d", c)
	}
	e.app.Memory.FlushItemSyncs(ctx)

	// Owner finalizes dictations: one in privProj (with archived audio), one in pubProj, one unassigned.
	now := time.Now().UTC()
	ownerPrivTake := "take-owner-priv-1"
	privAudioKey := "users/" + owner.id + "/asr-audio/2026/12/06/" + ownerPrivTake + ".wav"
	if code, resp := e.do("POST", "/api/v1/assets/voice/finalize", owner.token, map[string]any{
		"take_id":       ownerPrivTake,
		"source_type":   "dictation",
		"raw_text":      "WORK: finished secret-token-xyz rollout in vault",
		"polished_text": "WORK: finished secret-token-xyz rollout in vault.",
		"audio_path":    privAudioKey,
		"project_id":    privID,
		"timestamp":     now.Format(time.RFC3339),
	}); code != 200 {
		t.Fatalf("finalize owner priv take failed: %d %v", code, resp)
	}
	if code, resp := e.do("POST", "/api/v1/assets/voice/finalize", owner.token, map[string]any{
		"take_id":       "take-owner-pub-1",
		"source_type":   "dictation",
		"raw_text":      "WORK: updated public release docs",
		"polished_text": "WORK: updated public release docs.",
		"project_id":    pubID,
		"timestamp":     now.Format(time.RFC3339),
	}); code != 200 {
		t.Fatalf("finalize owner pub take failed: %d %v", code, resp)
	}
	if code, resp := e.do("POST", "/api/v1/assets/voice/finalize", owner.token, map[string]any{
		"take_id":       "take-owner-unassigned-1",
		"source_type":   "dictation",
		"raw_text":      "personal grocery list milk and eggs",
		"polished_text": "Personal grocery list: milk and eggs.",
		"timestamp":     now.Format(time.RFC3339),
	}); code != 200 {
		t.Fatalf("finalize owner unassigned take failed: %d %v", code, resp)
	}
	if err := e.app.Memory.ProcessPendingEpisodes(ctx, true); err != nil {
		t.Fatalf("ProcessPendingEpisodes failed: %v", err)
	}

	// Owner saves a project note in privProj via MCP.
	ownerMCP := e.mcpToken(owner)
	noteRes, isErr := e.callOverviewMCP(ownerMCP, "save_memory_note", map[string]any{
		"scope":      "project",
		"project_id": privID,
		"title":      "Vault Architecture",
		"content":    "Keep secret-token-xyz isolated from members.",
	})
	if isErr {
		t.Fatalf("owner save_memory_note failed: %v", noteRes)
	}
	privNoteID := noteRes["note_id"].(string)

	// Generate initial daily reports & overviews for owner's projects.
	today := e.app.Reports.TodayDate()
	if err := e.app.Reports.UpdateReports(ctx, today, now); err != nil {
		t.Fatalf("UpdateReports failed: %v", err)
	}
	ownerUID := uuid.MustParse(owner.id)
	if _, err := e.app.Reports.RefreshOverview(ctx, ownerUID, privID, now); err != nil {
		t.Fatalf("owner RefreshOverview privID failed: %v", err)
	}
	if _, err := e.app.Reports.RefreshOverview(ctx, ownerUID, pubID, now); err != nil {
		t.Fatalf("owner RefreshOverview pubID failed: %v", err)
	}

	// -------------------------------------------------------------------------
	// 1. Strict member API isolation: admin behaves identically to an ordinary member.
	// -------------------------------------------------------------------------
	t.Run("admin has zero bypass on member HTTP APIs", func(t *testing.T) {
		// GET /api/v1/projects excludes privID, invID, offID; includes pubID.
		code, resp := e.do("GET", "/api/v1/projects", admin.token, nil)
		if code != http.StatusOK {
			t.Fatalf("member GET /projects: %d %v", code, resp)
		}
		memberProjIDs := extractIDs(resp["projects"].([]any), "id")
		if memberProjIDs[privID] || memberProjIDs[invID] || memberProjIDs[offID] {
			t.Fatalf("admin saw inaccessible projects on member GET /projects: %v", memberProjIDs)
		}
		if !memberProjIDs[pubID] {
			t.Fatalf("admin should see public project on member GET /projects: %v", memberProjIDs)
		}

		// Project mutations, shares, notes on privID/invID are forbidden.
		for _, tc := range []struct {
			method, path string
			body         any
		}{
			{"PATCH", "/api/v1/projects/" + privID, map[string]any{"name": "Hijacked"}},
			{"DELETE", "/api/v1/projects/" + privID, nil},
			{"GET", "/api/v1/projects/" + privID + "/shares", nil},
			{"PUT", "/api/v1/projects/" + privID + "/shares", map[string]any{"target_user_id": bob.id, "permission": "write"}},
			{"GET", "/api/v1/projects/" + privID + "/notes", nil},
			{"DELETE", "/api/v1/projects/" + privID + "/notes/" + privNoteID, nil},
			{"GET", "/api/v1/projects/" + invID + "/notes", nil},
		} {
			if c, r := e.do(tc.method, tc.path, admin.token, tc.body); c != http.StatusForbidden {
				t.Fatalf("admin %s %s expected 403, got %d %v", tc.method, tc.path, c, r)
			}
		}

		// Items in privID/invID cannot be read, listed, created, or modified by admin.
		code, resp = e.do("GET", "/api/v1/items?project_id="+privID, admin.token, nil)
		if code != http.StatusOK || len(resp["items"].([]any)) != 0 {
			t.Fatalf("admin member GET /items?project_id=privID leaked items: %d %v", code, resp)
		}
		code, resp = e.do("GET", "/api/v1/items", admin.token, nil)
		if code != http.StatusOK {
			t.Fatalf("admin member GET /items failed: %d %v", code, resp)
		}
		if extractIDs(resp["items"].([]any), "id")[privItemID] {
			t.Fatalf("admin member GET /items leaked private item %s", privItemID)
		}
		if c, r := e.do("GET", "/api/v1/items/"+privItemID, admin.token, nil); c != http.StatusForbidden {
			t.Fatalf("admin GET /items/privItem expected 403, got %d %v", c, r)
		}
		if c, r := e.do("PATCH", "/api/v1/items/"+privItemID, admin.token, map[string]any{"title": "hacked"}); c != http.StatusForbidden {
			t.Fatalf("admin PATCH /items/privItem expected 403, got %d %v", c, r)
		}
		if c, r := e.do("POST", "/api/v1/items", admin.token, map[string]any{"project_id": privID, "title": "intrude"}); c != http.StatusForbidden {
			t.Fatalf("admin POST /items into privID expected 403, got %d %v", c, r)
		}

		// Voice assets member endpoints are strictly owner-only.
		code, resp = e.do("GET", "/api/v1/assets/voice", admin.token, nil)
		if code != http.StatusOK || len(resp["assets"].([]any)) != 0 {
			t.Fatalf("admin member GET /assets/voice leaked other users' assets: %d %v", code, resp)
		}
		if c, r := e.do("GET", "/api/v1/assets/voice/"+ownerPrivTake+"/audio-url", admin.token, nil); c != http.StatusNotFound {
			t.Fatalf("admin member audio-url for owner's take expected 404, got %d %v", c, r)
		}
		if c, r := e.do("PATCH", "/api/v1/assets/voice/"+ownerPrivTake, admin.token, map[string]any{"project_id": nil}); c != http.StatusNotFound {
			t.Fatalf("admin member move owner's take expected 404, got %d %v", c, r)
		}

		// Daily reports & overview member endpoints enforce project ACL (no admin bypass).
		code, resp = e.do("GET", "/api/v1/reports/daily?date="+today, admin.token, nil)
		if code != http.StatusOK {
			t.Fatalf("admin member GET /reports/daily failed: %d %v", code, resp)
		}
		repProjIDs := extractIDs(resp["report"].(map[string]any)["projects"].([]any), "project_id")
		if repProjIDs[privID] || repProjIDs[invID] {
			t.Fatalf("admin member GET /reports/daily leaked private/invite_only projects: %v", repProjIDs)
		}
		if !repProjIDs[pubID] {
			t.Fatalf("admin member GET /reports/daily should include public project: %v", repProjIDs)
		}
		if c, r := e.do("GET", "/api/v1/reports/daily?date="+today+"&project_id="+privID, admin.token, nil); c != http.StatusForbidden {
			t.Fatalf("admin member GET /reports/daily?project_id=privID expected 403, got %d %v", c, r)
		}
		if c, r := e.do("POST", "/api/v1/reports/daily/refresh", admin.token, map[string]any{"date": today, "project_id": privID}); c != http.StatusForbidden {
			t.Fatalf("admin member POST /reports/daily/refresh privID expected 403, got %d %v", c, r)
		}
		if c, r := e.do("POST", "/api/v1/reports/daily/refresh", admin.token, map[string]any{"date": today, "project_id": pubID}); c != http.StatusForbidden {
			t.Fatalf("admin member POST /reports/daily/refresh non-owned pubID expected 403, got %d %v", c, r)
		}

		code, resp = e.do("GET", "/api/v1/reports/overview", admin.token, nil)
		if code != http.StatusOK {
			t.Fatalf("admin member GET /reports/overview failed: %d %v", code, resp)
		}
		ovProjIDs := extractIDs(resp["overview"].(map[string]any)["projects"].([]any), "project_id")
		if ovProjIDs[privID] || ovProjIDs[invID] {
			t.Fatalf("admin member GET /reports/overview leaked private/invite_only projects: %v", ovProjIDs)
		}
		if !ovProjIDs[pubID] {
			t.Fatalf("admin member GET /reports/overview should include public project: %v", ovProjIDs)
		}
		if c, r := e.do("GET", "/api/v1/reports/overview?project_id="+privID, admin.token, nil); c != http.StatusForbidden {
			t.Fatalf("admin member GET /reports/overview?project_id=privID expected 403, got %d %v", c, r)
		}
		if c, r := e.do("POST", "/api/v1/reports/overview/refresh", admin.token, map[string]any{"project_id": privID}); c != http.StatusForbidden {
			t.Fatalf("admin member POST /reports/overview/refresh privID expected 403, got %d %v", c, r)
		}
		if c, r := e.do("POST", "/api/v1/reports/overview/refresh", admin.token, map[string]any{"project_id": pubID}); c != http.StatusForbidden {
			t.Fatalf("admin member POST /reports/overview/refresh non-owned pubID expected 403, got %d %v", c, r)
		}
	})

	// -------------------------------------------------------------------------
	// 2. Strict MCP isolation: admin's MCP token has zero privilege escalation.
	// -------------------------------------------------------------------------
	t.Run("admin has zero bypass on MCP tools", func(t *testing.T) {
		adminMCP := e.mcpToken(admin)

		// list_projects
		res, isErr := e.callOverviewMCP(adminMCP, "list_projects", map[string]any{})
		if isErr {
			t.Fatalf("admin MCP list_projects failed: %v", res)
		}
		mcpProjIDs := extractIDs(res["projects"].([]any), "id")
		if mcpProjIDs[privID] || mcpProjIDs[invID] || mcpProjIDs[offID] {
			t.Fatalf("admin MCP list_projects leaked inaccessible projects: %v", mcpProjIDs)
		}
		if !mcpProjIDs[pubID] {
			t.Fatalf("admin MCP list_projects missing public project: %v", mcpProjIDs)
		}

		// search_items & get_item & create_item & update_item
		res, isErr = e.callOverviewMCP(adminMCP, "search_items", map[string]any{"query": "secret-token-xyz"})
		if isErr || len(res["items"].([]any)) != 0 {
			t.Fatalf("admin MCP search_items leaked private item: err=%v %v", isErr, res)
		}
		if _, isErr := e.callOverviewMCP(adminMCP, "get_item", map[string]any{"uid": privItemID}); !isErr {
			t.Fatalf("admin MCP get_item on private item should fail")
		}
		if _, isErr := e.callOverviewMCP(adminMCP, "create_item", map[string]any{"project_id": privID, "title": "intrude"}); !isErr {
			t.Fatalf("admin MCP create_item in private project should fail")
		}
		if _, isErr := e.callOverviewMCP(adminMCP, "update_item", map[string]any{"uid": privItemID, "title": "hacked"}); !isErr {
			t.Fatalf("admin MCP update_item on private item should fail")
		}

		// recall_memory (targeted + broad)
		if _, isErr := e.callOverviewMCP(adminMCP, "recall_memory", map[string]any{
			"query":      "secret-token-xyz",
			"scope":      "project",
			"project_id": privID,
		}); !isErr {
			t.Fatalf("admin MCP recall_memory on private project should fail")
		}
		res, isErr = e.callOverviewMCP(adminMCP, "recall_memory", map[string]any{
			"query": "secret-token-xyz",
			"scope": "all",
		})
		if isErr {
			t.Fatalf("admin MCP broad recall_memory failed: %v", res)
		}
		for _, raw := range res["facts"].([]any) {
			fact := raw.(map[string]any)
			if strings.Contains(fact["text"].(string), "secret-token-xyz") {
				t.Fatalf("admin MCP broad recall_memory leaked private fact: %v", fact)
			}
		}

		// get_project_daily_report & get_project_overview & save_memory_note
		if _, isErr := e.callOverviewMCP(adminMCP, "get_project_daily_report", map[string]any{"project_id": privID, "date": today}); !isErr {
			t.Fatalf("admin MCP get_project_daily_report on private project should fail")
		}
		res, isErr = e.callOverviewMCP(adminMCP, "get_project_daily_report", map[string]any{"date": today})
		if isErr {
			t.Fatalf("admin MCP get_project_daily_report failed: %v", res)
		}
		if extractIDs(res["projects"].([]any), "project_id")[privID] {
			t.Fatalf("admin MCP get_project_daily_report leaked private project")
		}

		if _, isErr := e.callOverviewMCP(adminMCP, "get_project_overview", map[string]any{"project_id": privID}); !isErr {
			t.Fatalf("admin MCP get_project_overview on private project should fail")
		}
		res, isErr = e.callOverviewMCP(adminMCP, "get_project_overview", map[string]any{})
		if isErr {
			t.Fatalf("admin MCP get_project_overview failed: %v", res)
		}
		if extractIDs(res["projects"].([]any), "project_id")[privID] {
			t.Fatalf("admin MCP get_project_overview leaked private project")
		}

		if _, isErr := e.callOverviewMCP(adminMCP, "save_memory_note", map[string]any{
			"scope":      "project",
			"project_id": privID,
			"content":    "admin intrusion",
		}); !isErr {
			t.Fatalf("admin MCP save_memory_note on private project should fail")
		}
	})

	// -------------------------------------------------------------------------
	// 3. Non-admins get 403 on ALL admin endpoints.
	// -------------------------------------------------------------------------
	t.Run("non-admins receive 403 on all admin console endpoints", func(t *testing.T) {
		for _, who := range []visMember{owner, bob} {
			for _, tc := range []struct {
				method, path string
				body         any
			}{
				{"GET", "/api/v1/admin/projects", nil},
				{"GET", "/api/v1/admin/projects/" + privID + "/notes", nil},
				{"GET", "/api/v1/admin/reports/daily?date=" + today, nil},
				{"POST", "/api/v1/admin/reports/daily/refresh", map[string]any{"date": today, "project_id": privID}},
				{"GET", "/api/v1/admin/reports/overview", nil},
				{"POST", "/api/v1/admin/reports/overview/refresh", map[string]any{"project_id": privID}},
				{"GET", "/api/v1/admin/assets/voice", nil},
				{"GET", "/api/v1/admin/assets/voice/" + ownerPrivTake + "/audio-url", nil},
			} {
				if c, r := e.do(tc.method, tc.path, who.token, tc.body); c != http.StatusForbidden {
					t.Fatalf("non-admin %s %s %s expected 403, got %d %v", who.id, tc.method, tc.path, c, r)
				}
			}
		}
	})

	// -------------------------------------------------------------------------
	// 4. Admin console APIs: view ALL projects/notes/reports/overviews/assets and refresh any/all.
	// -------------------------------------------------------------------------
	t.Run("admin console reads all projects, notes, reports, overviews, filtered voice assets and audio", func(t *testing.T) {
		// GET /api/v1/admin/projects returns all 4 projects regardless of visibility.
		code, resp := e.do("GET", "/api/v1/admin/projects", admin.token, nil)
		if code != http.StatusOK {
			t.Fatalf("admin GET /admin/projects failed: %d %v", code, resp)
		}
		allProjIDs := extractIDs(resp["projects"].([]any), "id")
		for _, want := range []string{privID, invID, pubID, offID} {
			if !allProjIDs[want] {
				t.Fatalf("admin GET /admin/projects missing %s: %v", want, allProjIDs)
			}
		}

		// GET /api/v1/admin/projects/{id}/notes returns owner's private project notes (read-only).
		code, resp = e.do("GET", "/api/v1/admin/projects/"+privID+"/notes", admin.token, nil)
		if code != http.StatusOK {
			t.Fatalf("admin GET /admin/projects/privID/notes failed: %d %v", code, resp)
		}
		notes := resp["notes"].([]any)
		if len(notes) != 1 || notes[0].(map[string]any)["id"] != privNoteID {
			t.Fatalf("expected private note %s, got %v", privNoteID, notes)
		}
		if notes[0].(map[string]any)["can_delete"] != false {
			t.Fatalf("expected admin notes view can_delete=false, got %v", notes[0])
		}
		if c, r := e.do("GET", "/api/v1/admin/projects/01ZZZZZZZZZZZZZZZZZZZZZZZZ/notes", admin.token, nil); c != http.StatusNotFound {
			t.Fatalf("expected 404 for unknown project notes, got %d %v", c, r)
		}

		// GET /api/v1/admin/reports/daily returns all enabled projects (including private & invite_only).
		code, resp = e.do("GET", "/api/v1/admin/reports/daily?date="+today, admin.token, nil)
		if code != http.StatusOK {
			t.Fatalf("admin GET /admin/reports/daily failed: %d %v", code, resp)
		}
		adminRepIDs := extractIDs(resp["report"].(map[string]any)["projects"].([]any), "project_id")
		for _, want := range []string{privID, invID, pubID} {
			if !adminRepIDs[want] {
				t.Fatalf("admin GET /admin/reports/daily missing %s: %v", want, adminRepIDs)
			}
		}
		// Single private project query succeeds; off project returns 409; unknown returns 404.
		if c, r := e.do("GET", "/api/v1/admin/reports/daily?date="+today+"&project_id="+privID, admin.token, nil); c != http.StatusOK {
			t.Fatalf("admin GET /admin/reports/daily privID failed: %d %v", c, r)
		}
		if c, r := e.do("GET", "/api/v1/admin/reports/daily?date="+today+"&project_id="+offID, admin.token, nil); c != http.StatusConflict || r["code"] != "daily_report_off" {
			t.Fatalf("admin GET /admin/reports/daily offID expected 409 daily_report_off, got %d %v", c, r)
		}
		if c, r := e.do("GET", "/api/v1/admin/reports/daily?date="+today+"&project_id=01ZZZZZZZZZZZZZZZZZZZZZZZZ", admin.token, nil); c != http.StatusNotFound {
			t.Fatalf("admin GET /admin/reports/daily unknown expected 404, got %d %v", c, r)
		}

		// GET /api/v1/admin/reports/overview returns all overview-enabled projects.
		code, resp = e.do("GET", "/api/v1/admin/reports/overview", admin.token, nil)
		if code != http.StatusOK {
			t.Fatalf("admin GET /admin/reports/overview failed: %d %v", code, resp)
		}
		adminOvIDs := extractIDs(resp["overview"].(map[string]any)["projects"].([]any), "project_id")
		for _, want := range []string{privID, invID, pubID} {
			if !adminOvIDs[want] {
				t.Fatalf("admin GET /admin/reports/overview missing %s: %v", want, adminOvIDs)
			}
		}
		if c, r := e.do("GET", "/api/v1/admin/reports/overview?project_id="+privID, admin.token, nil); c != http.StatusOK {
			t.Fatalf("admin GET /admin/reports/overview privID failed: %d %v", c, r)
		}
		if c, r := e.do("GET", "/api/v1/admin/reports/overview?project_id="+offID, admin.token, nil); c != http.StatusConflict || r["code"] != "overview_off" {
			t.Fatalf("admin GET /admin/reports/overview offID expected 409 overview_off, got %d %v", c, r)
		}
		if c, r := e.do("GET", "/api/v1/admin/reports/overview?project_id=01ZZZZZZZZZZZZZZZZZZZZZZZZ", admin.token, nil); c != http.StatusNotFound {
			t.Fatalf("admin GET /admin/reports/overview unknown expected 404, got %d %v", c, r)
		}

		// GET /api/v1/admin/assets/voice with project_id filter + transcript + audio download.
		code, resp = e.do("GET", "/api/v1/admin/assets/voice?project_id="+privID, admin.token, nil)
		if code != http.StatusOK {
			t.Fatalf("admin GET /admin/assets/voice?project_id=privID failed: %d %v", code, resp)
		}
		privAssets := resp["assets"].([]any)
		if len(privAssets) != 1 || privAssets[0].(map[string]any)["take_id"] != ownerPrivTake {
			t.Fatalf("expected only %s for project_id=privID, got %v", ownerPrivTake, privAssets)
		}
		a0 := privAssets[0].(map[string]any)
		if a0["project_name"] != "Secret Vault" || !strings.Contains(a0["raw_text"].(string), "secret-token-xyz") {
			t.Fatalf("expected project_name and raw_text preserved, got %v", a0)
		}

		code, resp = e.do("GET", "/api/v1/admin/assets/voice?project_id=unassigned", admin.token, nil)
		if code != http.StatusOK {
			t.Fatalf("admin GET /admin/assets/voice?project_id=unassigned failed: %d %v", code, resp)
		}
		unassignedAssets := resp["assets"].([]any)
		if len(unassignedAssets) != 1 || unassignedAssets[0].(map[string]any)["take_id"] != "take-owner-unassigned-1" {
			t.Fatalf("expected only unassigned take, got %v", unassignedAssets)
		}

		// Admin can presign download URL for another member's archived voice audio.
		code, resp = e.do("GET", "/api/v1/admin/assets/voice/"+ownerPrivTake+"/audio-url", admin.token, nil)
		if code != http.StatusOK {
			t.Fatalf("admin GET /admin/assets/voice/{take_id}/audio-url failed: %d %v", code, resp)
		}
		dlURL, _ := resp["download_url"].(string)
		if dlURL == "" || !strings.Contains(dlURL, ownerPrivTake) {
			t.Fatalf("expected presigned audio download_url containing %s, got %q", ownerPrivTake, dlURL)
		}
	})

	t.Run("admin console refreshes daily reports and overviews (single private project and all enabled)", func(t *testing.T) {
		// Single project daily report refresh (on owner's private project).
		beforePriv := e.calls("Secret Vault")
		beforePub := e.calls("Open Commons")
		code, resp := e.do("POST", "/api/v1/admin/reports/daily/refresh", admin.token, map[string]any{
			"date":       today,
			"project_id": privID,
		})
		if code != http.StatusOK {
			t.Fatalf("admin refresh single daily report failed: %d %v", code, resp)
		}
		if e.calls("Secret Vault") != beforePriv+1 {
			t.Fatalf("expected Secret Vault report calls +1, before=%d after=%d", beforePriv, e.calls("Secret Vault"))
		}
		if e.calls("Open Commons") != beforePub {
			t.Fatalf("single project refresh should not touch Open Commons")
		}

		// All-enabled daily report refresh (project_id omitted).
		beforePriv = e.calls("Secret Vault")
		beforeInv := e.calls("Invite Lab")
		beforePub = e.calls("Open Commons")
		code, resp = e.do("POST", "/api/v1/admin/reports/daily/refresh", admin.token, map[string]any{
			"date": today,
		})
		if code != http.StatusOK {
			t.Fatalf("admin refresh all daily reports failed: %d %v", code, resp)
		}
		if e.calls("Secret Vault") != beforePriv+1 || e.calls("Invite Lab") != beforeInv+1 || e.calls("Open Commons") != beforePub+1 {
			t.Fatalf("expected all 3 enabled projects refreshed, got Secret=%d Invite=%d Open=%d",
				e.calls("Secret Vault")-beforePriv, e.calls("Invite Lab")-beforeInv, e.calls("Open Commons")-beforePub)
		}
		if e.calls("Quiet Archive") != 0 {
			t.Fatalf("disabled project Quiet Archive should never be refreshed")
		}
		if c, r := e.do("POST", "/api/v1/admin/reports/daily/refresh", admin.token, map[string]any{"date": today, "project_id": offID}); c != http.StatusConflict || r["code"] != "daily_report_off" {
			t.Fatalf("expected 409 daily_report_off, got %d %v", c, r)
		}

		// Single project overview refresh (on owner's private project).
		privBeforeRef := len(e.hs.MentalModelRefreshes(memory.ProjectBankID(privID)))
		invBeforeRef := len(e.hs.MentalModelRefreshes(memory.ProjectBankID(invID)))
		code, resp = e.do("POST", "/api/v1/admin/reports/overview/refresh", admin.token, map[string]any{
			"project_id": privID,
		})
		if code != http.StatusOK {
			t.Fatalf("admin refresh single overview failed: %d %v", code, resp)
		}
		if got := len(e.hs.MentalModelRefreshes(memory.ProjectBankID(privID))); got != privBeforeRef+1 {
			t.Fatalf("expected Secret Vault overview refresh +1, got before=%d after=%d", privBeforeRef, got)
		}
		if got := len(e.hs.MentalModelRefreshes(memory.ProjectBankID(invID))); got != invBeforeRef {
			t.Fatalf("single project overview refresh should not touch Invite Lab")
		}

		// All-enabled overview refresh (project_id omitted).
		privBeforeRef = len(e.hs.MentalModelRefreshes(memory.ProjectBankID(privID)))
		invBeforeRef = len(e.hs.MentalModelRefreshes(memory.ProjectBankID(invID)))
		pubBeforeRef := len(e.hs.MentalModelRefreshes(memory.ProjectBankID(pubID)))
		code, resp = e.do("POST", "/api/v1/admin/reports/overview/refresh", admin.token, map[string]any{})
		if code != http.StatusOK {
			t.Fatalf("admin refresh all overviews failed: %d %v", code, resp)
		}
		if len(e.hs.MentalModelRefreshes(memory.ProjectBankID(privID))) != privBeforeRef+1 ||
			len(e.hs.MentalModelRefreshes(memory.ProjectBankID(invID))) != invBeforeRef+1 ||
			len(e.hs.MentalModelRefreshes(memory.ProjectBankID(pubID))) != pubBeforeRef+1 {
			t.Fatalf("expected all 3 enabled overviews refreshed")
		}
		if len(e.hs.MentalModelRefreshes(memory.ProjectBankID(offID))) != 0 {
			t.Fatalf("disabled project overview should never be refreshed")
		}
		if c, r := e.do("POST", "/api/v1/admin/reports/overview/refresh", admin.token, map[string]any{"project_id": offID}); c != http.StatusConflict || r["code"] != "overview_off" {
			t.Fatalf("expected 409 overview_off, got %d %v", c, r)
		}
	})
}

// TestAdminConsoleOverviewDegradedWhenHindsightDisabled checks admin overview
// endpoints degrade cleanly when Hindsight is off, and refresh with no enabled
// projects succeeds cleanly with empty list.
func TestAdminConsoleOverviewDegradedWhenHindsightDisabled(t *testing.T) {
	e := newReportEnvWith(t, false)
	owner := e.login("owner@company.com", "Owner")
	admin := e.login("admin@company.com", "Admin")

	// With zero enabled projects, omitting project_id on admin refresh returns 200 (not 403).
	if code, resp := e.do("POST", "/api/v1/admin/reports/daily/refresh", admin.token, map[string]any{}); code != http.StatusOK {
		t.Fatalf("admin daily refresh with 0 enabled projects expected 200, got %d %v", code, resp)
	}
	if code, resp := e.do("POST", "/api/v1/admin/reports/overview/refresh", admin.token, map[string]any{}); code != http.StatusOK {
		t.Fatalf("admin overview refresh with 0 enabled projects expected 200, got %d %v", code, resp)
	}

	privID := e.createProject(owner, map[string]any{
		"name":             "Degraded Vault",
		"visibility":       "private",
		"overview_enabled": true,
	})["id"].(string)

	// Even when Hindsight is off (PG fallback), admin MCP recall cannot see owner's private project note.
	ownerMCP := e.mcpToken(owner)
	if res, isErr := e.callOverviewMCP(ownerMCP, "save_memory_note", map[string]any{
		"scope":      "project",
		"project_id": privID,
		"title":      "PG Fallback Secret",
		"content":    "top-secret-pg-only-phrase",
	}); isErr {
		t.Fatalf("owner save_memory_note (degraded) failed: %v", res)
	}
	adminMCP := e.mcpToken(admin)
	if res, isErr := e.callOverviewMCP(adminMCP, "recall_memory", map[string]any{
		"query": "top-secret-pg-only-phrase",
		"scope": "all",
	}); isErr {
		t.Fatalf("admin degraded recall_memory failed: %v", res)
	} else if facts := res["facts"].([]any); len(facts) != 0 {
		t.Fatalf("admin degraded PG fallback recall leaked private note: %v", facts)
	}

	code, resp := e.do("POST", "/api/v1/admin/reports/overview/refresh", admin.token, map[string]any{"project_id": privID})
	if code != http.StatusOK {
		t.Fatalf("admin degraded overview refresh expected 200, got %d %v", code, resp)
	}
	ov := resp["overview"].(map[string]any)
	if ov["degraded"] != true || ov["degraded_reason"] != "disabled" {
		t.Fatalf("expected degraded/disabled overview, got %v", ov)
	}
}

func extractIDs(list []any, key string) map[string]bool {
	out := make(map[string]bool, len(list))
	for _, raw := range list {
		if m, ok := raw.(map[string]any); ok {
			if id, ok := m[key].(string); ok {
				out[id] = true
			}
		}
	}
	return out
}
