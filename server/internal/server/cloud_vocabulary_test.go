package server_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestCloudVocabularyAtInference(t *testing.T) {
	upstream := make(chan []byte, 4)
	e := newTeamVocabEnv(t, func(body []byte) { upstream <- body })
	admin := e.login("admin@company.com", "Admin")
	alice := e.login("alice@company.com", "Alice")
	bob := e.login("bob@company.com", "Bob")
	code, created := e.do("POST", "/api/v1/admin/vocab/team", admin.token, map[string]any{"term": "lookee"})
	if code != 201 {
		t.Fatal(code, created)
	}
	teamID := created["term"].(map[string]any)["id"].(string)
	change := func(path, method, name, source, state string) {
		t.Helper()
		code, body := e.do(method, path, alice.token, map[string]any{"terms": []any{map[string]any{"term": name, "source": source, "state": state}}})
		if code != 200 {
			t.Fatal(method, code, body)
		}
	}
	if code, body := e.do("POST", "/api/v1/projects", alice.token, map[string]any{"name": "PrivateClient", "key": "PCA", "visibility": "private"}); code != 201 {
		t.Fatal(code, body)
	}
	change("/api/v1/vocab/import", "POST", "Codex", "default", "active")
	code, listed := e.do("GET", "/api/v1/vocab/words", alice.token, nil)
	if code != http.StatusOK {
		t.Fatal(code, listed)
	}
	for _, row := range listed["terms"].([]any) {
		word := row.(map[string]any)
		if word["source"] == "default" || word["term"] == "Codex" {
			t.Fatalf("unexpected preset in member vocabulary: %v", word)
		}
	}
	change("/api/v1/vocab/import", "POST", "OnlyAlice", "manual", "active")
	change("/api/v1/vocab/import", "POST", "lookee", "team", "active")
	if code, body := e.do("PATCH", "/api/v1/admin/vocab/team/"+teamID, admin.token, map[string]any{"term": "LookEE"}); code != 200 {
		t.Fatal(code, body)
	}
	// Allow qwen-audio-3.1-asr-flash alongside the defaults so native mode can be tested.
	if code, body := e.do("PUT", "/api/v1/admin/provider", admin.token, map[string]any{
		"models": []map[string]any{
			{"id": "qwen3-asr-flash", "name": "Qwen3-ASR Flash", "capabilities": []string{"asr"}, "default_for": []string{"asr"}},
			{"id": "qwen-audio-3.1-asr-flash", "name": "Qwen-Audio 3.1 ASR Flash", "capabilities": []string{"asr"}},
			{"id": "deepseek-v4.1-flash", "name": "DeepSeek V4.1 Flash", "capabilities": []string{"polish", "translate"}, "default_for": []string{"polish", "translate"}},
			{"id": "qwen3.6-flash", "name": "Qwen3.6 Flash", "capabilities": []string{"vision"}, "default_for": []string{"vision"}},
		},
	}); code != 200 {
		t.Fatal(code, body)
	}
	call := func(user visMember, format string, marked bool) string {
		t.Helper()
		if format == "polish" {
			body := `{"mode":"light","text":"field context about lookee","use_cloud_vocab":` + map[bool]string{true: "true", false: "false"}[marked] + `}`
			req, _ := http.NewRequest("POST", e.ts.URL+"/api/v1/dictation/polish", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+user.token)
			req.Header.Set("Content-Type", "application/json")
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if res.StatusCode != 200 {
				msg, _ := io.ReadAll(res.Body)
				t.Fatal(res.StatusCode, string(msg))
			}
		} else {
			fields := map[string]string{
				"context_before": "field context",
				"stage":          "chunk",
			}
			if !marked {
				fields["use_cloud_vocab"] = "false"
			}
			if format == "native" {
				if code, body := e.do("PUT", "/api/v1/admin/provider", admin.token, map[string]any{
					"default_asr": "qwen-audio-3.1-asr-flash",
				}); code != 200 {
					t.Fatal(code, body)
				}
				fields["language"] = "zh"
			} else {
				if code, body := e.do("PUT", "/api/v1/admin/provider", admin.token, map[string]any{
					"default_asr": "qwen3-asr-flash",
				}); code != 200 {
					t.Fatal(code, body)
				}
			}
			res, out := postASRTranscribe(t, e.ts.URL, user.token, testWAVBytes(), fields)
			if res.StatusCode != 200 {
				t.Fatal(res.StatusCode, out)
			}
		}
		select {
		case data := <-upstream:
			return string(data)
		default:
			t.Fatal("missing upstream request")
			return ""
		}
	}
	expect := func(data string, want, absent []string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(data, w) {
				t.Fatalf("missing %q in %s", w, data)
			}
		}
		for _, w := range absent {
			if strings.Contains(data, w) {
				t.Fatalf("unexpected %q in %s", w, data)
			}
		}
	}
	expect(call(alice, "compatible", true), []string{"LookEE", "field context", "OnlyAlice", "PrivateClient"}, []string{"lookee", "Codex", "tmux"})
	expect(call(bob, "compatible", true), []string{"LookEE"}, []string{"OnlyAlice", "PrivateClient"})
	expect(call(alice, "compatible", false), []string{"field context"}, []string{"LookEE", "OnlyAlice"})
	change("/api/v1/vocab/words", "PATCH", "Codex", "manual", "active")
	expect(call(alice, "compatible", true), []string{"Codex"}, nil)
	change("/api/v1/vocab/words", "PATCH", "LOOKee", "manual", "active")
	change("/api/v1/vocab/import", "POST", "lookee", "manual", "active")
	change("/api/v1/vocab/sync", "POST", "lookee", "manual", "active")
	native := call(alice, "native", true)
	var n struct {
		Parameters struct {
			Vocabulary map[string]int
			Language   []string `json:"language_hints"`
		}
	}
	if err := json.NewDecoder(bytes.NewBufferString(native)).Decode(&n); err != nil || n.Parameters.Vocabulary["LOOKee"] != 50 || len(n.Parameters.Language) != 1 {
		t.Fatal(native, err)
	}
	expect(call(alice, "polish", true), []string{"LOOKee", "field context"}, []string{"LookEE", "OnlyAlice"})
	change("/api/v1/vocab/words", "PATCH", "LOOKee", "manual", "removed")
	change("/api/v1/vocab/sync", "POST", "lookee", "manual", "active")
	expect(call(alice, "compatible", true), []string{"OnlyAlice"}, []string{"LookEE", "LOOKee", "lookee"})
	change("/api/v1/vocab/words", "PATCH", "LookEE", "team", "active")
	expect(call(alice, "compatible", true), []string{"LookEE"}, []string{"LOOKee"})
	// A second device holding an old revision cannot undo this restore. The batch is atomic.
	code, _ = e.do("PATCH", "/api/v1/vocab/words", alice.token, map[string]any{"terms": []any{
		map[string]any{"term": "ShouldRollback", "source": "manual", "state": "active"},
		map[string]any{"term": "LOOKee", "source": "manual", "state": "active", "if_revision": 0},
	}})
	if code != http.StatusConflict {
		t.Fatalf("stale batch returned %d", code)
	}
	expect(call(alice, "compatible", true), []string{"LookEE"}, []string{"ShouldRollback", "LOOKee"})
}

