package proxy

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

type VocabularyLookup func(context.Context, uuid.UUID, string, int, bool) ([]string, error)

func (s *Service) SetVocabularyLookup(lookup VocabularyLookup) { s.vocabulary = lookup }

// lookupASRVocabulary loads cloud vocabulary terms when useCloud is true, then
// appends any caller-supplied extra terms, deduplicating case-insensitively
// while preserving first-seen order and casing.
func (s *Service) lookupASRVocabulary(ctx context.Context, uid uuid.UUID, hint string, extra []string, useCloud bool) ([]string, error) {
	var cloudTerms []string
	if useCloud {
		if s.vocabulary == nil {
			return nil, errors.New("vocabulary unavailable")
		}
		var err error
		cloudTerms, err = s.vocabulary(ctx, uid, hint, 64, false)
		if err != nil {
			return nil, err
		}
	}
	return mergeUniqueTerms(cloudTerms, extra), nil
}

func mergeUniqueTerms(groups ...[]string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, group := range groups {
		for _, raw := range group {
			term := strings.TrimSpace(raw)
			if term == "" {
				continue
			}
			key := strings.ToLower(term)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, term)
		}
	}
	return out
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
