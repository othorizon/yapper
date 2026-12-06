package proxy

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/blurt/team-server/internal/httpx"
	"github.com/google/uuid"
)

type VocabularyLookup func(context.Context, uuid.UUID, string, int, bool) ([]string, error)

func (s *Service) SetVocabularyLookup(lookup VocabularyLookup) { s.vocabulary = lookup }

// Only opted-in clients omit their own word hints. Unmarked clients retain their wire format.
func (s *Service) applyVocabulary(w http.ResponseWriter, r *http.Request, uid uuid.UUID, payload map[string]any, format string) ([]string, bool) {
	if r.Header.Get("X-Yapper-Vocabulary") != "cloud-v1" {
		return nil, true
	}
	container := payload
	if format == "native" {
		container, _ = payload["input"].(map[string]any)
	}
	messages, _ := container["messages"].([]any)
	var target map[string]any
	var hint string
	if format == "polish" {
		if len(messages) > 0 {
			target, _ = messages[len(messages)-1].(map[string]any)
		}
		if target == nil || target["role"] != "user" {
			return nil, true
		}
		hint = extractMessageContent(target["content"])
	} else {
		for _, raw := range messages {
			m, _ := raw.(map[string]any)
			if m["role"] == "system" {
				target = m
			}
			// extractMessageContent ignores audio data.
			hint += extractMessageContent(m["content"]) + "\n"
		}
	}
	limit := 64
	if format == "polish" {
		limit = 40
	}
	if s.vocabulary == nil {
		httpx.WriteError(w, 503, "vocab_unavailable", "vocabulary unavailable")
		return nil, false
	}
	terms, err := s.vocabulary(r.Context(), uid, hint, limit, format == "polish")
	if err != nil {
		httpx.WriteError(w, 503, "vocab_unavailable", "vocabulary unavailable")
		return nil, false
	}
	if len(terms) == 0 {
		return nil, true
	}
	switch format {
	case "native":
		params, _ := payload["parameters"].(map[string]any)
		if params == nil {
			params = map[string]any{}
			payload["parameters"] = params
		}
		weights := make(map[string]int, len(terms))
		for i, t := range terms {
			weight := 50
			if i >= 50 {
				weight = 5
			}
			weights[t] = weight
		}
		params["vocabulary"] = weights
	case "compatible":
		if target == nil {
			target = map[string]any{"role": "system"}
			payload["messages"] = append([]any{target}, messages...)
		}
		text := strings.Join(terms, ", ")
		if existing := extractMessageContent(target["content"]); existing != "" {
			text += "\n" + existing
		}
		target["content"] = []any{map[string]any{"type": "text", "text": text}}
	case "polish":
		target["content"] = "Words: " + strings.Join(terms, ", ") + "\n" + hint
	}
	return terms, true
}

// A recognizer sometimes transcribes four or more of its hints in list order.
// Count runs separated only by whitespace or punctuation, as the desktop decoder does.
func echoesVocabulary(text string, terms []string) bool {
	if len(terms) < 4 || text == "" {
		return false
	}
	order := make(map[string]int, len(terms))
	patterns := make([]string, 0, len(terms))
	for i, word := range terms {
		word = strings.ToLower(word)
		order[word] = i
		patterns = append(patterns, regexp.QuoteMeta(word))
	}
	sort.Slice(patterns, func(i, j int) bool { return len(patterns[i]) > len(patterns[j]) })
	re, err := regexp.Compile(strings.Join(patterns, "|"))
	if err != nil {
		return false
	}
	text = strings.ToLower(text)
	last, end, run := -1, 0, 0
	for _, pos := range re.FindAllStringIndex(text, -1) {
		if pos[1] < len(text) && isASCIIAlnum(text[pos[1]-1]) && isASCIIAlnum(text[pos[1]]) {
			continue
		}
		index := order[text[pos[0]:pos[1]]]
		gap := text[end:pos[0]]
		if index <= last || utf8.RuneCountInString(gap) > 3 || strings.IndexFunc(gap, func(r rune) bool { return !unicode.IsSpace(r) && !unicode.IsPunct(r) }) >= 0 {
			run = 0
		}
		run++
		if run >= 4 {
			return true
		}
		last, end = index, pos[1]
	}
	return false
}

func isASCIIAlnum(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') }

func withPolishWords(body []byte, terms []string) []byte {
	var result map[string]json.RawMessage
	if json.Unmarshal(body, &result) != nil || result == nil {
		return body
	}
	result["yapper_vocabulary"], _ = json.Marshal(terms)
	encoded, err := json.Marshal(result)
	if err != nil {
		return body
	}
	return encoded
}
