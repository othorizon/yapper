package vocab

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxSoundsLike caps the number of phonetic/misheard hints stored per term.
const MaxSoundsLike = 8

// CorrectionPair represents a mined (term, misheard sounds_like) pair.
type CorrectionPair struct {
	Term       string
	SoundsLike string
}

var englishStopwords = map[string]struct{}{
	"the": {}, "and": {}, "for": {}, "that": {}, "this": {}, "with": {}, "from": {}, "have": {}, "will": {},
	"just": {}, "like": {}, "what": {}, "when": {}, "where": {}, "which": {}, "there": {}, "their": {},
	"about": {}, "would": {}, "could": {}, "should": {}, "then": {}, "than": {}, "into": {}, "your": {},
	"they": {}, "them": {}, "been": {}, "being": {}, "were": {}, "does": {}, "done": {}, "make": {},
	"need": {}, "want": {}, "good": {}, "very": {}, "also": {}, "more": {}, "some": {}, "only": {},
	"really": {}, "please": {}, "thanks": {}, "thank": {}, "hello": {}, "okay": {}, "yeah": {}, "sure": {},
	"today": {}, "tomorrow": {}, "yesterday": {}, "think": {}, "know": {}, "right": {}, "still": {},
}

var chineseStopwords = map[string]struct{}{
	"我们": {}, "你们": {}, "他们": {}, "这个": {}, "那个": {}, "什么": {}, "怎么": {}, "可以": {}, "需要": {},
	"一下": {}, "一个": {}, "问题": {}, "已经": {}, "现在": {}, "然后": {}, "因为": {}, "所以": {}, "但是": {},
	"如果": {}, "就是": {}, "没有": {}, "不是": {}, "觉得": {}, "应该": {}, "可能": {}, "比较": {}, "还是": {},
	"或者": {}, "以及": {}, "今天": {}, "明天": {}, "昨天": {}, "大家": {}, "自己": {}, "目前": {}, "继续": {},
	"确认": {}, "修改": {}, "完成": {}, "处理": {}, "功能": {}, "数据": {}, "系统": {}, "测试": {}, "内容": {},
}

const forbiddenPunct = ".,?!;:\"'()[]{}<>，。？！；：“”‘’（）【】《》、\n\r\t"

// NormalizeTermKey produces a stable lowercase key without separators for conflict-free deduplication.
func NormalizeTermKey(term string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(term)) {
		if unicode.IsSpace(r) || r == '-' || r == '_' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// ValidateTerm enforces quality and anti-pollution constraints for auto-mined terms.
func ValidateTerm(term string) bool {
	s := strings.TrimSpace(term)
	rc := utf8.RuneCountInString(s)
	if rc < 2 || rc > 30 {
		return false
	}
	if strings.ContainsAny(s, forbiddenPunct) {
		return false
	}
	// Reject pure numbers/symbols.
	hasLetterOrCJK := false
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.Is(unicode.Han, r) {
			hasLetterOrCJK = true
			break
		}
	}
	if !hasLetterOrCJK {
		return false
	}
	fields := strings.Fields(s)
	if len(fields) > 3 {
		return false
	}
	lower := strings.ToLower(s)
	if _, stop := englishStopwords[lower]; stop {
		return false
	}
	if _, stop := chineseStopwords[s]; stop {
		return false
	}
	return true
}

// MergeSoundsLike builds a case-insensitive deduplicated union of phonetic hints capped at capMax.
func MergeSoundsLike(a, b []string, capMax int) []string {
	if capMax <= 0 {
		capMax = MaxSoundsLike
	}
	seen := make(map[string]struct{}, len(a)+len(b))
	out := make([]string, 0, minInt(capMax, len(a)+len(b)))
	appendFrom := func(list []string) {
		for _, raw := range list {
			s := strings.TrimSpace(raw)
			if s == "" || strings.ContainsAny(s, forbiddenPunct) {
				continue
			}
			k := strings.ToLower(s)
			if _, ok := seen[k]; ok {
				continue
			}
			seen[k] = struct{}{}
			out = append(out, s)
			if len(out) >= capMax {
				return
			}
		}
	}
	appendFrom(a)
	if len(out) < capMax {
		appendFrom(b)
	}
	return out
}

