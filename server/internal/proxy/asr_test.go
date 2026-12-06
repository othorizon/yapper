package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestUsesNativeDashScopeASR(t *testing.T) {
	cases := []struct {
		model string
		want  bool
	}{
		{"qwen3-asr-flash", false},
		{"qwen3-asr-flash-realtime", false},
		{"qwen-audio-3.1-asr-flash", true},
		{"QWEN-AUDIO-3.0-ASR-FLASH", true},
		{"fun-asr-flash", true},
		{"Fun-ASR-Flash-v2", true},
		{"", false},
	}
	for _, tc := range cases {
		if got := usesNativeDashScopeASR(tc.model); got != tc.want {
			t.Errorf("usesNativeDashScopeASR(%q) = %v, want %v", tc.model, got, tc.want)
		}
	}
}

func TestTailRunes(t *testing.T) {
	s := strings.Repeat("中", 450)
	got := tailRunes(s, 400)
	if len([]rune(got)) != 400 {
		t.Fatalf("expected 400 runes, got %d", len([]rune(got)))
	}
	short := "abc你好"
	if tailRunes(short, 400) != short {
		t.Fatalf("expected short string unchanged")
	}
	mixed := "prefix-" + strings.Repeat("甲", 398) + "XY"
	if got := tailRunes(mixed, 400); got != strings.Repeat("甲", 398)+"XY" {
		t.Fatalf("unexpected tail: %q", got)
	}
}

func TestCountSyllablesAndEchoesPrior(t *testing.T) {
	if got := countSyllables("hello world"); got != 3 {
		t.Fatalf("countSyllables(hello world) = %d, want 3", got)
	}
	if got := countSyllables("我们明天下午三点开会"); got != 10 {
		t.Fatalf("countSyllables(chinese) = %d, want 10", got)
	}
	if got := countSyllables("HTTP"); got != 1 {
		t.Fatalf("countSyllables(HTTP) = %d, want 1", got)
	}
	if got := countSyllables("我们hello测试"); got != 6 {
		t.Fatalf("countSyllables(mixed) = %d, want 6", got)
	}

	// Longest shared run strips spaces, punctuation, and normalizes NFKC / case.
	if run := longestSharedRun("Hello, World! ＡＢＣ 123", "hello world abc123"); run != 16 {
		t.Fatalf("longestSharedRun = %d, want 16", run)
	}

	// echoesPrior triggers on shared run >= 12.
	prior := "请帮我检查一下昨天的上线记录"
	if !echoesPrior("请帮我检查一下昨天的上线记录，好的", prior, 3.0) {
		t.Fatalf("expected echoesPrior true for >=12 shared run")
	}
	if echoesPrior("好的收到", prior, 2.0) {
		t.Fatalf("expected echoesPrior false for unrelated short text")
	}

	// echoesPrior triggers on > 10 syllables/sec when seconds >= 1.
	longText := strings.Repeat("我们今天要讨论这个方案的细节", 3) // 42 CJK syllables in 2 seconds -> 21 > 10*2
	if !echoesPrior(longText, "unrelated prior", 2.0) {
		t.Fatalf("expected echoesPrior true when syllables > 10*seconds")
	}

	// isNothingEcho: empty redo and >=80% of bare(text) shared with fieldCtx.
	if !isNothingEcho("请帮我检查一下！", "Cursor\n请帮我检查一下", "") {
		t.Fatalf("expected isNothingEcho true")
	}
	if isNothingEcho("完全无关的说话内容", "Cursor\n请帮我检查一下", "") {
		t.Fatalf("expected isNothingEcho false when unrelated")
	}
	if isNothingEcho("请帮我检查一下！", "Cursor\n请帮我检查一下", "有内容") {
		t.Fatalf("expected isNothingEcho false when redo is non-empty")
	}
}