func TestSuggestedVocabularyCappedToLatestTwenty(t *testing.T) {
	e := newTeamVocabEnv(t, nil)
	alice := e.login("alice@company.com", "Alice")
	if code, body := e.do("PATCH", "/api/v1/vocab/words", alice.token, map[string]any{
		"terms": []any{map[string]any{"term": "ActiveKeep", "source": "manual", "state": "active"}},
	}); code != 200 {
		t.Fatal(code, body)
	}
	for i := 1; i <= 25; i++ {
		name := "SugWord" + string(rune('A'+(i-1)/26)) + string(rune('a'+(i-1)%26))
		if code, body := e.do("PATCH", "/api/v1/vocab/words", alice.token, map[string]any{
			"terms": []any{map[string]any{"term": name, "source": "learned", "state": "suggested"}},
		}); code != 200 {
			t.Fatal(code, body)
		}
	}
	code, listed := e.do("GET", "/api/v1/vocab/words", alice.token, nil)
	if code != http.StatusOK {
		t.Fatal(code, listed)
	}
	var sugCount int
	var hasActive bool
	for _, row := range listed["terms"].([]any) {
		word := row.(map[string]any)
		if word["state"] == "suggested" {
			sugCount++
		}
		if word["term"] == "ActiveKeep" && word["state"] == "active" {
			hasActive = true
		}
	}
	if !hasActive || sugCount != 20 {
		t.Fatalf("expected ActiveKeep + 20 suggested terms, got hasActive=%v sugCount=%d", hasActive, sugCount)
	}
}