// ExtractCorrections finds likely misheard -> corrected term pairs between raw ASR text and user-corrected text.
func ExtractCorrections(rawText, correctedText string) []CorrectionPair {
	rawTokens := tokenizeText(rawText)
	corTokens := tokenizeText(correctedText)
	if len(rawTokens) == 0 || len(corTokens) == 0 {
		return nil
	}
	if len(rawTokens) > 120 || len(corTokens) > 120 {
		return nil
	}

	// Trim common prefix and suffix tokens to isolate the edited span.
	prefix := 0
	for prefix < len(rawTokens) && prefix < len(corTokens) && strings.EqualFold(rawTokens[prefix], corTokens[prefix]) {
		prefix++
	}
	rawEnd := len(rawTokens)
	corEnd := len(corTokens)
	for rawEnd > prefix && corEnd > prefix && strings.EqualFold(rawTokens[rawEnd-1], corTokens[corEnd-1]) {
		rawEnd--
		corEnd--
	}

	rawDiff := rawTokens[prefix:rawEnd]
	corDiff := corTokens[prefix:corEnd]
	if len(rawDiff) == 0 || len(corDiff) == 0 || len(rawDiff) > 3 || len(corDiff) > 3 {
		return nil
	}

	misheard := strings.TrimSpace(strings.Join(rawDiff, " "))
	term := strings.TrimSpace(strings.Join(corDiff, " "))
	if strings.EqualFold(misheard, term) {
		return nil
	}
	if !ValidateTerm(term) {
		return nil
	}
	if !looksPhoneticallyRelated(misheard, term) {
		return nil
	}
	return []CorrectionPair{{Term: term, SoundsLike: misheard}}
}

func tokenizeText(s string) []string {
	var out []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range s {
		switch {
		case unicode.IsSpace(r) || strings.ContainsRune(forbiddenPunct, r):
			flush()
		case unicode.Is(unicode.Han, r):
			// Keep contiguous Han sequences together, separating from Latin.
			if cur.Len() > 0 {
				first, _ := utf8.DecodeRuneInString(cur.String())
				if !unicode.Is(unicode.Han, first) {
					flush()
				}
			}
			cur.WriteRune(r)
		default:
			if cur.Len() > 0 {
				first, _ := utf8.DecodeRuneInString(cur.String())
				if unicode.Is(unicode.Han, first) {
					flush()
				}
			}
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}

func looksPhoneticallyRelated(a, b string) bool {
	na := NormalizeTermKey(a)
	nb := NormalizeTermKey(b)
	if na == "" || nb == "" || na == nb {
		return false
	}
	// If both contain CJK, require similar rune lengths (2..6 chars).
	if containsHan(na) && containsHan(nb) {
		la := utf8.RuneCountInString(na)
		lb := utf8.RuneCountInString(nb)
		diff := la - lb
		if diff < 0 {
			diff = -diff
		}
		return diff <= 1 && lb >= 2 && lb <= 8
	}
	// If Latin/ASCII, check edit distance ratio or consonant skeleton similarity.
	if !containsHan(na) && !containsHan(nb) {
		dist := levenshtein(na, nb)
		maxLen := maxInt(len(na), len(nb))
		if maxLen == 0 {
			return false
		}
		if float64(dist)/float64(maxLen) <= 0.55 {
			return true
		}
		ca := consonantSkeleton(na)
		cb := consonantSkeleton(nb)
		if len(ca) >= 2 && len(cb) >= 2 && levenshtein(ca, cb) <= 2 {
			return true
		}
		return false
	}
	// Cross-script (e.g. Chinese transliteration corrected to English term or vice-versa)
	return utf8.RuneCountInString(na) <= 10 && utf8.RuneCountInString(nb) <= 16
}

func containsHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func consonantSkeleton(s string) string {
	var b strings.Builder
	var prev rune
	for _, r := range strings.ToLower(s) {
		if r < 'a' || r > 'z' {
			continue
		}
		switch r {
		case 'a', 'e', 'i', 'o', 'u', 'h', 'w', 'y':
			continue
		}
		if r != prev {
			b.WriteRune(r)
			prev = r
		}
	}
	return b.String()
}

func levenshtein(a, b string) int {
	ra := []rune(a)
	rb := []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	if len(rb) == 0 {
		return len(ra)
	}
	prev := make([]int, len(rb)+1)
	curr := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		curr[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			curr[j] = minInt(prev[j]+1, minInt(curr[j-1]+1, prev[j-1]+cost))
		}
		prev, curr = curr, prev
	}
	return prev[len(rb)]
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
