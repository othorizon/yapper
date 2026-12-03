package server_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/config"
	icrypto "github.com/blurt/team-server/internal/crypto"
	"github.com/blurt/team-server/internal/db"
	"github.com/blurt/team-server/internal/server"
	"github.com/blurt/team-server/internal/storage"
)

type memOSS struct {
	mu      sync.Mutex
	objects map[string][]byte
	uploads map[string]string
}

func newMemOSS() *memOSS {
	return &memOSS{
		objects: map[string][]byte{},
		uploads: map[string]string{},
	}
}

func (m *memOSS) Configured() bool { return true }

func (m *memOSS) PresignPut(key, contentType string, ttl time.Duration) (string, map[string]string, error) {
	return "https://mock-oss.local/put/" + key, map[string]string{"Content-Type": contentType}, nil
}

func (m *memOSS) PresignGet(key string, ttl time.Duration) (string, error) {
	return "https://mock-oss.local/get/" + key, nil
}

func (m *memOSS) InitMultipart(ctx context.Context, key, contentType string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := "mp-" + fmt.Sprintf("%d", len(m.uploads)+1)
	m.uploads[id] = key
	return id, nil
}

func (m *memOSS) PresignUploadPart(key, uploadID string, partNumber int, ttl time.Duration) (string, error) {
	return fmt.Sprintf("https://mock-oss.local/part/%s?uploadId=%s&partNumber=%d", key, uploadID, partNumber), nil
}

func (m *memOSS) CompleteMultipart(ctx context.Context, key, uploadID string, parts []storage.CompletedPart) (string, error) {
	return fmt.Sprintf("etag-mp-%d", len(parts)), nil
}

func (m *memOSS) PutObject(ctx context.Context, key, contentType string, data []byte) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]byte, len(data))
	copy(cp, data)
	m.objects[key] = cp
	return "etag-put", nil
}

func (m *memOSS) GetObject(ctx context.Context, key string) ([]byte, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.objects[key]
	if !ok {
		return nil, "", fmt.Errorf("not found: %s", key)
	}
	return d, "image/png", nil
}

func (m *memOSS) HasKey(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.objects[key]
	return ok
}

