package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/blurt/team-server/internal/config"
	"github.com/blurt/team-server/internal/db"
	"github.com/blurt/team-server/internal/proxy/prompts"
	"github.com/blurt/team-server/internal/server"
)

func TestDictationPolishEndpointAndArchival(t *testing.T) {
	dbURL := testDatabaseURL(t)
	ctx := context.Background()
	pool, err := db.Connect(ctx, dbURL)
	if err != nil {
		t.Skipf("PostgreSQL not reachable at %s (%v)", dbURL, err)
	}
	defer pool.Close()

	_, _ = pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	var mu sync.Mutex
	var captured []map[string]any
	var upstreamReply string
	var upstreamStatus = http.StatusOK

	mockDashScope := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(raw, &req)
		mu.Lock()
		captured = append(captured, req)
		reply := upstreamReply
		status := upstreamStatus
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status != http.StatusOK {
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": "upstream fail"}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": reply}},
			},
			"usage": map[string]any{
				"prompt_tokens":     80,
				"completion_tokens": 30,
				"total_tokens":      110,
			},
		})
	}))
	defer mockDashScope.Close()

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	cfg.PublicBaseURL = "http://team.local"
	cfg.DatabaseURL = dbURL
	cfg.DevLocalAuth = true
	cfg.InitialAdminEmails = map[string]struct{}{"admin@example.com": {}}
	cfg.DefaultTokenLimit = 1000000
	cfg.DefaultASRSecondsLimit = 36000
	cfg.DashScopeBaseURL = mockDashScope.URL
	cfg.DashScopeAPIKey = "sk-test-dashscope"
	cfg.MemoryWorkerEnabled = false
	cfg.AssetWorkers = 1
	app := server.NewApp(cfg, pool, newMemOSS(), nil)
	defer app.Close()

	ts := httptest.NewServer(app.Router)
	defer ts.Close()

	doJSON := func(method, path, token string, body any) (*http.Response, map[string]any) {
		t.Helper()
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, ts.URL+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp, out
	}

	loginResp, loginOut := doJSON(http.MethodPost, "/api/v1/auth/dev-login", "", map[string]any{
		"email":        "bob@example.com",
		"display_name": "Bob",
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("bob login failed: %d %v", loginResp.StatusCode, loginOut)
	}
	bobJWT := loginOut["tokens"].(map[string]any)["access_token"].(string)

	// 1. Bootstrap exposes polish_base_url.
	resp, boot := doJSON(http.MethodGet, "/api/v1/bootstrap", bobJWT, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bootstrap failed: %d %v", resp.StatusCode, boot)
	}
	models := boot["models"].(map[string]any)
	if models["polish_base_url"] != "http://team.local/api/v1/dictation/polish" {
		t.Fatalf("unexpected polish_base_url: %v", models["polish_base_url"])
	}

	// 2. structure_light formats multi-paragraph output, records usage, and archives prompt_version.
	mu.Lock()
	upstreamReply = "我们给勋章增加一个“未获得时是否展示”的开关。\n\n手动发放支持批量手机号。"
	mu.Unlock()

	resp, out := doJSON(http.MethodPost, "/api/v1/dictation/polish", bobJWT, map[string]any{
		"mode":        "structure_light",
		"text":        "嗯我们给勋章增加一个未获得时是否展示的开关，然后手动发放支持批量手机号。",
		"variant":     "chat",
		"context":     map[string]any{"app": "飞书"},
		"take_id":     "take-polish-1",
		"source_type": "dictation",
		"stage":       "final",
		"app_name":    "飞书",
	})
	if resp.StatusCode != http.StatusOK || out["ok"] != true || out["fell_back"] != false {
		t.Fatalf("structure_light failed: %d %v", resp.StatusCode, out)
	}
	if out["text"] != upstreamReply || out["prompt_version"] != prompts.PromptVersion {
		t.Fatalf("unexpected response: %v", out)
	}

	// Wait briefly for async voice_assets archival.
	var polishedText string
	var metaRaw []byte
	for i := 0; i < 40; i++ {
		if err := pool.QueryRow(ctx, `SELECT polished_text, metadata FROM voice_assets WHERE take_id = $1`, "take-polish-1").Scan(&polishedText, &metaRaw); err == nil && polishedText != "" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if polishedText != upstreamReply {
		t.Fatalf("archived polished_text = %q, want %q", polishedText, upstreamReply)
	}
	var meta map[string]any
	_ = json.Unmarshal(metaRaw, &meta)
	if meta["prompt_version"] != prompts.PromptVersion || meta["polish_mode"] != "structure_light" {
		t.Fatalf("unexpected archived metadata: %v", meta)
	}

	// 3. Translate mode with check=true validates translation and returns translated text.
	mu.Lock()
	upstreamReply = "We are meeting tomorrow at 3 PM."
	mu.Unlock()
	resp, trOut := doJSON(http.MethodPost, "/api/v1/dictation/polish", bobJWT, map[string]any{
		"mode":   "translate",
		"text":   "我们明天下午三点开会。",
		"target": "en",
		"spoken": true,
		"check":  true,
	})
	if resp.StatusCode != http.StatusOK || trOut["fell_back"] != false || trOut["text"] != "We are meeting tomorrow at 3 PM." {
		t.Fatalf("translate failed: %d %v", resp.StatusCode, trOut)
	}

	// 4. Short text skips upstream completely.
	mu.Lock()
	beforeCount := len(captured)
	mu.Unlock()
	resp, shortOut := doJSON(http.MethodPost, "/api/v1/dictation/polish", bobJWT, map[string]any{
		"mode": "light",
		"text": "好的",
	})
	mu.Lock()
	afterCount := len(captured)
	mu.Unlock()
	if resp.StatusCode != http.StatusOK || shortOut["reason"] != "short" || afterCount != beforeCount {
		t.Fatalf("short fast-path failed: status=%d out=%v upstreamCalls=%d->%d", resp.StatusCode, shortOut, beforeCount, afterCount)
	}

	// 5. Upstream 429 maps to 429 upstream_rate_limited.
	mu.Lock()
	upstreamStatus = http.StatusTooManyRequests
	mu.Unlock()
	resp, errOut := doJSON(http.MethodPost, "/api/v1/dictation/polish", bobJWT, map[string]any{
		"mode": "light",
		"text": "这是一段需要云端润色的测试文本。",
	})
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(errOut["code"].(string), "rate_limited") {
		t.Fatalf("expected 429 rate limited, got %d %v", resp.StatusCode, errOut)
	}
}