func TestLookupASRVocabulary(t *testing.T) {
	uid := uuid.New()
	svc := &Service{}

	// useCloud=true with nil lookup returns error.
	if _, err := svc.lookupASRVocabulary(context.Background(), uid, "hint", []string{"Yapper"}, true); err == nil {
		t.Fatal("expected error when s.vocabulary is nil and useCloud=true")
	}

	// useCloud=false deduplicates extra terms case-insensitively preserving order.
	got, err := svc.lookupASRVocabulary(context.Background(), uid, "hint", []string{" Yapper ", "yapper", "Blurt", ""}, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Join(got, ",") != "Yapper,Blurt" {
		t.Fatalf("got %v, want [Yapper Blurt]", got)
	}

	// useCloud=true merges cloud terms first then extra terms, deduplicating case-insensitively.
	var gotHint string
	var gotLimit int
	var gotRel bool
	svc.SetVocabularyLookup(func(ctx context.Context, gotUID uuid.UUID, hint string, limit int, relevantOnly bool) ([]string, error) {
		gotHint, gotLimit, gotRel = hint, limit, relevantOnly
		return []string{"LookEE", "Claude Code"}, nil
	})
	merged, err := svc.lookupASRVocabulary(context.Background(), uid, "Cursor\nfield", []string{"lookee", "Yapper", "CLAUDE CODE"}, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotHint != "Cursor\nfield" || gotLimit != 64 || gotRel {
		t.Fatalf("unexpected lookup args: hint=%q limit=%d rel=%v", gotHint, gotLimit, gotRel)
	}
	if strings.Join(merged, ",") != "LookEE,Claude Code,Yapper" {
		t.Fatalf("got %v, want [LookEE Claude Code Yapper]", merged)
	}

	// Lookup error propagates.
	svc.SetVocabularyLookup(func(context.Context, uuid.UUID, string, int, bool) ([]string, error) {
		return nil, errors.New("db down")
	})
	if _, err := svc.lookupASRVocabulary(context.Background(), uid, "", nil, true); err == nil {
		t.Fatal("expected lookup error to propagate")
	}
}

func TestBuildCompatibleASRPayload(t *testing.T) {
	p := asrRequestParams{
		model:         "qwen3-asr-flash",
		language:      "zh",
		appName:       "Cursor",
		contextHint:   "editor",
		contextPrior:  "prior tail",
		contextBefore: "before cursor",
		words:         []string{"Yapper", "LookEE"},
		audioDataURI:  "data:audio/wav;base64,AAAA",
	}

	payload, sysText := buildCompatibleASRPayload(p, true, true)
	wantSys := "Yapper, LookEE\nCursor\neditor\nprior tail\nbefore cursor"
	if sysText != wantSys {
		t.Fatalf("systemText = %q, want %q", sysText, wantSys)
	}
	opts := payload["asr_options"].(map[string]any)
	if opts["enable_itn"] != true || opts["language"] != "zh" {
		t.Fatalf("unexpected asr_options: %v", opts)
	}

	// Without words (vocab dump retry).
	_, sysNoWords := buildCompatibleASRPayload(p, false, true)
	if sysNoWords != "Cursor\neditor\nprior tail\nbefore cursor" {
		t.Fatalf("sysNoWords = %q", sysNoWords)
	}

	// Without context (echo retry).
	_, sysNoCtx := buildCompatibleASRPayload(p, true, false)
	if sysNoCtx != "Yapper, LookEE" {
		t.Fatalf("sysNoCtx = %q", sysNoCtx)
	}

	// Explicit prompt overrides words.
	p.prompt = "custom prompt"
	_, sysPrompt := buildCompatibleASRPayload(p, true, false)
	if sysPrompt != "custom prompt" {
		t.Fatalf("sysPrompt = %q, want custom prompt", sysPrompt)
	}
}

func TestBuildNativeASRPayload(t *testing.T) {
	words := make([]string, 65)
	for i := range words {
		words[i] = "Term" + string(rune('A'+(i%26))) + string(rune('0'+(i/26)))
	}
	longBefore := strings.Repeat("测", 500)
	p := asrRequestParams{
		model:         "qwen-audio-3.1-asr-flash",
		language:      "zh",
		appName:       "Slack",
		contextBefore: longBefore,
		words:         words,
		audioDataURI:  "data:audio/wav;base64,BBBB",
		sampleRate:    48000,
	}

	payload, ctxTurn := buildNativeASRPayload(p, true, true)
	if len([]rune(ctxTurn)) != 400 {
		t.Fatalf("expected 400-rune tail contextTurn, got %d", len([]rune(ctxTurn)))
	}
	if ctxTurn != strings.Repeat("测", 400) {
		t.Fatalf("expected tail 400 runes of context")
	}

	input := payload["input"].(map[string]any)
	msgs := input["messages"].([]map[string]any)
	if len(msgs) != 2 {
		t.Fatalf("expected 2 messages (context + audio), got %d", len(msgs))
	}
	params := payload["parameters"].(map[string]any)
	if params["format"] != "wav" || params["sample_rate"] != "48000" {
		t.Fatalf("unexpected format/sample_rate: %v", params)
	}
	hints := params["language_hints"].([]string)
	if len(hints) != 1 || hints[0] != "zh" {
		t.Fatalf("unexpected language_hints: %v", hints)
	}
	vocab := params["vocabulary"].(map[string]int)
	if len(vocab) != 65 {
		t.Fatalf("expected 65 vocab weights, got %d", len(vocab))
	}
	if vocab[words[0]] != 50 || vocab[words[49]] != 50 || vocab[words[50]] != 5 || vocab[words[64]] != 5 {
		t.Fatalf("unexpected hotword weights: [0]=%d [49]=%d [50]=%d [64]=%d",
			vocab[words[0]], vocab[words[49]], vocab[words[50]], vocab[words[64]])
	}

	// Without context: only audio message is sent.
	noCtxPayload, noCtxTurn := buildNativeASRPayload(p, true, false)
	if noCtxTurn != "" {
		t.Fatalf("expected empty contextTurn, got %q", noCtxTurn)
	}
	noCtxMsgs := noCtxPayload["input"].(map[string]any)["messages"].([]map[string]any)
	if len(noCtxMsgs) != 1 {
		t.Fatalf("expected 1 audio-only message, got %d", len(noCtxMsgs))
	}

	// Without words: vocabulary omitted.
	noWordsPayload, _ := buildNativeASRPayload(p, false, true)
	if _, ok := noWordsPayload["parameters"].(map[string]any)["vocabulary"]; ok {
		t.Fatal("expected vocabulary omitted when includeWords=false")
	}
}

func TestWriteASRUpstreamStatusMapping(t *testing.T) {
	cases := []struct {
		upstream int
		wantHTTP int
		wantCode string
	}{
		{429, http.StatusTooManyRequests, "rate_limited"},
		{408, http.StatusGatewayTimeout, "timeout"},
		{504, http.StatusGatewayTimeout, "timeout"},
		{400, http.StatusUnprocessableEntity, "upstream_rejected"},
		{422, http.StatusUnprocessableEntity, "upstream_rejected"},
		{401, http.StatusServiceUnavailable, "provider_error"},
		{402, http.StatusServiceUnavailable, "provider_error"},
		{403, http.StatusServiceUnavailable, "provider_error"},
		{500, http.StatusBadGateway, "upstream_error"},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		writeASRUpstreamStatus(rec, tc.upstream, "upstream detail")
		if rec.Code != tc.wantHTTP {
			t.Errorf("upstream %d -> HTTP %d, want %d", tc.upstream, rec.Code, tc.wantHTTP)
		}
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if body["code"] != tc.wantCode {
			t.Errorf("upstream %d -> code %v, want %q", tc.upstream, body["code"], tc.wantCode)
		}
	}
}
