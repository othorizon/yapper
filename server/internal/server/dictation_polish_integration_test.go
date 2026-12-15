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

	bobJWT := devLogin(t, ts.URL, "bob@example.com", "Bob").Tokens.AccessToken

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

	accepted := upstreamReply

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
		"mode": "light", "text": "好的", "take_id": "take-short",
	})
	mu.Lock()
	afterCount := len(captured)
	mu.Unlock()
	if resp.StatusCode != http.StatusOK || shortOut["reason"] != "short" || afterCount != beforeCount {
		t.Fatalf("short fast-path failed: status=%d out=%v upstreamCalls=%d->%d", resp.StatusCode, shortOut, beforeCount, afterCount)
	}

	// Only the model input and token budget are shortened. Refusals keep the stage input.
	noisy := "请把" + strings.Repeat("花", 20) + "放在窗边。"
	input := "请把花放在窗边。"
	noisyDigit := "下午 3 点把" + strings.Repeat("花", 20) + "放在窗边。"
	inputDigit := "下午 3 点把花放在窗边。"
	literal := "Dictation: keep <think>this</think> tag."
	noArchive := []string{"take-short", "take-rate-limit", "take-translate"}
	for _, tc := range []struct {
		id, mode, text, modelInput, reply, reason string
	}{
		{"take-clean", "light", noisy, input, input, ""},
		{"take-clean-digit", "light", noisyDigit, inputDigit, inputDigit, ""},
		{"take-literal", "structure", literal, literal, literal, ""},
		{"take-script", "structure_light", noisy, input, "A different language.", "script_swap"},
		{"take-answer", "structure", "哪天开会？", "哪天开会？", "明天上午开会。", "answer"},
		{"take-empty", "light", noisy, input, "<think>hidden</think>", "empty"},
		{"take-translate", "translate", noisy, noisy, "Place the flower by the window.", ""},
	} {
		mu.Lock()
		upstreamReply = tc.reply
		mu.Unlock()
		body := map[string]any{"mode": tc.mode, "text": tc.text, "take_id": tc.id, "stage": "final"}
		wantText := tc.reply
		if tc.reason != "" {
			wantText = tc.text
			noArchive = append(noArchive, tc.id)
		}
		resp, result := doJSON(http.MethodPost, "/api/v1/dictation/polish", bobJWT, body)
		if resp.StatusCode != http.StatusOK || result["raw"] != tc.text || result["text"] != wantText ||
			result["fell_back"] != (tc.reason != "") || (tc.reason != "" && result["reason"] != tc.reason) {
			t.Fatalf("%s: unexpected response %d %+v", tc.mode, resp.StatusCode, result)
		}
		mu.Lock()
		request := captured[len(captured)-1]
		mu.Unlock()
		msgs := request["messages"].([]any)
		want, factor := "Dictation: "+tc.modelInput, 2
		if tc.mode == "translate" {
			want, factor = tc.modelInput, 3
		}
		if got := msgs[len(msgs)-1].(map[string]any)["content"]; got != want || request["max_tokens"] != float64(len([]rune(tc.modelInput))*factor+200) {
			t.Fatalf("%s: user message %q, budget %v", tc.mode, got, request["max_tokens"])
		}
	}

	// Upstream 429 maps to 429 upstream_rate_limited.
	mu.Lock()
	upstreamStatus = http.StatusTooManyRequests
	mu.Unlock()
	resp, errOut := doJSON(http.MethodPost, "/api/v1/dictation/polish", bobJWT, map[string]any{
		"mode": "light", "text": "这是一段需要云端润色的测试文本。", "take_id": "take-rate-limit",
	})
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(errOut["code"].(string), "rate_limited") {
		t.Fatalf("expected 429 rate limited, got %d %v", resp.StatusCode, errOut)
	}

	// Drain the worker before checking for absent rows as well as successful writes.
	app.Assets.Stop()
	var polishedText string
	var metaRaw []byte
	if err := pool.QueryRow(ctx, `SELECT polished_text, metadata FROM voice_assets WHERE take_id = $1`, "take-polish-1").Scan(&polishedText, &metaRaw); err != nil || polishedText != accepted {
		t.Fatalf("archived polished_text = %q, want %q, err = %v", polishedText, accepted, err)
	}
	var meta map[string]any
	_ = json.Unmarshal(metaRaw, &meta)
	if meta["prompt_version"] != prompts.PromptVersion || meta["polish_mode"] != "structure_light" {
		t.Fatalf("unexpected archived metadata: %v", meta)
	}
	var cleanedArchived string
	if err := pool.QueryRow(ctx, `SELECT polished_text FROM voice_assets WHERE take_id = $1`, "take-clean").Scan(&cleanedArchived); err != nil || cleanedArchived != input {
		t.Fatalf("take-clean archived polished_text = %q, want %q, err = %v", cleanedArchived, input, err)
	}

	for _, id := range noArchive {
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM voice_assets WHERE take_id = $1)`, id).Scan(&exists); err != nil || exists {
			t.Fatalf("unexpected archive for %s: exists=%v err=%v", id, exists, err)
		}
	}
}

func TestStructureLevelPreferencesAndRouting(t *testing.T) {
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

	mockDashScope := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(raw, &req)
		mu.Lock()
		captured = append(captured, req)
		reply := upstreamReply
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": reply}},
			},
			"usage": map[string]any{
				"prompt_tokens":     90,
				"completion_tokens": 35,
				"total_tokens":      125,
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
	cfg.DefaultTextModel = "deepseek-v4.1-flash"
	cfg.DefaultStructureHighModel = "qwen3.8-max"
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

	adminJWT := devLogin(t, ts.URL, "admin@example.com", "Admin").Tokens.AccessToken
	bobJWT := devLogin(t, ts.URL, "bob@example.com", "Bob").Tokens.AccessToken

	// 1. Bootstrap & GET /api/v1/me/preferences expose default "standard" and structure_high model.
	resp, boot := doJSON(http.MethodGet, "/api/v1/bootstrap", bobJWT, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bootstrap failed: %d %v", resp.StatusCode, boot)
	}
	prefs := boot["preferences"].(map[string]any)
	if prefs["structure_level"] != "standard" {
		t.Fatalf("expected default structure_level=standard, got %v", prefs)
	}
	defaults := boot["models"].(map[string]any)["defaults"].(map[string]any)
	if defaults["structure_high"] != "qwen3.8-max" {
		t.Fatalf("expected defaults.structure_high=qwen3.8-max, got %v", defaults)
	}

	resp, prefOut := doJSON(http.MethodGet, "/api/v1/me/preferences", bobJWT, nil)
	if resp.StatusCode != http.StatusOK || prefOut["preferences"].(map[string]any)["structure_level"] != "standard" {
		t.Fatalf("GET /api/v1/me/preferences failed: %d %v", resp.StatusCode, prefOut)
	}

	// 2. PATCH /api/v1/me/preferences rejects invalid values with 400 and persists "high".
	resp, _ = doJSON(http.MethodPatch, "/api/v1/me/preferences", bobJWT, map[string]any{"structure_level": "ultra"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid structure_level, got %d", resp.StatusCode)
	}
	resp, _ = doJSON(http.MethodPatch, "/api/v1/me/preferences", bobJWT, map[string]any{})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing structure_level, got %d", resp.StatusCode)
	}
	resp, prefOut = doJSON(http.MethodPatch, "/api/v1/me/preferences", bobJWT, map[string]any{"structure_level": "high"})
	if resp.StatusCode != http.StatusOK || prefOut["preferences"].(map[string]any)["structure_level"] != "high" {
		t.Fatalf("PATCH /api/v1/me/preferences failed: %d %v", resp.StatusCode, prefOut)
	}

	// 3. Legacy desktop client sends default_text model without structure_level -> user preference "high" upgrades structure_light & structure.
	mu.Lock()
	upstreamReply = "这批丝带每卷是 15 米，裁的时候从打结那头开始量。"
	mu.Unlock()
	resp, out := doJSON(http.MethodPost, "/api/v1/dictation/polish", bobJWT, map[string]any{
		"mode":    "structure_light",
		"model":   "deepseek-v4.1-flash",
		"text":    "这批丝带每卷是15厘米，15米，裁的时候从打结那头开始量。",
		"take_id": "take-high-1",
		"stage":   "final",
	})
	if resp.StatusCode != http.StatusOK || out["model"] != "qwen3.8-max" ||
		out["prompt_version"] != prompts.PromptVersionStructureHigh || out["structure_level"] != "high" {
		t.Fatalf("unexpected high structure_light response: %d %v", resp.StatusCode, out)
	}
	mu.Lock()
	reqHigh := captured[len(captured)-1]
	mu.Unlock()
	if reqHigh["model"] != "qwen3.8-max" || reqHigh["enable_thinking"] != false {
		t.Fatalf("expected upstream model=qwen3.8-max & enable_thinking=false, got %v", reqHigh)
	}
	sysHigh := reqHigh["messages"].([]any)[0].(map[string]any)["content"].(string)
	if !strings.Contains(sysHigh, "Speakers also self-correct without cue words") {
		t.Fatalf("expected high system prompt, got: %s", sysHigh)
	}

	// Two-pass structure also uses high tier.
	resp, out = doJSON(http.MethodPost, "/api/v1/dictation/polish", bobJWT, map[string]any{
		"mode": "structure",
		"text": "这批丝带每卷是15厘米，15米，裁的时候从打结那头开始量。",
	})
	if resp.StatusCode != http.StatusOK || out["model"] != "qwen3.8-max" ||
		out["prompt_version"] != prompts.PromptVersionStructureHigh || out["structure_level"] != "high" {
		t.Fatalf("unexpected high structure response: %d %v", resp.StatusCode, out)
	}

	// 4. Light and translate remain on default text model & standard prompt even when user preference is "high".
	resp, out = doJSON(http.MethodPost, "/api/v1/dictation/polish", bobJWT, map[string]any{
		"mode": "light",
		"text": "这批丝带每卷是15厘米，15米，裁的时候从打结那头开始量。",
	})
	if resp.StatusCode != http.StatusOK || out["model"] != "deepseek-v4.1-flash" || out["prompt_version"] != prompts.PromptVersion {
		t.Fatalf("light should ignore structure_level=high: %d %v", resp.StatusCode, out)
	}
	if _, hasLevel := out["structure_level"]; hasLevel {
		t.Fatalf("light response should not include structure_level: %v", out)
	}

	mu.Lock()
	upstreamReply = "We are meeting tomorrow at 3 PM."
	mu.Unlock()
	resp, out = doJSON(http.MethodPost, "/api/v1/dictation/polish", bobJWT, map[string]any{
		"mode":   "translate",
		"text":   "我们明天下午三点开会。",
		"target": "en",
	})
	if resp.StatusCode != http.StatusOK || out["model"] != "deepseek-v4.1-flash" || out["prompt_version"] != prompts.PromptVersion {
		t.Fatalf("translate should ignore structure_level=high: %d %v", resp.StatusCode, out)
	}

	// 5. Explicit request structure_level overrides stored user preference; invalid value returns 400.
	mu.Lock()
	upstreamReply = "这批丝带每卷是 15 厘米，15 米，裁的时候从打结那头开始量。"
	mu.Unlock()
	resp, out = doJSON(http.MethodPost, "/api/v1/dictation/polish", bobJWT, map[string]any{
		"mode":            "structure_light",
		"structure_level": "standard",
		"text":            "这批丝带每卷是15厘米，15米，裁的时候从打结那头开始量。",
	})
	if resp.StatusCode != http.StatusOK || out["model"] != "deepseek-v4.1-flash" ||
		out["prompt_version"] != prompts.PromptVersion || out["structure_level"] != "standard" {
		t.Fatalf("explicit standard override failed: %d %v", resp.StatusCode, out)
	}
	mu.Lock()
	reqStd := captured[len(captured)-1]
	mu.Unlock()
	sysStd := reqStd["messages"].([]any)[0].(map[string]any)["content"].(string)
	if !strings.Contains(sysStd, "if unsure or if both items are complete, keep both") {
		t.Fatalf("expected standard conservative prompt on override, got: %s", sysStd)
	}

	resp, _ = doJSON(http.MethodPost, "/api/v1/dictation/polish", bobJWT, map[string]any{
		"mode":            "structure_light",
		"structure_level": "bogus",
		"text":            "测试无效档位参数。",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid request structure_level, got %d", resp.StatusCode)
	}

	// 6. Admin updates default_structure_high -> routed immediately, and stale client-supplied model is ignored without 403.
	resp, provOut := doJSON(http.MethodPut, "/api/v1/admin/provider", adminJWT, map[string]any{
		"base_url":               mockDashScope.URL,
		"default_asr":            "qwen3-asr-flash",
		"default_text":           "deepseek-v4.1-flash",
		"default_structure_high": "qwen3.8-max-custom",
		"default_vision":         "qwen3.6-flash",
	})
	if resp.StatusCode != http.StatusOK || provOut["provider"].(map[string]any)["default_structure_high"] != "qwen3.8-max-custom" {
		t.Fatalf("admin provider update failed: %d %v", resp.StatusCode, provOut)
	}
	mu.Lock()
	upstreamReply = "这批丝带每卷是 15 米，裁的时候从打结那头开始量。"
	mu.Unlock()
	resp, out = doJSON(http.MethodPost, "/api/v1/dictation/polish", bobJWT, map[string]any{
		"mode":  "structure_light",
		"model": "stale-removed-client-model",
		"text":  "这批丝带每卷是15厘米，15米，裁的时候从打结那头开始量。",
	})
	if resp.StatusCode != http.StatusOK || out["model"] != "qwen3.8-max-custom" {
		t.Fatalf("expected custom admin structure_high model ignoring stale client model, got %d %v", resp.StatusCode, out)
	}
	resp, out = doJSON(http.MethodPost, "/api/v1/dictation/polish", bobJWT, map[string]any{
		"mode":  "light",
		"model": "stale-removed-client-model",
		"text":  "这批丝带每卷是15厘米，15米，裁的时候从打结那头开始量。",
	})
	if resp.StatusCode != http.StatusOK || out["model"] != "deepseek-v4.1-flash" {
		t.Fatalf("expected light mode to ignore stale client model and use default_text, got %d %v", resp.StatusCode, out)
	}

	// 7. Archival records actual polish_model, prompt_version, and structure_level.
	app.Assets.Stop()
	var polishModel string
	var metaRaw []byte
	if err := pool.QueryRow(ctx, `SELECT polish_model, metadata FROM voice_assets WHERE take_id = $1`, "take-high-1").Scan(&polishModel, &metaRaw); err != nil {
		t.Fatalf("failed to query archived high take: %v", err)
	}
	var meta map[string]any
	_ = json.Unmarshal(metaRaw, &meta)
	if polishModel != "qwen3.8-max" || meta["prompt_version"] != prompts.PromptVersionStructureHigh ||
		meta["polish_mode"] != "structure_light" || meta["structure_level"] != "high" {
		t.Fatalf("unexpected archived high take: model=%q meta=%v", polishModel, meta)
	}
}
