package server_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/config"
	icrypto "github.com/blurt/team-server/internal/crypto"
	"github.com/blurt/team-server/internal/db"
	"github.com/blurt/team-server/internal/httpx"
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

func (m *memOSS) PresignGetWithParams(key string, ttl time.Duration, params map[string]string) (string, error) {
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
		return nil, "", fmt.Errorf("%s: %w", key, storage.ErrObjectNotFound)
	}
	return d, "image/png", nil
}

func (m *memOSS) DeleteObject(ctx context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, key)
	return nil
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
	dbURL := testDatabaseURL(t)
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
			transcript := "嗯 我们 明天 下午 三点 开会"
			if strings.Contains(string(raw), "context-echo-test") {
				transcript = "context-echo-test"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{"content": transcript}},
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
	adminLogin := devLogin(t, ts.URL, "admin@team.local", "Alice Admin")
	adminJWT := adminLogin.Tokens.AccessToken
	adminRT := adminLogin.Tokens.RefreshToken
	if adminLogin.User.Role != "admin" {
		t.Fatalf("expected initial admin role, got %v", adminLogin.User.Role)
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

	// 2. Verify bootstrap returns Bailian defaults and unified ASR endpoint
	resp, boot := doJSON("GET", "/api/v1/bootstrap", bobJWT, nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("bootstrap failed: %d %v", resp.StatusCode, boot)
	}
	modelsMap := boot["models"].(map[string]any)
	if modelsMap["asr_base_url"] != ts.URL+"/api/v1/asr/transcribe" {
		t.Fatalf("unexpected asr_base_url: %v", modelsMap["asr_base_url"])
	}
	defaults := modelsMap["defaults"].(map[string]any)
	if defaults["asr"] != "qwen3-asr-flash" || defaults["polish"] != "deepseek-v4.1-flash" || defaults["vision"] != "qwen3.6-flash" {
		t.Fatalf("unexpected defaults: %v", defaults)
	}

	// 3. Unified ASR + Polish proxy -> voice_assets archival + usage_ledger
	takeID := "d-20261202-170000-abcd"
	resp, asrOut := postASRTranscribe(t, ts.URL, bobJWT, testWAVBytes(), map[string]string{
		"model":          "qwen3-asr-flash",
		"take_id":        takeID,
		"source_type":    "dictation",
		"context_before": "context-echo-test",
	})
	if resp.StatusCode != 200 || asrOut["ok"] != true || asrOut["retried"] != true || asrOut["echo"] != true || asrOut["text"] != "嗯 我们 明天 下午 三点 开会" {
		t.Fatalf("ASR transcribe failed: %d %v", resp.StatusCode, asrOut)
	}

	resp, polOut := doJSON("POST", "/api/v1/proxy/chat/completions", bobJWT, map[string]any{
		"model": "stale-legacy-model-ignored-by-server",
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
	if foundAsset["raw_text"] != "嗯 我们 明天 下午 三点 开会" || foundAsset["duration_ms"] != float64(2000) {
		t.Fatalf("expected only final words and one WAV duration, got %v", foundAsset)
	}
	if foundAsset["project_memory_status"] != "unassigned" || foundAsset["project_id"] != nil {
		t.Fatalf("expected proxied take Unassigned, got %v", foundAsset)
	}
	if _, ok := foundAsset["team_memory_status"]; ok {
		t.Fatalf("proxied take still carries team_memory_status: %v", foundAsset)
	}
	var charges, seconds int
	if err := pool.QueryRow(ctx, "SELECT count(*), sum(asr_seconds) FROM usage_ledger WHERE take_id=$1 AND job_type='asr'", takeID).Scan(&charges, &seconds); err != nil || charges != 1 || seconds != 3 {
		t.Fatalf("expected one charge for 2.4 upstream seconds, got %d charges, %d seconds, %v", charges, seconds, err)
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
	resp, projResp := doJSON("POST", "/api/v1/projects", adminJWT, map[string]any{"name": "Checkout", "key": "CHK", "visibility": "invite_only"}, nil)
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

	// Bob CAN hand off a read-only shared item and gets short /h/{token} note & attachment URLs without mutating state
	resp, bobHandoff := doJSON("POST", "/api/v1/handoff", bobJWT, map[string]any{
		"item_ids": []string{itemID},
		"lang":     "zh",
		"mark":     true,
	}, nil)
	if resp.StatusCode != 200 || bobHandoff["ok"] != true {
		t.Fatalf("bob read-only handoff failed: %d %v", resp.StatusCode, bobHandoff)
	}
	bobHandoffToken, _ := bobHandoff["token"].(string)
	if !strings.HasPrefix(bobHandoffToken, "blt_ho_") || bobHandoff["allow_write"] != false {
		t.Fatalf("expected read-only blt_ho_ token for bob handoff, got %v", bobHandoff)
	}
	wantBobNoteURL := ts.URL + "/h/" + bobHandoffToken
	if bobHandoff["url"].(string) != wantBobNoteURL {
		t.Fatalf("expected short handoff note URL %q, got %v", wantBobNoteURL, bobHandoff["url"])
	}
	wantBobFileURL := ts.URL + "/h/" + bobHandoffToken + "/f/" + fileID + "/bug.png"
	if !strings.Contains(bobHandoff["full"].(string), wantBobFileURL) {
		t.Fatalf("expected short attachment URL %q in full text, got %v", wantBobFileURL, bobHandoff["full"])
	}
	bobInstr := bobHandoff["instruction"].(string)
	if strings.Contains(bobInstr, "mark_fixed") || !strings.Contains(bobInstr, `curl -sS "`+wantBobNoteURL+`"`) || strings.Contains(bobInstr, "-o ") {
		t.Fatalf("expected short MCP-free stdout curl instruction, got %v", bobInstr)
	}
	// GET /h/{token} renders Chinese note (from stored token lang without ?lang=zh) with no-store & no-referrer headers
	noRedirectClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	bobNoteResp, err := noRedirectClient.Get(wantBobNoteURL)
	if err != nil {
		t.Fatalf("GET /h/{token} failed: %v", err)
	}
	bobNoteBody, _ := io.ReadAll(bobNoteResp.Body)
	_ = bobNoteResp.Body.Close()
	if bobNoteResp.StatusCode != 200 ||
		bobNoteResp.Header.Get("Cache-Control") != "no-store" ||
		bobNoteResp.Header.Get("Referrer-Policy") != "no-referrer" ||
		bobNoteResp.Header.Get("X-Content-Type-Options") != "nosniff" ||
		bobNoteResp.Header.Get("Content-Security-Policy") != "default-src 'none'; sandbox" {
		t.Fatalf("unexpected /h/{token} response: status=%d headers=%v body=%s", bobNoteResp.StatusCode, bobNoteResp.Header, string(bobNoteBody))
	}
	if !strings.Contains(string(bobNoteBody), "> 仅可查看，有效期至") || !strings.Contains(string(bobNoteBody), wantBobFileURL) || strings.Contains(string(bobNoteBody), "## Agent API") {
		t.Fatalf("expected zh read-only note with short file URL from /h/{token}, got:\n%s", string(bobNoteBody))
	}
	// ?lang=en overrides the stored zh language on the token
	bobEnResp, err := noRedirectClient.Get(wantBobNoteURL + "?lang=en")
	if err != nil {
		t.Fatalf("GET /h/{token}?lang=en failed: %v", err)
	}
	bobEnBody, _ := io.ReadAll(bobEnResp.Body)
	_ = bobEnResp.Body.Close()
	if bobEnResp.StatusCode != 200 || !strings.Contains(string(bobEnBody), "> View only. Valid until") {
		t.Fatalf("expected en override on /h/{token}?lang=en, got %d:\n%s", bobEnResp.StatusCode, string(bobEnBody))
	}
	// Unmatched /h/* path returns JSON 404 with security headers (never SPA HTML)
	nfResp, err := noRedirectClient.Get(ts.URL + "/h/x/y/z/w")
	if err != nil {
		t.Fatalf("GET unmatched /h/* failed: %v", err)
	}
	nfBody, _ := io.ReadAll(nfResp.Body)
	_ = nfResp.Body.Close()
	if nfResp.StatusCode != http.StatusNotFound ||
		!strings.Contains(nfResp.Header.Get("Content-Type"), "application/json") ||
		nfResp.Header.Get("Cache-Control") != "no-store" ||
		nfResp.Header.Get("Referrer-Policy") != "no-referrer" ||
		nfResp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("expected JSON 404 with security headers on /h/x/y/z/w, got %d headers=%v body=%s", nfResp.StatusCode, nfResp.Header, string(nfBody))
	}
	// GET /h/{token}/f/{fileID}/{filename} redirects (302) to presigned OSS URL with no-store & no-referrer
	bobFileResp, err := noRedirectClient.Get(wantBobFileURL)
	if err != nil {
		t.Fatalf("GET /h/{token}/f/{fileID}/{filename} failed: %v", err)
	}
	_ = bobFileResp.Body.Close()
	if bobFileResp.StatusCode != http.StatusFound ||
		!strings.Contains(bobFileResp.Header.Get("Location"), "https://mock-oss.local/get/") ||
		bobFileResp.Header.Get("Cache-Control") != "no-store" ||
		bobFileResp.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("unexpected /h/{token}/f redirect: status=%d headers=%v", bobFileResp.StatusCode, bobFileResp.Header)
	}
	// Read-only handoff token can fetch fresh links via Agent API, but cannot report or patch
	resp, bobAgentHandoff := doJSON("GET", "/api/v1/agent/handoff", bobHandoffToken, nil, nil)
	if resp.StatusCode != 200 || bobAgentHandoff["allow_write"] != false {
		t.Fatalf("expected 200 read-only agent handoff, got %d %v", resp.StatusCode, bobAgentHandoff)
	}
	resp, bobAgentReport := doJSON("POST", "/api/v1/agent/items/"+itemID+"/report", bobHandoffToken, map[string]any{"status": "fixed", "note": "should fail"}, nil)
	if resp.StatusCode != 403 || bobAgentReport["code"] != "read_only_token" {
		t.Fatalf("expected 403 read_only_token on read-only report, got %d %v", resp.StatusCode, bobAgentReport)
	}
	resp, bobAgentPatch := doJSON("PATCH", "/api/v1/agent/items/"+itemID, bobHandoffToken, map[string]any{"body_md": "illegal"}, nil)
	if resp.StatusCode != 403 || bobAgentPatch["code"] != "read_only_token" {
		t.Fatalf("expected 403 read_only_token on read-only patch, got %d %v", resp.StatusCode, bobAgentPatch)
	}
	_, itemAfterBobHandoff := doJSON("GET", "/api/v1/items/"+itemID, adminJWT, nil, nil)
	if itemAfterBobHandoff["item"].(map[string]any)["state"] != "new" {
		t.Fatalf("read-only handoff must not mutate state, got %v", itemAfterBobHandoff["item"])
	}
	// Real-time ACL enforcement: removing Bob's item share immediately revokes access via Bob's existing handoff token
	resp, _ = doJSON("DELETE", "/api/v1/items/"+itemID+"/shares/"+bobID, adminJWT, nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("remove item share failed: %d", resp.StatusCode)
	}
	resp, _ = doJSON("GET", "/api/v1/agent/items/"+itemID, bobHandoffToken, nil, nil)
	if resp.StatusCode != 403 {
		t.Fatalf("expected 403 after revoking share for existing handoff token, got %d", resp.StatusCode)
	}
	bobRevokedFileResp, err := noRedirectClient.Get(wantBobFileURL)
	if err != nil {
		t.Fatalf("GET revoked /h/{token}/f failed: %v", err)
	}
	_ = bobRevokedFileResp.Body.Close()
	if bobRevokedFileResp.StatusCode != 403 {
		t.Fatalf("expected 403 on /h/{token}/f after revoking share, got %d", bobRevokedFileResp.StatusCode)
	}
	// Restore Bob's read share for subsequent project-level upgrade check
	resp, _ = doJSON("PUT", "/api/v1/items/"+itemID+"/shares", adminJWT, map[string]any{"target_user_id": bobID, "permission": "read"}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("restore read share failed: %d", resp.StatusCode)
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
	ownerHandoffToken, _ := ownerHandoff["token"].(string)
	ownerHandoffTokenID, _ := ownerHandoff["token_id"].(string)
	if !strings.HasPrefix(ownerHandoffToken, "blt_ho_") || ownerHandoff["allow_write"] != true || ownerHandoffTokenID == "" {
		t.Fatalf("expected writable blt_ho_ token on owner handoff, got %v", ownerHandoff)
	}
	_, clientAfterHandoff := doJSON("GET", "/api/v1/items/"+clientULID, adminJWT, nil, nil)
	if clientAfterHandoff["item"].(map[string]any)["state"] != "handed_off" {
		t.Fatalf("expected owner handoff to mark handed_off, got %v", clientAfterHandoff["item"])
	}
	// Verify short handoff URL serves the live note (no OSS note object needed) and strictly scopes attachment downloads
	wantOwnerNoteURL := ts.URL + "/h/" + ownerHandoffToken
	if ownerHandoff["url"].(string) != wantOwnerNoteURL {
		t.Fatalf("expected short owner handoff URL %q, got %v", wantOwnerNoteURL, ownerHandoff["url"])
	}
	ownerNoteResp, err := noRedirectClient.Get(wantOwnerNoteURL)
	if err != nil {
		t.Fatalf("GET owner /h/{token} failed: %v", err)
	}
	ownerNoteBody, _ := io.ReadAll(ownerNoteResp.Body)
	_ = ownerNoteResp.Body.Close()
	if ownerNoteResp.StatusCode != 200 || !strings.Contains(string(ownerNoteBody), ownerHandoffToken) ||
		!strings.Contains(string(ownerNoteBody), "/h/"+ownerHandoffToken+"/f/"+pendingFID+"/pending.png") {
		t.Fatalf("unexpected owner /h/{token} body (%d):\n%s", ownerNoteResp.StatusCode, string(ownerNoteBody))
	}
	// In-scope file redirects to OSS (both with and without trailing filename)
	for _, p := range []string{
		ts.URL + "/h/" + ownerHandoffToken + "/f/" + pendingFID,
		ts.URL + "/h/" + ownerHandoffToken + "/f/" + pendingFID + "/pending.png",
	} {
		fResp, err := noRedirectClient.Get(p)
		if err != nil {
			t.Fatalf("GET %s failed: %v", p, err)
		}
		_ = fResp.Body.Close()
		if fResp.StatusCode != http.StatusFound || !strings.Contains(fResp.Header.Get("Location"), "https://mock-oss.local/get/") {
			t.Fatalf("expected 302 to OSS for %s, got %d %v", p, fResp.StatusCode, fResp.Header)
		}
	}
	// Out-of-scope file owned by the SAME user (admin) on a DIFFERENT item MUST be rejected with 403
	oobFileResp, err := noRedirectClient.Get(ts.URL + "/h/" + ownerHandoffToken + "/f/" + fileID + "/bug.png")
	if err != nil {
		t.Fatalf("GET out-of-scope /h/{token}/f failed: %v", err)
	}
	_ = oobFileResp.Body.Close()
	if oobFileResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for out-of-scope fileID owned by same user, got %d", oobFileResp.StatusCode)
	}
	// Private source_video_file_id (committed multipart recording owned by admin) MUST also be rejected with 403
	privRecFID := mpPre["file_id"].(string)
	privRecResp, err := noRedirectClient.Get(ts.URL + "/h/" + ownerHandoffToken + "/f/" + privRecFID + "/rec.mp4")
	if err != nil {
		t.Fatalf("GET source_video_file_id /h/{token}/f failed: %v", err)
	}
	_ = privRecResp.Body.Close()
	if privRecResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for private recording fileID via /h/{token}/f, got %d", privRecResp.StatusCode)
	}
	// Verify scoped Agent HTTP API full lifecycle (no MCP required)
	resp, agHandoff := doJSON("GET", "/api/v1/agent/handoff", ownerHandoffToken, nil, nil)
	if resp.StatusCode != 200 || agHandoff["allow_write"] != true || len(agHandoff["items"].([]any)) != 1 {
		t.Fatalf("agent GET /handoff failed: %d %v", resp.StatusCode, agHandoff)
	}
	// Markdown format works too
	mdReq, _ := http.NewRequest("GET", ts.URL+"/api/v1/agent/handoff?format=markdown&lang=zh", nil)
	mdReq.Header.Set("Authorization", "Bearer "+ownerHandoffToken)
	mdResp, err := http.DefaultClient.Do(mdReq)
	if err != nil {
		t.Fatalf("agent markdown request failed: %v", err)
	}
	mdBody, _ := io.ReadAll(mdResp.Body)
	_ = mdResp.Body.Close()
	if mdResp.StatusCode != 200 || !strings.Contains(string(mdBody), "## Agent API") {
		t.Fatalf("expected 200 markdown handoff, got %d %s", mdResp.StatusCode, string(mdBody))
	}
	// Out-of-scope item is forbidden
	resp, _ = doJSON("GET", "/api/v1/agent/items/"+itemID, ownerHandoffToken, nil, nil)
	if resp.StatusCode != 403 {
		t.Fatalf("expected 403 for out-of-scope item via handoff token, got %d", resp.StatusCode)
	}
	// In-scope item fetch returns fresh attachment link
	resp, agItem := doJSON("GET", "/api/v1/agent/items/"+clientULID, ownerHandoffToken, nil, nil)
	if resp.StatusCode != 200 || agItem["can_write"] != true || len(agItem["attachment_links"].([]any)) != 1 {
		t.Fatalf("agent GET /items/{id} failed: %d %v", resp.StatusCode, agItem)
	}
	// Token isolation: handoff token cannot hit /mcp or /api/v1/items
	resp, _ = doJSON("GET", "/api/v1/items", ownerHandoffToken, nil, nil)
	if resp.StatusCode != 401 {
		t.Fatalf("expected 401 using handoff token on member API, got %d", resp.StatusCode)
	}
	resp, _ = doJSON("POST", "/mcp", ownerHandoffToken, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"}, nil)
	if resp.StatusCode != 401 {
		t.Fatalf("expected 401 using handoff token on /mcp, got %d", resp.StatusCode)
	}
	// Report fixing -> in_progress
	resp, agFixing := doJSON("POST", "/api/v1/agent/items/"+clientULID+"/report", ownerHandoffToken, map[string]any{
		"status": "fixing",
		"note":   "Investigating",
		"agent":  "codex",
	}, nil)
	if resp.StatusCode != 200 || agFixing["item"].(map[string]any)["state"] != "in_progress" {
		t.Fatalf("expected in_progress on report fixing, got %d %v", resp.StatusCode, agFixing)
	}
	// PATCH updates body_md with optimistic version check and forbids human-only states
	curVer := int(agFixing["item"].(map[string]any)["version"].(float64))
	resp, agBadState := doJSON("PATCH", "/api/v1/agent/items/"+clientULID, ownerHandoffToken, map[string]any{"state": "done"}, nil)
	if resp.StatusCode != 403 || agBadState["code"] != "forbidden_state" {
		t.Fatalf("expected 403 forbidden_state when agent PATCHes done, got %d %v", resp.StatusCode, agBadState)
	}
	resp, agPatched := doJSON("PATCH", "/api/v1/agent/items/"+clientULID, ownerHandoffToken, map[string]any{
		"body_md":          "Added root cause notes",
		"expected_version": curVer,
	}, nil)
	if resp.StatusCode != 200 || agPatched["item"].(map[string]any)["body_md"] != "Added root cause notes" {
		t.Fatalf("agent PATCH failed: %d %v", resp.StatusCode, agPatched)
	}
	// Report invalid status "done" -> 400
	resp, agBadReport := doJSON("POST", "/api/v1/agent/items/"+clientULID+"/report", ownerHandoffToken, map[string]any{"status": "done"}, nil)
	if resp.StatusCode != 400 || agBadReport["code"] != "invalid_status" {
		t.Fatalf("expected 400 invalid_status on report done, got %d %v", resp.StatusCode, agBadReport)
	}
	// Report fixed -> to_verify
	resp, agFixed := doJSON("POST", "/api/v1/agent/items/"+clientULID+"/report", ownerHandoffToken, map[string]any{
		"status": "fixed",
		"note":   "Patched via Agent API",
		"commit": "def456",
		"pr":     "https://github.com/org/repo/pull/42",
		"agent":  "codex",
	}, nil)
	if resp.StatusCode != 200 || agFixed["item"].(map[string]any)["state"] != "to_verify" {
		t.Fatalf("expected to_verify on report fixed, got %d %v", resp.StatusCode, agFixed)
	}
	// Human marks item done -> subsequent agent writes return 409 item_closed
	resp, _ = doJSON("POST", "/api/v1/items/"+clientULID+"/state", adminJWT, map[string]any{"state": "done"}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("human mark done failed: %d", resp.StatusCode)
	}
	resp, agClosed := doJSON("POST", "/api/v1/agent/items/"+clientULID+"/report", ownerHandoffToken, map[string]any{"status": "fixed"}, nil)
	if resp.StatusCode != 409 || agClosed["code"] != "item_closed" {
		t.Fatalf("expected 409 item_closed after human done, got %d %v", resp.StatusCode, agClosed)
	}
	resp, agClosedPatch := doJSON("PATCH", "/api/v1/agent/items/"+clientULID, ownerHandoffToken, map[string]any{"body_md": "late edit"}, nil)
	if resp.StatusCode != 409 || agClosedPatch["code"] != "item_closed" {
		t.Fatalf("expected 409 item_closed on PATCH after human done, got %d %v", resp.StatusCode, agClosedPatch)
	}
	// Member can list and revoke handoff tokens
	resp, hoList := doJSON("GET", "/api/v1/auth/handoff-tokens", adminJWT, nil, nil)
	if resp.StatusCode != 200 || len(hoList["tokens"].([]any)) == 0 {
		t.Fatalf("expected active handoff tokens list, got %d %v", resp.StatusCode, hoList)
	}
	resp, _ = doJSON("DELETE", "/api/v1/auth/handoff-tokens/"+ownerHandoffTokenID, adminJWT, nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("revoke handoff token failed: %d", resp.StatusCode)
	}
	resp, _ = doJSON("GET", "/api/v1/agent/handoff", ownerHandoffToken, nil, nil)
	if resp.StatusCode != 401 {
		t.Fatalf("expected 401 after revoking handoff token, got %d", resp.StatusCode)
	}
	// Revoked token on /h/{token} also returns 401 with security headers
	revokedNoteResp, err := noRedirectClient.Get(wantOwnerNoteURL)
	if err != nil {
		t.Fatalf("GET revoked /h/{token} failed: %v", err)
	}
	_ = revokedNoteResp.Body.Close()
	if revokedNoteResp.StatusCode != http.StatusUnauthorized ||
		revokedNoteResp.Header.Get("Cache-Control") != "no-store" ||
		revokedNoteResp.Header.Get("Referrer-Policy") != "no-referrer" ||
		revokedNoteResp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("expected 401 with security headers for revoked /h/{token}, got %d %v", revokedNoteResp.StatusCode, revokedNoteResp.Header)
	}

	// Upgrade project share to write: while the item is still private to its owner,
	// Bob only has his direct read share and still cannot edit.
	resp, _ = doJSON("PUT", "/api/v1/projects/"+projID+"/shares", adminJWT, map[string]any{"target_user_id": bobID, "permission": "write"}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("project share write failed: %d", resp.StatusCode)
	}
	resp, _ = doJSON("PATCH", "/api/v1/items/"+itemID, bobJWT, map[string]any{"title": "Still blocked", "expected_version": 1}, nil)
	if resp.StatusCode != 403 {
		t.Fatalf("expected 403 before item is project_shared, got %d", resp.StatusCode)
	}
	// Mark item as shared within the project -> Bob can now edit via 2-level ACL (max of item=read, project=write -> write)
	resp, psResp := doJSON("POST", "/api/v1/items/project-share", adminJWT, map[string]any{"item_ids": []string{itemID}, "project_shared": true}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("project-share failed: %d %v", resp.StatusCode, psResp)
	}
	resp, upd := doJSON("PATCH", "/api/v1/items/"+itemID, bobJWT, map[string]any{"title": "Updated by Bob", "expected_version": 2}, nil)
	if resp.StatusCode != 200 || upd["item"].(map[string]any)["version"].(float64) != 3 {
		t.Fatalf("expected write success v3, got %d %v", resp.StatusCode, upd)
	}
	// Stale version returns 409 Conflict
	resp, _ = doJSON("PATCH", "/api/v1/items/"+itemID, bobJWT, map[string]any{"title": "Stale", "expected_version": 2}, nil)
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
	// MCP token cannot authenticate against scoped Agent HTTP API
	resp, _ = doJSON("GET", "/api/v1/agent/handoff", bobMCPToken, nil, nil)
	if resp.StatusCode != 401 {
		t.Fatalf("expected 401 using MCP token on /api/v1/agent/handoff, got %d", resp.StatusCode)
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
		"job_type":   "cards",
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

	// A recording keeps its annotated frame and time. Retrying an interrupted POST
	// reuses exactly one remote job, and other accounts cannot submit its media.
	recRequest := map[string]any{
		"request_id": httpx.NewULID(), "job_type": "recording", "session_id": "local-take", "split_items": false,
		"cards": []map[string]any{{"type": "shot", "file_id": fileID, "t": 3.5, "text": "typed", "said": "spoken"}},
	}
	resp, rec := doJSON("POST", "/api/v1/organize/jobs", adminJWT, recRequest, nil)
	if resp.StatusCode != 202 {
		t.Fatalf("recording submit: %d %v", resp.StatusCode, rec)
	}
	resp, repeated := doJSON("POST", "/api/v1/organize/jobs", adminJWT, recRequest, nil)
	if resp.StatusCode != 202 || repeated["job"].(map[string]any)["id"] != recRequest["request_id"] {
		t.Fatalf("recording retry: %d %v", resp.StatusCode, repeated)
	}
	resp, _ = doJSON("POST", "/api/v1/organize/jobs", bobJWT, recRequest, nil)
	if resp.StatusCode != 403 {
		t.Fatalf("foreign recording attachment: %d", resp.StatusCode)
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

	// 9. Per-frame screenshot voice memo (text + note + voice_file_id): 2-level ACL, pending check, Cloud Handoff & Agent API
	resp, svFramePre := doJSON("POST", "/api/v1/storage/presign-upload", adminJWT, map[string]any{
		"category": "screenshot", "filename": "shot-001.marked.png", "content_type": "image/png", "size_bytes": 128,
	}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("shot frame presign failed: %d %v", resp.StatusCode, svFramePre)
	}
	svFrameFID := svFramePre["file_id"].(string)
	_, _ = ossMock.PutObject(ctx, svFramePre["object_key"].(string), "image/png", []byte("png-bytes"))
	resp, _ = doJSON("POST", "/api/v1/storage/commit", adminJWT, map[string]any{"file_id": svFrameFID, "etag": "ef1", "size_bytes": 128}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("commit shot frame failed: %d", resp.StatusCode)
	}

	resp, svVoicePre := doJSON("POST", "/api/v1/storage/presign-upload", adminJWT, map[string]any{
		"category": "voice_memo", "filename": "voice-1.wav", "content_type": "audio/wav", "size_bytes": 256,
	}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("shot voice presign failed: %d %v", resp.StatusCode, svVoicePre)
	}
	svVoiceFID := svVoicePre["file_id"].(string)

	resp, svItemResp := doJSON("POST", "/api/v1/items", adminJWT, map[string]any{
		"title": "Recording with screenshot voice memo",
		"kind":  "issue",
		"attachments": []map[string]any{
			{
				"file_id":       svFrameFID,
				"kind":          "frame",
				"filename":      "shot-001.marked.png",
				"t":             14.0,
				"text":          "Modal stays open",
				"note":          "Save button contrast is too low in dark mode.",
				"voice_file_id": svVoiceFID,
			},
		},
	}, nil)
	if resp.StatusCode != 201 {
		t.Fatalf("create shot-voice item failed: %d %v", resp.StatusCode, svItemResp)
	}
	svItemID := svItemResp["item"].(map[string]any)["id"].(string)

	// Uncommitted voice_file_id blocks handoff with 409 attachments_not_ready
	resp, svPending := doJSON("POST", "/api/v1/handoff", adminJWT, map[string]any{"item_ids": []string{svItemID}, "lang": "en"}, nil)
	if resp.StatusCode != 409 || svPending["code"] != "attachments_not_ready" {
		t.Fatalf("expected 409 attachments_not_ready for pending voice_file_id, got %d %v", resp.StatusCode, svPending)
	}

	// Commit voice_file_id
	_, _ = ossMock.PutObject(ctx, svVoicePre["object_key"].(string), "audio/wav", []byte("RIFF-wav-bytes"))
	resp, _ = doJSON("POST", "/api/v1/storage/commit", adminJWT, map[string]any{"file_id": svVoiceFID, "etag": "ev1", "size_bytes": 256}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("commit shot voice failed: %d", resp.StatusCode)
	}

	// Unshared collaborator (Bob) gets 403 on voice_file_id
	resp, _ = doJSON("GET", "/api/v1/storage/presign-download?file_id="+svVoiceFID, bobJWT, nil, nil)
	if resp.StatusCode != 403 {
		t.Fatalf("expected 403 for unshared frame voice_file_id, got %d", resp.StatusCode)
	}

	// Share item to Bob (read) -> Bob can download voice_file_id via CanUserAccessSharedFile JSONB check
	resp, _ = doJSON("PUT", "/api/v1/items/"+svItemID+"/shares", adminJWT, map[string]any{"target_user_id": bobID, "permission": "read"}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("share shot-voice item failed: %d", resp.StatusCode)
	}
	resp, bobVoiceDL := doJSON("GET", "/api/v1/storage/presign-download?file_id="+svVoiceFID, bobJWT, nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(bobVoiceDL["download_url"].(string), "https://mock-oss.local/get/") {
		t.Fatalf("expected 200 downloading shared frame voice_file_id, got %d %v", resp.StatusCode, bobVoiceDL)
	}

	// Cloud Handoff & Agent API include typed note, screenshot note, and short voice_file_id link
	resp, svHandoff := doJSON("POST", "/api/v1/handoff", bobJWT, map[string]any{"item_ids": []string{svItemID}, "lang": "zh"}, nil)
	if resp.StatusCode != 200 || svHandoff["ok"] != true {
		t.Fatalf("shot-voice handoff failed: %d %v", resp.StatusCode, svHandoff)
	}
	svToken := svHandoff["token"].(string)
	wantSVVoiceURL := ts.URL + "/h/" + svToken + "/f/" + svVoiceFID + "/voice-1.wav"
	svFull := svHandoff["full"].(string)
	for _, want := range []string{
		"- 文字备注: Modal stays open",
		"> 截图备注: Save button contrast is too low in dark mode.",
		"- 截图语音（上方截图备注的原始录音，已转写）: " + wantSVVoiceURL,
	} {
		if !strings.Contains(svFull, want) {
			t.Fatalf("shot-voice cloud handoff missing %q:\n%s", want, svFull)
		}
	}
	// Frame voice_file_id is authorized and redirects via /h/{token}/f/{voice_file_id}/{filename}
	svVoiceResp, err := noRedirectClient.Get(wantSVVoiceURL)
	if err != nil {
		t.Fatalf("GET shot voice /h/{token}/f failed: %v", err)
	}
	_ = svVoiceResp.Body.Close()
	if svVoiceResp.StatusCode != http.StatusFound || !strings.Contains(svVoiceResp.Header.Get("Location"), "https://mock-oss.local/get/") {
		t.Fatalf("expected 302 redirect for frame voice_file_id, got %d %v", svVoiceResp.StatusCode, svVoiceResp.Header)
	}
	resp, svAgentItem := doJSON("GET", "/api/v1/agent/items/"+svItemID, svToken, nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("agent GET shot-voice item failed: %d %v", resp.StatusCode, svAgentItem)
	}
	svLinks := svAgentItem["attachment_links"].([]any)
	if len(svLinks) != 2 {
		t.Fatalf("expected 2 attachment links (frame + frame voice), got %d: %v", len(svLinks), svLinks)
	}
}