func testWAVBytes() []byte {
	sampleRate := uint32(16000)
	byteRate := sampleRate * 2
	dataSize := byteRate * 2 // 2 seconds
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+dataSize))
	buf.WriteString("WAVEfmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, sampleRate)
	_ = binary.Write(&buf, binary.LittleEndian, byteRate)
	_ = binary.Write(&buf, binary.LittleEndian, uint16(2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, dataSize)
	buf.Write(make([]byte, dataSize))
	return buf.Bytes()
}

func TestEndToEndTeamServer(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://blurt:blurt_dev_password@127.0.0.1:54329/blurt_team?sslmode=disable"
	}
	ctx := context.Background()
	pool, err := db.Connect(ctx, dbURL)
	if err != nil {
		t.Skipf("PostgreSQL not reachable at %s (%v); start via `docker compose up -d postgres`", dbURL, err)
	}
	defer pool.Close()

	// Reset tables cleanly for deterministic runs
	_, _ = pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	// Mock DashScope upstream server (handles qwen3-asr-flash, deepseek-v4.1-flash, qwen3.6-flash)
	mockDashScope := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-test-dashscope" {
			http.Error(w, "bad api key", http.StatusUnauthorized)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(raw, &req)
		model, _ := req["model"].(string)

		w.Header().Set("Content-Type", "application/json")
		switch model {
		case "qwen3-asr-flash":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{"content": "嗯 我们 明天 下午 三点 开会"}},
				},
				"usage": map[string]any{"seconds": 2.4},
			})
		case "qwen3.6-flash":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{"content": "Screenshot shows a 500 error banner on the checkout button."}},
				},
				"usage": map[string]any{"prompt_tokens": 80, "completion_tokens": 20, "total_tokens": 100},
			})
		default:
			// Distinguish Cloud Organize prompt vs Dictation Polish
			if strings.Contains(string(raw), "attach_file_ids") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{
						{"message": map[string]any{
							"content": `{"summary":"Checkout error captured","items":[{"title":"Fix checkout 500 error","kind":"issue","body_md":"Repro: click checkout","quote":"checkout broken","severity":"high","attach_file_ids":[]}]}`,
						}},
					},
					"usage": map[string]any{"prompt_tokens": 120, "completion_tokens": 60, "total_tokens": 180},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{"content": "我们明天下午三点开会。"}},
				},
				"usage": map[string]any{"prompt_tokens": 50, "completion_tokens": 15, "total_tokens": 65},
			})
		}
	}))
	defer mockDashScope.Close()

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	cfg.DevLocalAuth = true
	cfg.InitialAdminEmails = map[string]struct{}{"admin@team.local": {}}
	cfg.DashScopeBaseURL = mockDashScope.URL
	cfg.DashScopeAPIKey = "sk-test-dashscope"
	cfg.DefaultTokenLimit = 5000
	cfg.DefaultASRSecondsLimit = 60

	ossMock := newMemOSS()
	app := server.NewApp(cfg, pool, ossMock, nil)
	defer app.Close()

	ts := httptest.NewServer(app.Router)
	defer ts.Close()
	cfg.PublicBaseURL = ts.URL

	doJSON := func(method, path, token string, body any, extraHeaders map[string]string) (*http.Response, map[string]any) {
		t.Helper()
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, ts.URL+path, rdr)
		if err != nil {
			t.Fatalf("new req: %v", err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("do %s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp, out
	}

	// 1. Login admin & member via dev-login + verify refresh rotation & desktop PKCE exchange
	resp, adminLogin := doJSON("POST", "/api/v1/auth/dev-login", "", map[string]any{"email": "admin@team.local", "display_name": "Alice Admin"}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("admin login failed: %d %v", resp.StatusCode, adminLogin)
	}
	adminTokens := adminLogin["tokens"].(map[string]any)
	adminJWT := adminTokens["access_token"].(string)
	adminRT := adminTokens["refresh_token"].(string)
	adminUser := adminLogin["user"].(map[string]any)
	if adminUser["role"] != "admin" {
		t.Fatalf("expected initial admin role, got %v", adminUser["role"])
	}

	// Verify refresh token rotation
	resp, rot := doJSON("POST", "/api/v1/auth/refresh", "", map[string]any{"refresh_token": adminRT}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("refresh failed: %d %v", resp.StatusCode, rot)
	}
	// Reusing old refresh token must fail
	resp, _ = doJSON("POST", "/api/v1/auth/refresh", "", map[string]any{"refresh_token": adminRT}, nil)
	if resp.StatusCode != 401 {
		t.Fatalf("expected 401 reusing rotated refresh token, got %d", resp.StatusCode)
	}

	// Verify desktop PKCE one-time code handoff
	verifier, _ := icrypto.RandomToken(32)
	uObj, _ := app.Auth.UpsertOIDCUser(ctx, "https://eat.example.com", "sub-bob", "bob@team.local", "Bob Member", "")
	dc, err := app.Auth.IssueDesktopCode(uObj.UserID, icrypto.PKCES256Challenge(verifier))
	if err != nil {
		t.Fatalf("IssueDesktopCode: %v", err)
	}
	resp, bobEx := doJSON("POST", "/api/v1/auth/desktop/exchange", "", map[string]any{"code": dc, "code_verifier": verifier, "device_name": "Bob Mac"}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("desktop exchange failed: %d %v", resp.StatusCode, bobEx)
	}
	bobJWT := bobEx["tokens"].(map[string]any)["access_token"].(string)
	bobID := uObj.UserID.String()

	// 2. Verify bootstrap returns Bailian defaults
	resp, boot := doJSON("GET", "/api/v1/bootstrap", bobJWT, nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("bootstrap failed: %d %v", resp.StatusCode, boot)
	}
	defaults := boot["models"].(map[string]any)["defaults"].(map[string]any)
	if defaults["asr"] != "qwen3-asr-flash" || defaults["polish"] != "deepseek-v4.1-flash" || defaults["vision"] != "qwen3.6-flash" {
		t.Fatalf("unexpected defaults: %v", defaults)
	}

	// 3. ASR + Polish proxy -> voice_assets archival + usage_ledger
	takeID := "d-20261202-170000-abcd"
	wavB64 := "data:audio/wav;base64," + base64.StdEncoding.EncodeToString(testWAVBytes())
	resp, asrOut := doJSON("POST", "/api/v1/proxy/asr/chat/completions", bobJWT, map[string]any{
		"model": "qwen3-asr-flash",
		"messages": []map[string]any{
			{"role": "user", "content": []map[string]any{{"type": "input_audio", "input_audio": map[string]string{"data": wavB64}}}},
		},
	}, map[string]string{"X-Blurt-Take-Id": takeID, "X-Blurt-Source-Type": "dictation"})
	if resp.StatusCode != 200 {
		t.Fatalf("ASR proxy failed: %d %v", resp.StatusCode, asrOut)
	}

	resp, polOut := doJSON("POST", "/api/v1/proxy/chat/completions", bobJWT, map[string]any{
		"model": "deepseek-v4.1-flash",
		"messages": []map[string]any{
			{"role": "user", "content": "嗯 我们 明天 下午 三点 开会"},
		},
	}, map[string]string{"X-Blurt-Take-Id": takeID, "X-Blurt-Stage": "final"})
	if resp.StatusCode != 200 {
		t.Fatalf("Polish proxy failed: %d %v", resp.StatusCode, polOut)
	}

	// Wait briefly for async voice asset worker to flush
	var foundAsset map[string]any
	for i := 0; i < 30; i++ {
		_, vaResp := doJSON("GET", "/api/v1/assets/voice", bobJWT, nil, nil)
		arr := vaResp["assets"].([]any)
		if len(arr) > 0 {
			a := arr[0].(map[string]any)
			if a["raw_text"] != "" && a["polished_text"] != "" && a["audio_path"] != "" {
				foundAsset = a
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if foundAsset == nil {
		t.Fatal("expected voice_assets row with audio_path, raw_text, and polished_text")
	}
	audioPath := foundAsset["audio_path"].(string)
	if !strings.HasPrefix(audioPath, "users/"+bobID+"/asr-audio/") || !ossMock.HasKey(audioPath) {
		t.Fatalf("expected archived WAV in user OSS folder, got %q", audioPath)
	}

	// Finalize with manual correction
	resp, fin := doJSON("POST", "/api/v1/assets/voice/finalize", bobJWT, map[string]any{
		"take_id":        takeID,
		"corrected_text": "我们明天下午三点半开会。",
		"metadata":       map[string]any{"app": "Slack"},
	}, nil)
	if resp.StatusCode != 200 || fin["asset"].(map[string]any)["corrected_text"] != "我们明天下午三点半开会。" {
		t.Fatalf("finalize failed: %d %v", resp.StatusCode, fin)
	}

	// 4. OSS Presigned Direct Upload (single + dedup + multipart) & ACL-checked Download
	resp, pre := doJSON("POST", "/api/v1/storage/presign-upload", adminJWT, map[string]any{
		"category":     "screenshot",
		"filename":     "bug.png",
		"content_type": "image/png",
		"size_bytes":   1024,
		"sha256":       "deadbeef01",
	}, nil)
	if resp.StatusCode != 200 || pre["mode"] != "single" {
		t.Fatalf("presign single failed: %d %v", resp.StatusCode, pre)
	}
	fileID := pre["file_id"].(string)
	_, _ = ossMock.PutObject(ctx, pre["object_key"].(string), "image/png", []byte("fake-png-bytes"))
	resp, com := doJSON("POST", "/api/v1/storage/commit", adminJWT, map[string]any{"file_id": fileID, "etag": "e1", "size_bytes": 1024}, nil)
	if resp.StatusCode != 200 || com["file"].(map[string]any)["status"] != "committed" {
		t.Fatalf("commit failed: %d %v", resp.StatusCode, com)
	}
	// Deduplication hit
	resp, dedup := doJSON("POST", "/api/v1/storage/presign-upload", adminJWT, map[string]any{
		"category": "screenshot", "filename": "bug-copy.png", "content_type": "image/png", "size_bytes": 1024, "sha256": "deadbeef01",
	}, nil)
	if resp.StatusCode != 200 || dedup["deduplicated"] != true || dedup["file_id"] != fileID {
		t.Fatalf("expected dedup hit, got %v", dedup)
	}
	// Multipart (>16 MiB)
	resp, mpPre := doJSON("POST", "/api/v1/storage/presign-upload", adminJWT, map[string]any{
		"category": "recording", "filename": "rec.mp4", "content_type": "video/mp4", "size_bytes": 20 * 1024 * 1024,
	}, nil)
	if resp.StatusCode != 200 || mpPre["mode"] != "multipart" || len(mpPre["parts"].([]any)) != 3 {
		t.Fatalf("expected 3 multipart chunks, got %v", mpPre)
	}
	resp, _ = doJSON("POST", "/api/v1/storage/commit", adminJWT, map[string]any{
		"file_id": mpPre["file_id"],
		"parts": []map[string]any{
			{"part_number": 1, "etag": "p1"},
			{"part_number": 2, "etag": "p2"},
			{"part_number": 3, "etag": "p3"},
		},
	}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("multipart commit failed: %d", resp.StatusCode)
	}

	// 5. Two-Level ACL on Projects & Items + Optimistic Lock + Shared Attachment Download
	resp, projResp := doJSON("POST", "/api/v1/projects", adminJWT, map[string]any{"name": "Checkout", "key": "CHK"}, nil)
	if resp.StatusCode != 201 {
		t.Fatalf("create project failed: %d %v", resp.StatusCode, projResp)
	}
	projID := projResp["project"].(map[string]any)["id"].(string)

	resp, itemResp := doJSON("POST", "/api/v1/items", adminJWT, map[string]any{
		"project_id":  projID,
		"title":       "Private checkout issue",
		"kind":        "issue",
		"attachments": []map[string]any{{"file_id": fileID, "kind": "frame", "filename": "bug.png"}},
	}, nil)
	if resp.StatusCode != 201 {
		t.Fatalf("create item failed: %d %v", resp.StatusCode, itemResp)
	}
	itemID := itemResp["item"].(map[string]any)["id"].(string)

	// Bob cannot read private item or its attachment
	resp, _ = doJSON("GET", "/api/v1/items/"+itemID, bobJWT, nil, nil)
	if resp.StatusCode != 403 {
		t.Fatalf("expected 403 for private item, got %d", resp.StatusCode)
	}
	resp, _ = doJSON("GET", "/api/v1/storage/presign-download?file_id="+fileID, bobJWT, nil, nil)
	if resp.StatusCode != 403 {
		t.Fatalf("expected 403 for unshared attachment, got %d", resp.StatusCode)
	}

	// Share item to Bob as read-only
	resp, _ = doJSON("PUT", "/api/v1/items/"+itemID+"/shares", adminJWT, map[string]any{"target_user_id": bobID, "permission": "read"}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("share read failed: %d", resp.StatusCode)
	}
	resp, _ = doJSON("GET", "/api/v1/items/"+itemID, bobJWT, nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("expected 200 reading shared item, got %d", resp.StatusCode)
	}
	resp, _ = doJSON("GET", "/api/v1/storage/presign-download?file_id="+fileID, bobJWT, nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("expected 200 downloading shared attachment, got %d", resp.StatusCode)
	}
	// Bob cannot write on read-only share
	resp, _ = doJSON("PATCH", "/api/v1/items/"+itemID, bobJWT, map[string]any{"title": "Illegal edit"}, nil)
	if resp.StatusCode != 403 {
		t.Fatalf("expected 403 on read-only edit, got %d", resp.StatusCode)
	}

	// Bob CAN hand off a read-only shared item and gets presigned attachment & note URLs without mutating state
	resp, bobHandoff := doJSON("POST", "/api/v1/handoff", bobJWT, map[string]any{
		"item_ids": []string{itemID},
		"lang":     "zh",
		"mark":     true,
	}, nil)
	if resp.StatusCode != 200 || bobHandoff["ok"] != true {
		t.Fatalf("bob read-only handoff failed: %d %v", resp.StatusCode, bobHandoff)
	}
	if !strings.Contains(bobHandoff["url"].(string), "https://mock-oss.local/get/") {
		t.Fatalf("expected presigned OSS note URL, got %v", bobHandoff["url"])
	}
	if !strings.Contains(bobHandoff["full"].(string), "https://mock-oss.local/get/") {
		t.Fatalf("expected presigned attachment URL in full text, got %v", bobHandoff["full"])
	}
	_, itemAfterBobHandoff := doJSON("GET", "/api/v1/items/"+itemID, adminJWT, nil, nil)
	if itemAfterBobHandoff["item"].(map[string]any)["state"] != "new" {
		t.Fatalf("read-only handoff must not mutate state, got %v", itemAfterBobHandoff["item"])
	}

	// Pending attachment blocks handoff with 409 attachments_not_ready
	resp, pendingPre := doJSON("POST", "/api/v1/storage/presign-upload", adminJWT, map[string]any{
		"category": "screenshot", "filename": "pending.png", "content_type": "image/png", "size_bytes": 512,
	}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("pending presign failed: %d", resp.StatusCode)
	}
	pendingFID := pendingPre["file_id"].(string)
	clientULID := "01JC0000000000000123456789"
	resp, clientItemResp := doJSON("POST", "/api/v1/items", adminJWT, map[string]any{
		"id":          clientULID,
		"title":       "Client ULID item",
		"kind":        "note",
		"attachments": []map[string]any{{"file_id": pendingFID, "kind": "frame", "filename": "pending.png"}},
	}, nil)
	if resp.StatusCode != 201 || clientItemResp["item"].(map[string]any)["id"] != clientULID {
		t.Fatalf("client ULID create failed: %d %v", resp.StatusCode, clientItemResp)
	}
	// Idempotent duplicate POST with same ULID returns existing item
	resp, dupItemResp := doJSON("POST", "/api/v1/items", adminJWT, map[string]any{
		"id":    clientULID,
		"title": "Client ULID item",
	}, nil)
	if resp.StatusCode != 201 || dupItemResp["item"].(map[string]any)["id"] != clientULID {
		t.Fatalf("idempotent ULID create failed: %d %v", resp.StatusCode, dupItemResp)
	}
	resp, notReady := doJSON("POST", "/api/v1/handoff", adminJWT, map[string]any{"item_ids": []string{clientULID}, "lang": "en"}, nil)
	if resp.StatusCode != 409 || notReady["code"] != "attachments_not_ready" {
		t.Fatalf("expected 409 attachments_not_ready, got %d %v", resp.StatusCode, notReady)
	}
	// Commit pending file -> owner handoff succeeds and marks state=handed_off
	_, _ = ossMock.PutObject(ctx, pendingPre["object_key"].(string), "image/png", []byte("png"))
	resp, _ = doJSON("POST", "/api/v1/storage/commit", adminJWT, map[string]any{"file_id": pendingFID, "etag": "e2", "size_bytes": 512}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("commit pending failed: %d", resp.StatusCode)
	}
	resp, ownerHandoff := doJSON("POST", "/api/v1/handoff", adminJWT, map[string]any{
		"item_ids": []string{clientULID},
		"lang":     "en",
		"mark":     true,
	}, nil)
	if resp.StatusCode != 200 || ownerHandoff["ok"] != true {
		t.Fatalf("owner handoff failed: %d %v", resp.StatusCode, ownerHandoff)
	}
	_, clientAfterHandoff := doJSON("GET", "/api/v1/items/"+clientULID, adminJWT, nil, nil)
	if clientAfterHandoff["item"].(map[string]any)["state"] != "handed_off" {
		t.Fatalf("expected owner handoff to mark handed_off, got %v", clientAfterHandoff["item"])
	}

	// Upgrade project share to write -> Bob can edit via 2-level ACL (max of item=read, project=write -> write)
	resp, _ = doJSON("PUT", "/api/v1/projects/"+projID+"/shares", adminJWT, map[string]any{"target_user_id": bobID, "permission": "write"}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("project share write failed: %d", resp.StatusCode)
	}
	resp, upd := doJSON("PATCH", "/api/v1/items/"+itemID, bobJWT, map[string]any{"title": "Updated by Bob", "expected_version": 1}, nil)
	if resp.StatusCode != 200 || upd["item"].(map[string]any)["version"].(float64) != 2 {
		t.Fatalf("expected write success v2, got %d %v", resp.StatusCode, upd)
	}
	// Stale version returns 409 Conflict
	resp, _ = doJSON("PATCH", "/api/v1/items/"+itemID, bobJWT, map[string]any{"title": "Stale", "expected_version": 1}, nil)
	if resp.StatusCode != 409 {
		t.Fatalf("expected 409 conflict on stale version, got %d", resp.StatusCode)
	}

	// 6. Streamable HTTP MCP (/mcp) with personal Bearer token
	resp, mcpTokResp := doJSON("POST", "/api/v1/auth/mcp-tokens", bobJWT, map[string]any{"name": "Bob Claude"}, nil)
	if resp.StatusCode != 201 {
		t.Fatalf("create mcp token failed: %d %v", resp.StatusCode, mcpTokResp)
	}
	bobMCPToken := mcpTokResp["token"].(string)

	resp, mcpInit := doJSON("POST", "/mcp", bobMCPToken, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"}, nil)
	if resp.StatusCode != 200 || mcpInit["error"] != nil {
		t.Fatalf("mcp initialize failed: %d %v", resp.StatusCode, mcpInit)
	}
	resp, mcpMark := doJSON("POST", "/mcp", bobMCPToken, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "mark_fixed",
			"arguments": map[string]any{"uid": itemID, "commit": "abc123", "note": "Fixed via MCP"},
		},
	}, nil)
	if resp.StatusCode != 200 || mcpMark["result"].(map[string]any)["isError"] == true {
		t.Fatalf("mcp mark_fixed failed: %d %v", resp.StatusCode, mcpMark)
	}
	_, verifyItem := doJSON("GET", "/api/v1/items/"+itemID, adminJWT, nil, nil)
	if verifyItem["item"].(map[string]any)["state"] != "to_verify" {
		t.Fatalf("expected state=to_verify after MCP mark_fixed, got %v", verifyItem)
	}

	// 7. Cloud Organize async worker (Vision + DeepSeek -> creates structured item)
	resp, orgResp := doJSON("POST", "/api/v1/organize/jobs", adminJWT, map[string]any{
		"job_type":  "cards",
		"project_id": projID,
		"cards": []map[string]any{
			{"type": "shot", "text": "checkout broken", "file_id": fileID},
		},
	}, nil)
	if resp.StatusCode != 202 {
		t.Fatalf("organize submit failed: %d %v", resp.StatusCode, orgResp)
	}
	jobID := orgResp["job"].(map[string]any)["id"].(string)
	var orgDone map[string]any
	for i := 0; i < 40; i++ {
		_, jr := doJSON("GET", "/api/v1/organize/jobs/"+jobID, adminJWT, nil, nil)
		j := jr["job"].(map[string]any)
		if j["status"] == "done" {
			orgDone = j
			break
		}
		if j["status"] == "failed" {
			t.Fatalf("organize job failed: %v", j)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if orgDone == nil || len(orgDone["result_item_ids"].([]any)) != 1 {
		t.Fatalf("expected organize job done with 1 item, got %v", orgDone)
	}

	// 8. Admin quota enforcement -> set Bob token_limit to 1 -> next polish returns 402 quota_exceeded
	resp, _ = doJSON("PATCH", "/api/v1/admin/users/"+bobID, adminJWT, map[string]any{"token_limit": 1}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("admin update user failed: %d", resp.StatusCode)
	}
	resp, qErr := doJSON("POST", "/api/v1/proxy/chat/completions", bobJWT, map[string]any{
		"model":    "deepseek-v4.1-flash",
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	}, nil)
	if resp.StatusCode != 402 || qErr["code"] != "quota_exceeded" {
		t.Fatalf("expected 402 quota_exceeded, got %d %v", resp.StatusCode, qErr)
	}

	// Non-admin cannot access admin routes
	resp, _ = doJSON("GET", "/api/v1/admin/users", bobJWT, nil, nil)
	if resp.StatusCode != 403 {
		t.Fatalf("expected 403 for member hitting admin route, got %d", resp.StatusCode)
	}

	// Validate desktop callback validation helper directly
	if err := auth.ValidateDesktopCallback("https://evil.com/cb"); err == nil {
		t.Fatal("expected non-loopback desktop callback rejected")
	}
	if err := auth.ValidateDesktopCallback("http://127.0.0.1:43210/callback"); err != nil {
		t.Fatalf("expected loopback callback accepted, got %v", err)
	}
}
