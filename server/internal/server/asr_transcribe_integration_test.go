package server_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/blurt/team-server/internal/config"
	"github.com/blurt/team-server/internal/db"
	"github.com/blurt/team-server/internal/server"
)

func postASRTranscribe(t *testing.T, baseURL, token string, audio []byte, fields map[string]string) (*http.Response, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if audio != nil {
		part, err := mw.CreateFormFile("audio", "audio.wav")
		if err != nil {
			t.Fatalf("CreateFormFile: %v", err)
		}
		if _, err := part.Write(audio); err != nil {
			t.Fatalf("write audio: %v", err)
		}
	}
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatalf("WriteField %s: %v", k, err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}

	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/v1/asr/transcribe", &buf)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do POST /api/v1/asr/transcribe: %v", err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

func makeWAVForTest(seconds int, sampleRate uint32) []byte {
	byteRate := sampleRate * 2
	dataSize := byteRate * uint32(seconds)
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

func TestUnifiedASRTranscribeAndArchival(t *testing.T) {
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

	type capturedCall struct {
		Path string
		Body map[string]any
		Raw  string
	}
	var mu sync.Mutex
	var captured []capturedCall
	var upstreamHandler func(r *http.Request, raw []byte, req map[string]any) (int, map[string]any)

	mockDashScope := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(raw, &req)
		mu.Lock()
		captured = append(captured, capturedCall{Path: r.URL.Path, Body: req, Raw: string(raw)})
		h := upstreamHandler
		mu.Unlock()

		status, respBody := h(r, raw, req)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(respBody)
	}))
	defer mockDashScope.Close()

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	cfg.DevLocalAuth = true
	cfg.InitialAdminEmails = map[string]struct{}{"admin@team.local": {}}
	cfg.DashScopeBaseURL = mockDashScope.URL + "/compatible-mode/v1"
	cfg.DashScopeAPIKey = "sk-test-unified-asr"
	cfg.DefaultTokenLimit = 50000
	cfg.DefaultASRSecondsLimit = 3600
	cfg.MemoryWorkerEnabled = false

	ossMock := newMemOSS()
	app := server.NewApp(cfg, pool, ossMock, nil)
	defer app.Close()

	ts := httptest.NewServer(app.Router)
	defer ts.Close()
	cfg.PublicBaseURL = ts.URL

	doJSON := func(method, path, token string, body any) (*http.Response, map[string]any) {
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
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("do %s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp, out
	}

	adminJWT := devLogin(t, ts.URL, "admin@team.local", "Admin").Tokens.AccessToken
	bobJWT := devLogin(t, ts.URL, "bob@team.local", "Bob").Tokens.AccessToken

	// Enable qwen-audio-3.1-asr-flash in provider catalog
	resp, provOut := doJSON("PUT", "/api/v1/admin/provider", adminJWT, map[string]any{
		"models": []map[string]any{
			{"id": "qwen3-asr-flash", "name": "Qwen3-ASR Flash", "capabilities": []string{"asr"}, "default_for": []string{"asr"}},
			{"id": "qwen-audio-3.1-asr-flash", "name": "Qwen-Audio 3.1 ASR Flash", "capabilities": []string{"asr"}},
			{"id": "deepseek-v4.1-flash", "name": "DeepSeek V4.1 Flash", "capabilities": []string{"polish"}, "default_for": []string{"polish"}},
			{"id": "qwen3.6-flash", "name": "Qwen3.6 Flash", "capabilities": []string{"vision"}, "default_for": []string{"vision"}},
		},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("update provider: %d %v", resp.StatusCode, provOut)
	}

	// Seed team vocabulary terms (for compatible vocab injection + native 50/5 weight split)
	for i := 0; i < 60; i++ {
		term := fmt.Sprintf("TeamTerm%02d", i)
		resp, out := doJSON("POST", "/api/v1/admin/vocab/team", adminJWT, map[string]any{"term": term})
		if resp.StatusCode != 201 {
			t.Fatalf("seed team term %s: %d %v", term, resp.StatusCode, out)
		}
	}

	resetCalls := func() {
		mu.Lock()
		captured = nil
		mu.Unlock()
	}
	getCalls := func() []capturedCall {
		mu.Lock()
		defer mu.Unlock()
		cp := make([]capturedCall, len(captured))
		copy(cp, captured)
		return cp
	}

	// -----------------------------------------------------------------
	// Scenario 1: qwen3-asr-flash compatible call + cloud vocab + context_dump retry + echo retry
	// -----------------------------------------------------------------
	t.Run("compatible_vocab_context_dump_and_echo_retry", func(t *testing.T) {
		// 1a. Context dump retry: first upstream echoes 4 vocab words in order, retry drops words and succeeds.
		resetCalls()
		upstreamHandler = func(r *http.Request, raw []byte, req map[string]any) (int, map[string]any) {
			if strings.Contains(string(raw), "TeamTerm00") {
				return 200, map[string]any{
					"choices": []map[string]any{{"message": map[string]any{"content": "TeamTerm00, TeamTerm01, TeamTerm02, TeamTerm03"}}},
					"usage":   map[string]any{"seconds": 2.0},
				}
			}
			return 200, map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": "请把接口切到新的转写地址"}}},
				"usage":   map[string]any{"seconds": 2.0},
			}
		}

		resp, out := postASRTranscribe(t, ts.URL, bobJWT, makeWAVForTest(2, 16000), map[string]string{
			"model":          "qwen3-asr-flash",
			"language":       "zh",
			"stage":          "chunk",
			"take_id":        "take-compat-dump",
			"app_name":       "Cursor",
			"context_before": "当前文档标题",
			"vocabulary":     `["ExtraCustomTerm"]`,
		})
		if resp.StatusCode != 200 {
			t.Fatalf("expected 200, got %d %v", resp.StatusCode, out)
		}
		if out["text"] != "请把接口切到新的转写地址" || out["context_dump"] != true || out["retried"] != true || out["echo"] != false {
			t.Fatalf("unexpected context_dump response: %v", out)
		}
		calls := getCalls()
		if len(calls) != 2 {
			t.Fatalf("expected 2 upstream calls, got %d", len(calls))
		}
		if calls[0].Path != "/compatible-mode/v1/chat/completions" {
			t.Fatalf("unexpected path: %s", calls[0].Path)
		}
		if !strings.Contains(calls[0].Raw, "TeamTerm00") || !strings.Contains(calls[0].Raw, "ExtraCustomTerm") || !strings.Contains(calls[0].Raw, "当前文档标题") {
			t.Fatalf("first call missing cloud vocab, extra vocab, or context: %s", calls[0].Raw)
		}
		if strings.Contains(calls[1].Raw, "TeamTerm00") || !strings.Contains(calls[1].Raw, "当前文档标题") {
			t.Fatalf("retry call should omit vocab words while keeping field context: %s", calls[1].Raw)
		}

		// 1b. Echo retry (partial echo / long shared run with context_before -> shorter redo accepted).
		resetCalls()
		priorField := "我们昨天在会议室讨论了新版本的发布节奏和灰度计划"
		upstreamHandler = func(r *http.Request, raw []byte, req map[string]any) (int, map[string]any) {
			if strings.Contains(string(raw), priorField) {
				return 200, map[string]any{
					"choices": []map[string]any{{"message": map[string]any{"content": priorField + "，补充一下测试进度"}}},
					"usage":   map[string]any{"seconds": 2.0},
				}
			}
			return 200, map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": "补充一下测试进度"}}},
				"usage":   map[string]any{"seconds": 2.0},
			}
		}

		resp, out = postASRTranscribe(t, ts.URL, bobJWT, makeWAVForTest(2, 16000), map[string]string{
			"model":          "qwen3-asr-flash",
			"stage":          "chunk",
			"take_id":        "take-compat-echo",
			"app_name":       "Cursor",
			"context_before": priorField,
		})
		if resp.StatusCode != 200 {
			t.Fatalf("expected 200, got %d %v", resp.StatusCode, out)
		}
		if out["text"] != "补充一下测试进度" || out["echo"] != true || out["retried"] != true || out["context_dump"] != false {
			t.Fatalf("unexpected echo response: %v", out)
		}
		calls = getCalls()
		if len(calls) != 2 {
			t.Fatalf("expected 2 upstream calls, got %d", len(calls))
		}
		if strings.Contains(calls[1].Raw, priorField) || !strings.Contains(calls[1].Raw, "TeamTerm00") {
			t.Fatalf("echo retry should drop context while preserving vocab words: %s", calls[1].Raw)
		}

		// 1c. Nothing-echo: model echoes field text on silent clip; retry returns "" -> accepted.
		resetCalls()
		upstreamHandler = func(r *http.Request, raw []byte, req map[string]any) (int, map[string]any) {
			if strings.Contains(string(raw), priorField) {
				return 200, map[string]any{
					"choices": []map[string]any{{"message": map[string]any{"content": priorField + "。"}}},
					"usage":   map[string]any{"seconds": 1.0},
				}
			}
			return 200, map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": ""}}},
				"usage":   map[string]any{"seconds": 1.0},
			}
		}
		resp, out = postASRTranscribe(t, ts.URL, bobJWT, makeWAVForTest(1, 16000), map[string]string{
			"model":           "qwen3-asr-flash",
			"stage":           "chunk",
			"context_before":  priorField,
			"use_cloud_vocab": "false",
		})
		if resp.StatusCode != 200 || out["text"] != "" || out["echo"] != true || out["retried"] != true {
			t.Fatalf("nothing-echo failed: %d %v", resp.StatusCode, out)
		}

		// 1d. Explicit prompt override disables cloud vocab lookup.
		resetCalls()
		upstreamHandler = func(r *http.Request, raw []byte, req map[string]any) (int, map[string]any) {
			return 200, map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": "ok"}}},
				"usage":   map[string]any{"seconds": 1.0},
			}
		}
		resp, out = postASRTranscribe(t, ts.URL, bobJWT, makeWAVForTest(1, 16000), map[string]string{
			"model":  "qwen3-asr-flash",
			"stage":  "chunk",
			"prompt": "OnlyThisCustomPrompt",
		})
		if resp.StatusCode != 200 || out["text"] != "ok" {
			t.Fatalf("prompt override failed: %d %v", resp.StatusCode, out)
		}
		calls = getCalls()
		if len(calls) != 1 || !strings.Contains(calls[0].Raw, "OnlyThisCustomPrompt") || strings.Contains(calls[0].Raw, "TeamTerm00") {
			t.Fatalf("prompt override should send prompt without cloud vocab: %v", calls)
		}
	})

	// -----------------------------------------------------------------
	// Scenario 2: qwen-audio-3.1-asr-flash native upstream call (controlled via admin default_asr)
	// -----------------------------------------------------------------
	t.Run("native_qwen_audio_protocol", func(t *testing.T) {
		resetCalls()
		if resp, body := doJSON("PUT", "/api/v1/admin/provider", adminJWT, map[string]any{
			"default_asr": "qwen-audio-3.1-asr-flash",
		}); resp.StatusCode != 200 {
			t.Fatalf("switch default_asr to native failed: %d %v", resp.StatusCode, body)
		}
		t.Cleanup(func() {
			_, _ = doJSON("PUT", "/api/v1/admin/provider", adminJWT, map[string]any{
				"default_asr": "qwen3-asr-flash",
			})
		})
		upstreamHandler = func(r *http.Request, raw []byte, req map[string]any) (int, map[string]any) {
			return 200, map[string]any{
				"output": map[string]any{"text": "原生接口识别成功"},
				"usage":  map[string]any{"seconds": 3.0},
			}
		}

		longBefore := strings.Repeat("前", 450) + "结尾标记"
		resp, out := postASRTranscribe(t, ts.URL, bobJWT, makeWAVForTest(3, 48000), map[string]string{
			"language":       "zh",
			"stage":          "chunk",
			"take_id":        "take-native-1",
			"app_name":       "Slack",
			"context_before": longBefore,
			"vocabulary":     `["ExtraNative1","ExtraNative2"]`,
		})
		if resp.StatusCode != 200 {
			t.Fatalf("expected 200, got %d %v", resp.StatusCode, out)
		}
		if out["text"] != "原生接口识别成功" || out["model"] != "qwen-audio-3.1-asr-flash" || out["duration_ms"] != float64(3000) || out["asr_seconds"] != float64(3) {
			t.Fatalf("unexpected native response: %v", out)
		}

		calls := getCalls()
		if len(calls) != 1 {
			t.Fatalf("expected 1 upstream call, got %d", len(calls))
		}
		if calls[0].Path != "/api/v1/services/aigc/multimodal-generation/generation" {
			t.Fatalf("unexpected native path: %s", calls[0].Path)
		}
		params := calls[0].Body["parameters"].(map[string]any)
		if params["format"] != "wav" || params["sample_rate"] != "48000" {
			t.Fatalf("unexpected native format/sample_rate: %v", params)
		}
		hints := params["language_hints"].([]any)
		if len(hints) != 1 || hints[0] != "zh" {
			t.Fatalf("unexpected native language_hints: %v", hints)
		}
		vocab := params["vocabulary"].(map[string]any)
		if len(vocab) < 60 {
			t.Fatalf("expected >=60 hotwords in native vocabulary, got %d", len(vocab))
		}
		var weight50, weight5 int
		for _, v := range vocab {
			switch int(v.(float64)) {
			case 50:
				weight50++
			case 5:
				weight5++
			default:
				t.Fatalf("unexpected hotword weight: %v", v)
			}
		}
		if weight50 != 50 || weight5 != len(vocab)-50 {
			t.Fatalf("expected 50 weight=50 and %d weight=5, got %d / %d", len(vocab)-50, weight50, weight5)
		}
		if vocab["ExtraNative1"] == nil || vocab["ExtraNative2"] == nil {
			t.Fatalf("expected extra vocab merged into native vocabulary")
		}

		// Verify context turn tail is capped at 400 runes and keeps the end ("结尾标记").
		inputMsgs := calls[0].Body["input"].(map[string]any)["messages"].([]any)
		if len(inputMsgs) != 2 {
			t.Fatalf("expected 2 native messages (context + audio), got %d", len(inputMsgs))
		}
		ctxText := inputMsgs[0].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
		if len([]rune(ctxText)) != 400 || !strings.HasSuffix(ctxText, "结尾标记") {
			t.Fatalf("expected 400-rune tail ending in 结尾标记, got len=%d suffix=%q", len([]rune(ctxText)), ctxText[max(0, len(ctxText)-20):])
		}
	})

	// -----------------------------------------------------------------
	// Scenario 3: Multi-chunk dictation (stage=chunk) -> no voice_assets / no OSS writes,
	// every chunk billed under real take_id -> presign-upload(asr_audio) + commit + finalize
	// creates 1 clean voice_assets row with full audio.
	// -----------------------------------------------------------------
	t.Run("multi_chunk_billing_and_finalize_archival", func(t *testing.T) {
		chunkTakeID := "take-multichunk-001"
		ossMock.mu.Lock()
		initialOSSCount := len(ossMock.objects)
		ossMock.mu.Unlock()

		chunkIdx := 0
		upstreamHandler = func(r *http.Request, raw []byte, req map[string]any) (int, map[string]any) {
			chunkIdx++
			return 200, map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": fmt.Sprintf("第%d段语音", chunkIdx)}}},
				"usage":   map[string]any{"seconds": 2.0},
			}
		}

		for i := 0; i < 3; i++ {
			resp, out := postASRTranscribe(t, ts.URL, bobJWT, makeWAVForTest(2, 16000), map[string]string{
				"model":       "qwen3-asr-flash",
				"stage":       "chunk",
				"take_id":     chunkTakeID,
				"source_type": "dictation",
			})
			if resp.StatusCode != 200 || out["ok"] != true {
				t.Fatalf("chunk %d failed: %d %v", i, resp.StatusCode, out)
			}
		}

		// Give async pipeline a moment to ensure nothing was enqueued
		time.Sleep(150 * time.Millisecond)

		var ledgerCount int
		var ledgerSecs int64
		if err := pool.QueryRow(ctx, `SELECT count(*), coalesce(sum(asr_seconds), 0) FROM usage_ledger WHERE take_id = $1 AND job_type = 'asr'`, chunkTakeID).Scan(&ledgerCount, &ledgerSecs); err != nil {
			t.Fatalf("query usage_ledger: %v", err)
		}
		if ledgerCount != 3 || ledgerSecs != 6 {
			t.Fatalf("expected 3 chunk ledger rows totaling 6s, got %d rows / %ds", ledgerCount, ledgerSecs)
		}

		var assetCount int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM voice_assets WHERE take_id = $1`, chunkTakeID).Scan(&assetCount); err != nil {
			t.Fatalf("query voice_assets: %v", err)
		}
		if assetCount != 0 {
			t.Fatalf("expected 0 voice_assets rows from stage=chunk, got %d", assetCount)
		}

		ossMock.mu.Lock()
		afterChunksOSSCount := len(ossMock.objects)
		ossMock.mu.Unlock()
		if afterChunksOSSCount != initialOSSCount {
			t.Fatalf("expected 0 OSS writes from stage=chunk, got %d new objects", afterChunksOSSCount-initialOSSCount)
		}

		// Now upload stitched full audio via presign-upload(category="asr_audio") + commit + finalize(audio_file_id)
		fullWAV := makeWAVForTest(6, 16000)
		resp, pre := doJSON("POST", "/api/v1/storage/presign-upload", bobJWT, map[string]any{
			"category":     "asr_audio",
			"filename":     chunkTakeID + ".wav",
			"content_type": "audio/wav",
			"size_bytes":   len(fullWAV),
		})
		if resp.StatusCode != 200 {
			t.Fatalf("presign asr_audio: %d %v", resp.StatusCode, pre)
		}
		fileID := pre["file_id"].(string)
		objKey := pre["object_key"].(string)
		_, _ = ossMock.PutObject(ctx, objKey, "audio/wav", fullWAV)

		resp, com := doJSON("POST", "/api/v1/storage/commit", bobJWT, map[string]any{
			"file_id":    fileID,
			"etag":       "etag-full-wav",
			"size_bytes": len(fullWAV),
		})
		if resp.StatusCode != 200 {
			t.Fatalf("commit asr_audio: %d %v", resp.StatusCode, com)
		}

		resp, fin := doJSON("POST", "/api/v1/assets/voice/finalize", bobJWT, map[string]any{
			"take_id":       chunkTakeID,
			"source_type":   "dictation",
			"raw_text":      "第1段语音第2段语音第3段语音",
			"polished_text": "第一段语音，第二段语音，第三段语音。",
			"audio_file_id": fileID,
			"duration_ms":   6000,
		})
		if resp.StatusCode != 200 {
			t.Fatalf("finalize multichunk: %d %v", resp.StatusCode, fin)
		}
		asset := fin["asset"].(map[string]any)
		if asset["audio_file_id"] != fileID || asset["audio_path"] != objKey || asset["duration_ms"] != float64(6000) || asset["raw_text"] != "第1段语音第2段语音第3段语音" {
			t.Fatalf("unexpected finalized asset: %v", asset)
		}
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM voice_assets WHERE take_id = $1`, chunkTakeID).Scan(&assetCount); err != nil || assetCount != 1 {
			t.Fatalf("expected exactly 1 voice_assets row, got %d (err=%v)", assetCount, err)
		}
	})

	// -----------------------------------------------------------------
	// Scenario 4: Single-take Retry (stage=final twice on same take_id)
	// raw_text and duration_ms overwrite cleanly instead of concatenating/summing.
	// -----------------------------------------------------------------
	t.Run("single_take_retry_overwrites_raw_text_and_duration", func(t *testing.T) {
		retryTakeID := "take-single-retry-001"

		upstreamHandler = func(r *http.Request, raw []byte, req map[string]any) (int, map[string]any) {
			return 200, map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": "第一次识别结果"}}},
				"usage":   map[string]any{"seconds": 2.0},
			}
		}
		resp, out1 := postASRTranscribe(t, ts.URL, bobJWT, makeWAVForTest(2, 16000), map[string]string{
			"model":       "qwen3-asr-flash",
			"stage":       "final",
			"take_id":     retryTakeID,
			"source_type": "dictation",
		})
		if resp.StatusCode != 200 || out1["text"] != "第一次识别结果" {
			t.Fatalf("first final failed: %d %v", resp.StatusCode, out1)
		}

		// Wait until first archival lands
		waitRaw := func(wantText string, wantDur int) {
			t.Helper()
			deadline := time.Now().Add(5 * time.Second)
			for {
				var rawText string
				var durMS int
				err := pool.QueryRow(ctx, `SELECT raw_text, duration_ms FROM voice_assets WHERE take_id = $1`, retryTakeID).Scan(&rawText, &durMS)
				if err == nil && rawText == wantText && durMS == wantDur {
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("timed out waiting for raw_text=%q duration_ms=%d; last=(%q, %d, err=%v)", wantText, wantDur, rawText, durMS, err)
				}
				time.Sleep(25 * time.Millisecond)
			}
		}
		waitRaw("第一次识别结果", 2000)

		// Second stage=final retry on the exact same take_id
		upstreamHandler = func(r *http.Request, raw []byte, req map[string]any) (int, map[string]any) {
			return 200, map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": "重试后的最终识别结果"}}},
				"usage":   map[string]any{"seconds": 3.0},
			}
		}
		resp, out2 := postASRTranscribe(t, ts.URL, bobJWT, makeWAVForTest(3, 16000), map[string]string{
			"model":       "qwen3-asr-flash",
			"stage":       "final",
			"take_id":     retryTakeID,
			"source_type": "dictation",
		})
		if resp.StatusCode != 200 || out2["text"] != "重试后的最终识别结果" {
			t.Fatalf("second final failed: %d %v", resp.StatusCode, out2)
		}

		// Must overwrite (3000, not 5000; "重试后的最终识别结果", not "第一次识别结果 重试后的最终识别结果")
		waitRaw("重试后的最终识别结果", 3000)

		// Apply a manual correction, then run stage=preview: must NOT touch voice_assets!
		if finResp, finBody := doJSON("POST", "/api/v1/assets/voice/finalize", bobJWT, map[string]any{
			"take_id":        retryTakeID,
			"corrected_text": "用户手动改正后的文本",
		}); finResp.StatusCode != 200 {
			t.Fatalf("finalize correction failed: %d %v", finResp.StatusCode, finBody)
		}

		upstreamHandler = func(r *http.Request, raw []byte, req map[string]any) (int, map[string]any) {
			return 200, map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": "仅预览不应落库"}}},
				"usage":   map[string]any{"seconds": 2.0},
			}
		}
		respPreview, outPreview := postASRTranscribe(t, ts.URL, bobJWT, makeWAVForTest(2, 16000), map[string]string{
			"model":       "qwen3-asr-flash",
			"stage":       "preview",
			"take_id":     retryTakeID,
			"source_type": "dictation",
		})
		if respPreview.StatusCode != 200 || outPreview["text"] != "仅预览不应落库" {
			t.Fatalf("preview transcribe failed: %d %v", respPreview.StatusCode, outPreview)
		}
		time.Sleep(150 * time.Millisecond)
		var rawAfterPreview string
		var corrAfterPreview *string
		if err := pool.QueryRow(ctx, `SELECT raw_text, corrected_text FROM voice_assets WHERE take_id = $1`, retryTakeID).Scan(&rawAfterPreview, &corrAfterPreview); err != nil {
			t.Fatalf("query after preview: %v", err)
		}
		if rawAfterPreview != "重试后的最终识别结果" || corrAfterPreview == nil || *corrAfterPreview != "用户手动改正后的文本" {
			t.Fatalf("preview mutated voice_assets: raw=%q corrected=%v", rawAfterPreview, corrAfterPreview)
		}

		// Now finalize replacement with clear_corrected=true: overwrites raw/polished and clears corrected_text to NULL.
		if finResp, finBody := doJSON("POST", "/api/v1/assets/voice/finalize", bobJWT, map[string]any{
			"take_id":         retryTakeID,
			"source_type":     "dictation",
			"raw_text":        "重新识别原文",
			"polished_text":   "重新识别润色后",
			"clear_corrected": true,
		}); finResp.StatusCode != 200 {
			t.Fatalf("finalize replace failed: %d %v", finResp.StatusCode, finBody)
		}
		var rawAfterReplace, polAfterReplace string
		var corrAfterReplace *string
		if err := pool.QueryRow(ctx, `SELECT raw_text, polished_text, corrected_text FROM voice_assets WHERE take_id = $1`, retryTakeID).Scan(&rawAfterReplace, &polAfterReplace, &corrAfterReplace); err != nil {
			t.Fatalf("query after replace: %v", err)
		}
		if rawAfterReplace != "重新识别原文" || polAfterReplace != "重新识别润色后" || corrAfterReplace != nil {
			t.Fatalf("replace finalize mismatch: raw=%q pol=%q corrected=%v", rawAfterReplace, polAfterReplace, corrAfterReplace)
		}
	})

	// -----------------------------------------------------------------
	// Scenario 5: Old /api/v1/proxy/asr/* routes return 404 + error mapping checks
	// -----------------------------------------------------------------
	t.Run("old_asr_routes_return_404_and_error_mapping", func(t *testing.T) {
		removedPaths := []string{
			"/api/v1/proxy/asr/chat/completions",
			"/api/v1/proxy/asr/native",
			"/api/v1/proxy/asr/api/v1/services/aigc/multimodal-generation/generation",
			"/api/v1/services/aigc/multimodal-generation/generation",
		}
		for _, p := range removedPaths {
			resp, _ := doJSON("POST", p, bobJWT, map[string]any{"model": "qwen3-asr-flash"})
			if resp.StatusCode != http.StatusNotFound {
				t.Errorf("removed route %s returned %d, want 404", p, resp.StatusCode)
			}
		}

		// Audio sent to /api/v1/proxy/chat/completions must be rejected with 410 use_asr_transcribe
		resp, errBody := doJSON("POST", "/api/v1/proxy/chat/completions", bobJWT, map[string]any{
			"model": "qwen3-asr-flash",
			"messages": []map[string]any{
				{"role": "user", "content": []map[string]any{{"type": "input_audio", "input_audio": map[string]any{"data": "data:audio/wav;base64,AAAA"}}}},
			},
		})
		if resp.StatusCode != http.StatusGone || errBody["code"] != "use_asr_transcribe" {
			t.Fatalf("audio on chat/completions: got %d %v, want 410 use_asr_transcribe", resp.StatusCode, errBody)
		}

		// Wrong HTTP method on a real /api route must still return 405 (not 404)
		resp, _ = doJSON("GET", "/api/v1/asr/transcribe", bobJWT, nil)
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("GET /api/v1/asr/transcribe: got %d, want 405", resp.StatusCode)
		}

		// Missing audio -> 400 bad_request
		resp, errBody = postASRTranscribe(t, ts.URL, bobJWT, nil, map[string]string{"model": "qwen3-asr-flash"})
		if resp.StatusCode != http.StatusBadRequest || errBody["code"] != "bad_request" {
			t.Fatalf("missing audio: got %d %v, want 400 bad_request", resp.StatusCode, errBody)
		}

		// Legacy client sending a stale/unknown model is ignored and routed to server default_asr (no 403)
		upstreamHandler = func(r *http.Request, raw []byte, req map[string]any) (int, map[string]any) {
			return 200, map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": "忽略旧模型名"}}},
				"usage":   map[string]any{"seconds": 1.0},
			}
		}
		resp, staleBody := postASRTranscribe(t, ts.URL, bobJWT, makeWAVForTest(1, 16000), map[string]string{
			"model": "not-an-enabled-model",
			"stage": "chunk",
		})
		if resp.StatusCode != http.StatusOK || staleBody["model"] != "qwen3-asr-flash" || staleBody["text"] != "忽略旧模型名" {
			t.Fatalf("legacy stale model: got %d %v, want 200 routed to qwen3-asr-flash", resp.StatusCode, staleBody)
		}

		// Upstream 401/402/403 must NEVER leak as Yapper's own auth/quota; mapped to 503 provider_error
		for _, upstreamCode := range []int{401, 402, 403} {
			code := upstreamCode
			upstreamHandler = func(r *http.Request, raw []byte, req map[string]any) (int, map[string]any) {
				return code, map[string]any{"error": "upstream auth/billing failure"}
			}
			resp, errBody = postASRTranscribe(t, ts.URL, bobJWT, makeWAVForTest(1, 16000), map[string]string{"stage": "chunk"})
			if resp.StatusCode != http.StatusServiceUnavailable || errBody["code"] != "provider_error" {
				t.Fatalf("upstream %d: got %d %v, want 503 provider_error", code, resp.StatusCode, errBody)
			}
		}

		// Upstream 400 -> 422 upstream_rejected (non-retryable)
		upstreamHandler = func(r *http.Request, raw []byte, req map[string]any) (int, map[string]any) {
			return http.StatusBadRequest, map[string]any{"error": "bad audio"}
		}
		resp, errBody = postASRTranscribe(t, ts.URL, bobJWT, makeWAVForTest(1, 16000), map[string]string{"stage": "chunk"})
		if resp.StatusCode != http.StatusUnprocessableEntity || errBody["code"] != "upstream_rejected" {
			t.Fatalf("upstream 400: got %d %v, want 422 upstream_rejected", resp.StatusCode, errBody)
		}

		// Upstream 500 -> 502 upstream_error
		upstreamHandler = func(r *http.Request, raw []byte, req map[string]any) (int, map[string]any) {
			return http.StatusInternalServerError, map[string]any{"error": "upstream failure"}
		}
		resp, errBody = postASRTranscribe(t, ts.URL, bobJWT, makeWAVForTest(1, 16000), map[string]string{"stage": "chunk"})
		if resp.StatusCode != http.StatusBadGateway || errBody["code"] != "upstream_error" {
			t.Fatalf("upstream 500: got %d %v, want 502 upstream_error", resp.StatusCode, errBody)
		}

		// Empty-answer-with-context safety net: blank response for >=0.4s audio retries once without context
		emptyCalls := 0
		upstreamHandler = func(r *http.Request, raw []byte, req map[string]any) (int, map[string]any) {
			emptyCalls++
			if emptyCalls == 1 {
				return http.StatusOK, map[string]any{
					"choices": []map[string]any{{"message": map[string]any{"content": ""}}},
					"usage":   map[string]any{"seconds": 1},
				}
			}
			return http.StatusOK, map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": "尾段识别结果"}}},
				"usage":   map[string]any{"seconds": 1},
			}
		}
		resp, okBody := postASRTranscribe(t, ts.URL, bobJWT, makeWAVForTest(1, 16000), map[string]string{
			"stage":         "chunk",
			"context_prior": "上一段结尾文本",
		})
		if resp.StatusCode != http.StatusOK || okBody["text"] != "尾段识别结果" || okBody["retried"] != true {
			t.Fatalf("empty-answer safety net: got %d %v", resp.StatusCode, okBody)
		}

		// Finalize preserves asr_model and polish_model for chunked takes
		finResp, finBody := doJSON("POST", "/api/v1/assets/voice/finalize", bobJWT, map[string]any{
			"take_id":       "d-finalize-model-1",
			"source_type":   "dictation",
			"raw_text":      "测试",
			"polished_text": "测试。",
			"asr_model":     "qwen-audio-3.1-asr-flash",
			"polish_model":  "deepseek-v4.1-flash",
			"duration_ms":   1500,
		})
		if finResp.StatusCode != http.StatusOK {
			t.Fatalf("finalize with models failed: %d %v", finResp.StatusCode, finBody)
		}
		assetObj, _ := finBody["asset"].(map[string]any)
		if assetObj["asr_model"] != "qwen-audio-3.1-asr-flash" || assetObj["polish_model"] != "deepseek-v4.1-flash" {
			t.Fatalf("expected asr_model & polish_model persisted, got %v", assetObj)
		}

		// Upstream 429 -> 429 rate_limited
		upstreamHandler = func(r *http.Request, raw []byte, req map[string]any) (int, map[string]any) {
			return http.StatusTooManyRequests, map[string]any{"error": "throttled"}
		}
		resp, errBody = postASRTranscribe(t, ts.URL, bobJWT, makeWAVForTest(1, 16000), map[string]string{"stage": "chunk"})
		if resp.StatusCode != http.StatusTooManyRequests || errBody["code"] != "rate_limited" {
			t.Fatalf("upstream 429: got %d %v, want 429 rate_limited", resp.StatusCode, errBody)
		}

		// Upstream 504 -> 504 timeout
		upstreamHandler = func(r *http.Request, raw []byte, req map[string]any) (int, map[string]any) {
			return http.StatusGatewayTimeout, map[string]any{"error": "timed out"}
		}
		resp, errBody = postASRTranscribe(t, ts.URL, bobJWT, makeWAVForTest(1, 16000), map[string]string{"stage": "chunk"})
		if resp.StatusCode != http.StatusGatewayTimeout || errBody["code"] != "timeout" {
			t.Fatalf("upstream 504: got %d %v, want 504 timeout", resp.StatusCode, errBody)
		}
	})
}
