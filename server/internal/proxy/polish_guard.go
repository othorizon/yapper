package proxy

import (
	"math"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/blurt/team-server/internal/proxy/prompts"
)

const (
	guardGrowRatio        = 1.25
	guardGrowSlack        = 8.0
	guardAddedRun         = 3
	guardStructShrinkFlat = 12.0
	guardStructShrinkFrac = 0.4
	guardStructItemUnits  = 4.0
	guardCloudScriptShift = 0.25
	guardLineSentinel     = "\n"
	echoMinUnits          = 2
	echoRatioThreshold    = 0.85
	translateMinUnits     = 8
)

var (
	reThinkBlock  = regexp.MustCompile(`(?s)<think>.*?(?:</think>|$)`)
	reFenceStart  = regexp.MustCompile(`^` + "```" + `[a-z]*\n?`)
	reFenceEnd    = regexp.MustCompile(`\n?` + "```" + `$`)
	reOutputLabel = regexp.MustCompile(`(?i)^(?:Output|Result|Dictation(?: \([^)\n]*\))?)\s*[:：]\s*`)
	reBold        = regexp.MustCompile(`\*\*(.+?)\*\*`)
	reHeadingLine = regexp.MustCompile(`^[ \t]*#{1,6}[ \t]+`)
	reManyBlanks  = regexp.MustCompile(`\n(?:[ \t]*\n){2,}`)
)

type polishGuardStats struct {
	Raw        int      `json:"raw"`
	Core       int      `json:"core"`
	Out        int      `json:"out"`
	Novel      int      `json:"novel"`
	NovelUnits []string `json:"novel_units"`
	VocabUnits []string `json:"vocab_units,omitempty"`
}

type polishGuardResult struct {
	Pass   bool             `json:"pass"`
	Reason string           `json:"reason,omitempty"`
	Stats  polishGuardStats `json:"stats"`
}

type unitSpan struct {
	unit  string
	start int // byte offset in original string
	end   int // byte offset in original string
}

func isGuardCJK(r rune) bool {
	return (r >= 0x3400 && r <= 0x4DBF) || (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0xF900 && r <= 0xFAFF)
}

func isASCIILower(b byte) bool { return b >= 'a' && b <= 'z' }
func isASCIILetter(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}
func isASCIIDigit(r rune) bool { return r >= '0' && r <= '9' }

// collapseSpelledLetters joins isolated single ASCII letters separated by single spaces:
// "c l i" -> "cli", matching polish.py's _SPELLED.
func collapseSpelledLetters(s string) string {
	n := len(s)
	var b strings.Builder
	b.Grow(n)
	i := 0
	for i < n {
		if isASCIILower(s[i]) && (i == 0 || !isASCIILower(s[i-1])) {
			j := i
			// Stop before the next word in a spelling such as "c l i tools".
			for j+2 < n && s[j+1] == ' ' && isASCIILower(s[j+2]) {
				if j+3 < n && isASCIILower(s[j+3]) {
					break
				}
				j += 2
			}
			if j > i {
				for k := i; k <= j; k += 2 {
					b.WriteByte(s[k])
				}
				i = j + 1
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// polishUnits extracts the mechanical units counted by the guard:
// each CJK character, each lower-case Latin word (with optional internal apostrophe), and each ASCII digit.
func polishUnits(text string) []string {
	if text == "" {
		return nil
	}
	t := collapseSpelledLetters(strings.ToLower(norm.NFKC.String(text)))
	var out []string
	i := 0
	for i < len(t) {
		r, sz := utf8.DecodeRuneInString(t[i:])
		if isGuardCJK(r) {
			out = append(out, string(r))
			i += sz
			continue
		}
		if r >= 'a' && r <= 'z' {
			start := i
			i += sz
			for i < len(t) {
				nr, nsz := utf8.DecodeRuneInString(t[i:])
				if nr >= 'a' && nr <= 'z' {
					i += nsz
					continue
				}
				if (nr == '\'' || nr == '’') && i+nsz < len(t) {
					after, asz := utf8.DecodeRuneInString(t[i+nsz:])
					if after >= 'a' && after <= 'z' {
						i += nsz + asz
						for i < len(t) {
							mr, msz := utf8.DecodeRuneInString(t[i:])
							if mr >= 'a' && mr <= 'z' {
								i += msz
							} else {
								break
							}
						}
					}
				}
				break
			}
			out = append(out, t[start:i])
			continue
		}
		if r >= '0' && r <= '9' {
			out = append(out, string(r))
			i += sz
			continue
		}
		i += sz
	}
	return out
}

// polishUnitSpans returns units alongside their byte offsets in the original text (for stripEcho).
func polishUnitSpans(text string) []unitSpan {
	if text == "" {
		return nil
	}
	isLatinOrFullwidth := func(r rune) bool {
		return (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') ||
			(r >= 'Ａ' && r <= 'Ｚ') || (r >= 'ａ' && r <= 'ｚ')
	}
	isDigitOrFullwidth := func(r rune) bool {
		return (r >= '0' && r <= '9') || (r >= '０' && r <= '９')
	}
	var out []unitSpan
	i := 0
	for i < len(text) {
		r, sz := utf8.DecodeRuneInString(text[i:])
		if isGuardCJK(r) {
			out = append(out, unitSpan{unit: string(r), start: i, end: i + sz})
			i += sz
			continue
		}
		if isLatinOrFullwidth(r) {
			start := i
			i += sz
			for i < len(text) {
				nr, nsz := utf8.DecodeRuneInString(text[i:])
				if isLatinOrFullwidth(nr) {
					i += nsz
					continue
				}
				if (nr == '\'' || nr == '’') && i+nsz < len(text) {
					after, asz := utf8.DecodeRuneInString(text[i+nsz:])
					if isASCIILetter(after) {
						i += nsz + asz
						for i < len(text) {
							mr, msz := utf8.DecodeRuneInString(text[i:])
							if isASCIILetter(mr) {
								i += msz
							} else {
								break
							}
						}
					}
				}
				break
			}
			u := strings.ToLower(norm.NFKC.String(text[start:i]))
			out = append(out, unitSpan{unit: u, start: start, end: i})
			continue
		}
		if isDigitOrFullwidth(r) {
			u := strings.ToLower(norm.NFKC.String(text[i : i+sz]))
			out = append(out, unitSpan{unit: u, start: i, end: i + sz})
			i += sz
			continue
		}
		i += sz
	}
	return out
}

// collapseRepeats collapses immediate stutters: 1..4-char CJK runs repeated consecutively
// (with optional spaces between) and repeated ASCII words, matching polish.py's collapse_repeats().
func collapseRepeats(text string) string {
	if text == "" {
		return ""
	}
	t := strings.ToLower(norm.NFKC.String(text))
	// 1. Collapse repeated CJK runs (length 1..4) with optional whitespace between repeats.
	rs := []rune(t)
	var outRunes []rune
	i := 0
	for i < len(rs) {
		matched := false
		if isGuardCJK(rs[i]) {
			// Match python regex `([CJK]{1,4})(?:\s*\1)+` (greedy 1..4, leftmost-first).
			for l := 4; l >= 1; l-- {
				if i+l > len(rs) {
					continue
				}
				allCJK := true
				for k := 0; k < l; k++ {
					if !isGuardCJK(rs[i+k]) {
						allCJK = false
						break
					}
				}
				if !allCJK {
					continue
				}
				pos := i + l
				reps := 0
				for {
					ws := pos
					for ws < len(rs) && unicode.IsSpace(rs[ws]) {
						ws++
					}
					if ws+l > len(rs) {
						break
					}
					same := true
					for k := 0; k < l; k++ {
						if rs[ws+k] != rs[i+k] {
							same = false
							break
						}
					}
					if !same {
						break
					}
					reps++
					pos = ws + l
				}
				if reps > 0 {
					outRunes = append(outRunes, rs[i:i+l]...)
					i = pos
					matched = true
					break
				}
			}
		}
		if !matched {
			outRunes = append(outRunes, rs[i])
			i++
		}
	}

	// 2. Collapse consecutive repeated ASCII words (`\b([a-z]+)(?:\s+\1\b)+`).
	s := string(outRunes)
	var b strings.Builder
	b.Grow(len(s))
	idx := 0
	for idx < len(s) {
		if isASCIILower(s[idx]) && (idx == 0 || !isWordASCII(s[idx-1])) {
			end := idx
			for end < len(s) && isASCIILower(s[end]) {
				end++
			}
			if end == len(s) || !isWordASCII(s[end]) {
				word := s[idx:end]
				pos := end
				for {
					ws := pos
					for ws < len(s) && isWhitespaceByte(s[ws]) {
						ws++
					}
					if ws == pos || ws+len(word) > len(s) {
						break
					}
					if s[ws:ws+len(word)] == word && (ws+len(word) == len(s) || !isWordASCII(s[ws+len(word)])) {
						pos = ws + len(word)
					} else {
						break
					}
				}
				b.WriteString(word)
				idx = pos
				continue
			}
		}
		b.WriteByte(s[idx])
		idx++
	}
	return b.String()
}

func isWordASCII(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func isWhitespaceByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f' || b == '\v'
}

// listMarkerBytes returns the byte length of a list marker prefix at the start of line (or 0 if none).
// Matches polish.py's _LIST_MARK: `^[ \t]*(?:[0-9]{1,2}(?:[.)）](?![0-9])|、)|[-•*](?=[ \t]))[ \t]*`.
func listMarkerBytes(line string) int {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	if i >= len(line) {
		return 0
	}
	// Numbered marker: 1-2 digits followed by '.', ')', '）' (not followed by digit) or '、'.
	if line[i] >= '0' && line[i] <= '9' {
		dEnd := i + 1
		if dEnd < len(line) && line[dEnd] >= '0' && line[dEnd] <= '9' {
			dEnd++
		}
		if dEnd < len(line) {
			r, sz := utf8.DecodeRuneInString(line[dEnd:])
			switch r {
			case '.', ')', '）':
				nextPos := dEnd + sz
				if nextPos < len(line) && line[nextPos] >= '0' && line[nextPos] <= '9' {
					return 0
				}
				k := nextPos
				for k < len(line) && (line[k] == ' ' || line[k] == '\t') {
					k++
				}
				return k
			case '、':
				k := dEnd + sz
				for k < len(line) && (line[k] == ' ' || line[k] == '\t') {
					k++
				}
				return k
			}
		}
		return 0
	}
	// Bullet marker: '-', '•', '*' followed by space or tab.
	r, sz := utf8.DecodeRuneInString(line[i:])
	if r == '-' || r == '•' || r == '*' {
		nextPos := i + sz
		if nextPos < len(line) && (line[nextPos] == ' ' || line[nextPos] == '\t') {
			k := nextPos
			for k < len(line) && (line[k] == ' ' || line[k] == '\t') {
				k++
			}
			return k
		}
	}
	return 0
}

func isListLine(line string) bool {
	n := listMarkerBytes(line)
	if n == 0 || n >= len(line) {
		return false
	}
	r, _ := utf8.DecodeRuneInString(line[n:])
	return !unicode.IsSpace(r)
}

func countListLines(text string) int {
	if text == "" {
		return 0
	}
	n := 0
	for _, ln := range strings.Split(text, "\n") {
		if isListLine(ln) {
			n++
		}
	}
	return n
}

func withoutListMarks(text string) string {
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	for i, ln := range lines {
		if m := listMarkerBytes(ln); m > 0 {
			lines[i] = ln[m:]
		}
	}
	return strings.Join(lines, "\n")
}

// stripSpacesBetweenCJK removes ASCII spaces strictly between two CJK characters.
func stripSpacesBetweenCJK(s string) string {
	if !strings.ContainsRune(s, ' ') {
		return s
	}
	rs := []rune(s)
	var out []rune
	out = make([]rune, 0, len(rs))
	for i := 0; i < len(rs); {
		if rs[i] == ' ' && len(out) > 0 && isGuardCJK(out[len(out)-1]) {
			j := i
			for j < len(rs) && rs[j] == ' ' {
				j++
			}
			if j < len(rs) && isGuardCJK(rs[j]) {
				i = j
				continue
			}
		}
		out = append(out, rs[i])
		i++
	}
	return string(out)
}

// Preserve thought tags and leading labels when the speaker dictated them.
func cleanOutput(text string, raw ...string) string {
	if len(raw) == 0 || !strings.Contains(raw[0], "<think>") {
		text = reThinkBlock.ReplaceAllString(text, "")
	}
	t := reFenceStart.ReplaceAllString(strings.TrimSpace(text), "")
	t = strings.TrimSpace(reFenceEnd.ReplaceAllString(t, ""))
	if len(raw) == 0 || !reOutputLabel.MatchString(strings.TrimSpace(raw[0])) {
		t = strings.TrimSpace(reOutputLabel.ReplaceAllString(t, ""))
	}
	quotePairs := [][2]string{
		{`"`, `"`},
		{"“", "”"},
		{"「", "」"},
		{"'", "'"},
	}
	for _, qp := range quotePairs {
		a, b := qp[0], qp[1]
		if utf8.RuneCountInString(t) > 2 && strings.HasPrefix(t, a) && strings.HasSuffix(t, b) {
			if (a == b && strings.Count(t, a) == 2) || (a != b && strings.Count(t, a) == 1 && strings.Count(t, b) == 1) {
				t = strings.TrimSpace(t[len(a) : len(t)-len(b)])
			}
		}
	}
	return stripSpacesBetweenCJK(t)
}

// cleanStructured applies cleanOutput, strips Markdown bold/headings, preserves single blank lines
// between paragraphs, and tightens stray blank lines inside list blocks (matching polish.py clean_structured).
func cleanStructured(text string, raw ...string) string {
	t := strings.ReplaceAll(strings.ReplaceAll(cleanOutput(text, raw...), "\r\n", "\n"), "\r", "\n")
	t = reBold.ReplaceAllString(t, "$1")
	lines := strings.Split(t, "\n")
	for i, ln := range lines {
		ln = reHeadingLine.ReplaceAllString(ln, "")
		lines[i] = strings.TrimRight(ln, " \t")
	}
	t = strings.TrimSpace(strings.Join(lines, "\n"))
	t = reManyBlanks.ReplaceAllString(t, "\n\n")

	rawLines := strings.Split(t, "\n")
	outLines := make([]string, 0, len(rawLines))
	for i, ln := range rawLines {
		if ln == "" && len(outLines) > 0 {
			prev := outLines[len(outLines)-1]
			nxt := ""
			if i+1 < len(rawLines) {
				nxt = rawLines[i+1]
			}
			// Drop blank line between a colon intro and list item 1, or between consecutive list items.
			if isListLine(nxt) && (strings.HasSuffix(prev, ":") || strings.HasSuffix(prev, "：") || isListLine(prev)) {
				continue
			}
		}
		outLines = append(outLines, ln)
	}
	return strings.TrimSpace(strings.Join(outLines, "\n"))
}

// allowedUnits builds the set of units permitted in the output from cloud vocabulary terms and context.
func allowedUnits(terms []string, ctx *prompts.PolishContext) map[string]struct{} {
	var parts []string
	parts = append(parts, terms...)
	if ctx != nil {
		for _, s := range []string{ctx.Before, ctx.Dictated, ctx.Selection, ctx.After, ctx.Title, ctx.App} {
			if strings.TrimSpace(s) != "" {
				parts = append(parts, s)
			}
		}
	}
	if len(parts) == 0 {
		return nil
	}
	us := polishUnits(strings.Join(parts, " "))
	set := make(map[string]struct{}, len(us))
	for _, u := range us {
		set[u] = struct{}{}
	}
	return set
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func addedRun(outU, rawU []string, allowed map[string]struct{}) int {
	if len(outU) <= 1 {
		return 0
	}
	type pair struct{ a, b string }
	pairs := make(map[pair]struct{}, max(0, len(rawU)-1))
	for i := 0; i+1 < len(rawU); i++ {
		pairs[pair{rawU[i], rawU[i+1]}] = struct{}{}
	}
	run := func(seq []string) int {
		n := 0
		for i := 0; i+1 < len(seq); i++ {
			a, b := seq[i], seq[i+1]
			if _, ok := pairs[pair{a, b}]; ok {
				break
			}
			if _, ok := pairs[pair{b, a}]; ok {
				break
			}
			if _, ok := allowed[a]; ok {
				break
			}
			if isAllASCIIDigits(a) || a == guardLineSentinel || b == guardLineSentinel {
				break
			}
			n++
		}
		return n
	}
	rev := make([]string, len(outU))
	for i := range outU {
		rev[i] = outU[len(outU)-1-i]
	}
	a, b := run(outU), run(rev)
	if a > b {
		return a
	}
	return b
}

func cjkUnitShare(us []string) float64 {
	if len(us) == 0 {
		return 0
	}
	cjk := 0
	for _, u := range us {
		r, _ := utf8.DecodeRuneInString(u)
		if isGuardCJK(r) {
			cjk++
		}
	}
	return float64(cjk) / float64(len(us))
}

// Count repeated phrases across punctuation only for the loss estimate.
// A bounded search for the shortest period keeps the scan linear.
func foldedUnitCount(us []string) int {
	count := 0
	for i := 0; i < len(us); {
		width, end := 1, i+1
		numeric := true
		for n := 1; n <= 8 && i+2*n <= len(us); n++ {
			numeric = numeric && isAllASCIIDigits(us[i+n-1])
			if numeric {
				continue
			}
			j := repeatEnd(us, i, n)
			if j-i >= max(4, 2*n) {
				width, end = n, j
				break
			}
		}
		count += width
		i = end
	}
	return count
}

// cloudGuard mirrors polish.guard(..., cloud=True) for light and structured modes.
func cloudGuard(raw, out string, allowed map[string]struct{}, structured bool) polishGuardResult {
	outForUnits := out
	if structured {
		outForUnits = withoutListMarks(out)
	}
	core := collapseRepeats(raw)
	rawU := polishUnits(raw)
	outU := polishUnits(outForUnits)
	coreU := polishUnits(core)

	rawSet := make(map[string]struct{}, len(rawU))
	for _, u := range rawU {
		rawSet[u] = struct{}{}
	}
	novel := make([]string, 0)
	vocabSeen := make(map[string]struct{})
	var vocabUnits []string
	for _, u := range outU {
		if _, inRaw := rawSet[u]; inRaw {
			continue
		}
		if _, inAllowed := allowed[u]; inAllowed {
			if _, dup := vocabSeen[u]; !dup && len(vocabUnits) < 12 {
				vocabSeen[u] = struct{}{}
				vocabUnits = append(vocabUnits, u)
			}
			continue
		}
		if !isAllASCIIDigits(u) {
			novel = append(novel, u)
		}
	}
	novelSample := novel
	if len(novelSample) > 12 {
		novelSample = novelSample[:12]
	}
	stats := polishGuardStats{
		Raw:        len(rawU),
		Core:       min(len(coreU), foldedUnitCount(rawU)),
		Out:        len(outU),
		Novel:      len(novel),
		NovelUnits: novelSample,
		VocabUnits: vocabUnits,
	}
	verdict := func(reason string) polishGuardResult {
		return polishGuardResult{Pass: reason == "", Reason: reason, Stats: stats}
	}

	if len(rawU) > 0 && len(outU) == 0 {
		return verdict("empty")
	}
	if strings.ContainsAny(raw, "?？") && !strings.ContainsAny(out, "?？") && stats.Novel >= 2 && 10*stats.Novel >= 3*stats.Out {
		return verdict("answer")
	}
	if len(coreU) > 0 && len(outU) > 0 && math.Abs(cjkUnitShare(coreU)-cjkUnitShare(outU)) > guardCloudScriptShift {
		return verdict("script_swap")
	}
	numbered := 0.0
	if structured {
		numbered = guardStructItemUnits * float64(countListLines(out))
	}
	maxDrop := math.Max(guardStructShrinkFlat, guardStructShrinkFrac*float64(stats.Core)) + numbered
	if float64(stats.Core-stats.Out) > maxDrop {
		return verdict("shrunk")
	}
	if float64(len(outU)) > float64(len(rawU))*guardGrowRatio+guardGrowSlack {
		return verdict("grew")
	}

	lined := outU
	if structured {
		lines := strings.Split(outForUnits, "\n")
		lined = make([]string, 0, len(outU)+len(lines))
		for idx, ln := range lines {
			lined = append(lined, polishUnits(ln)...)
			if idx+1 < len(lines) {
				lined = append(lined, guardLineSentinel)
			}
		}
	}
	if addedRun(lined, rawU, allowed) >= guardAddedRun {
		return verdict("chatty")
	}
	if !structured && countListLines(out) > countListLines(raw) {
		return verdict("listed")
	}
	return verdict("")
}

// sequenceRatio computes difflib.SequenceMatcher(None, a, b, autojunk=False).ratio() over string slices.
func sequenceRatio(a, b []string) float64 {
	total := len(a) + len(b)
	if total == 0 {
		return 1.0
	}
	matches := countSeqMatches(a, b)
	return 2.0 * float64(matches) / float64(total)
}

func countSeqMatches(a, b []string) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	bestI, bestJ, bestSize := 0, 0, 0
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for i := 0; i < len(a); i++ {
		for j := 0; j < len(b); j++ {
			if a[i] == b[j] {
				cur[j+1] = prev[j] + 1
				if cur[j+1] > bestSize {
					bestSize = cur[j+1]
					bestI = i + 1 - bestSize
					bestJ = j + 1 - bestSize
				}
			} else {
				cur[j+1] = 0
			}
		}
		prev, cur = cur, prev
	}
	if bestSize == 0 {
		return 0
	}
	return bestSize + countSeqMatches(a[:bestI], b[:bestJ]) + countSeqMatches(a[bestI+bestSize:], b[bestJ+bestSize:])
}

// stripEcho removes a repetition of the text before the cursor that Light placed in front of new words.
func stripEcho(out, before, raw string) (string, int) {
	if out == "" || before == "" {
		return out, 0
	}
	o := polishUnitSpans(out)
	cSpans := polishUnitSpans(before)
	if len(cSpans) > 200 {
		cSpans = cSpans[len(cSpans)-200:]
	}
	c := make([]string, len(cSpans))
	for i, s := range cSpans {
		c[i] = s.unit
	}
	r := polishUnits(raw)
	ov := make([]string, len(o))
	for i, s := range o {
		ov[i] = s.unit
	}
	if len(o) < echoMinUnits || len(c) < echoMinUnits {
		return out, 0
	}
	maxK := len(o)
	if len(c)+2 < maxK {
		maxK = len(c) + 2
	}
	for k := maxK; k >= echoMinUnits; k-- {
		head := ov[:k]
		hit := false
		if k <= 4 {
			if k <= len(c) && equalSlices(c[len(c)-k:], head) {
				hit = true
			}
		} else if head[len(head)-1] != c[len(c)-1] {
			continue
		} else {
			lo := max(1, k-2)
			hi := min(len(c), k+2)
			for n := lo; n <= hi; n++ {
				if sequenceRatio(head, c[len(c)-n:]) >= echoRatioThreshold {
					hit = true
					break
				}
			}
		}
		if !hit {
			continue
		}
		rHead := r
		if k < len(rHead) {
			rHead = rHead[:k]
		}
		if sequenceRatio(head, rHead) >= 0.6 {
			return out, 0
		}
		trimmed := strings.TrimLeft(out[o[k-1].end:], " ，。、；：！？,.;:!?\n")
		return trimmed, k
	}
	return out, 0
}

func equalSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func containsGuardCJK(s string) bool {
	for _, r := range s {
		if isGuardCJK(r) {
			return true
		}
	}
	return false
}

// translateGuard mirrors polish.translate_guard: returns "" when valid, or a refusal code
// ("empty" | "untranslated" | "short" | "grew" | "term").
func translateGuard(src, out, target string, terms []string) string {
	su := polishUnits(src)
	ou := polishUnits(out)
	if len(ou) == 0 {
		return "empty"
	}
	if strings.Join(strings.Fields(out), " ") == strings.Join(strings.Fields(src), " ") {
		return ""
	}
	if _, _, isAuto := prompts.AutoPair(target); isAuto {
		target = "auto"
	}
	if strings.HasSuffix(target, "|keep") {
		return translateGuard(src, out, strings.TrimSuffix(target, "|keep"), terms)
	}
	if into, also, hasPipe := strings.Cut(target, "|"); hasPipe {
		first := translateGuard(src, out, into, terms)
		if first == "" || first == "term" || first == "empty" {
			return first
		}
		wasX := true
		switch into {
		case "en":
			wasX = cjkUnitShare(su) < 0.2
		case "zh", "zh-Hant":
			wasX = cjkUnitShare(su) >= 0.3
		}
		if wasX {
			return translateGuard(src, out, also, terms)
		}
		return first
	}
	var lo, hi float64
	hasRatio := false
	switch target {
	case "en":
		lo, hi, hasRatio = 0.3, 1.6, true
	case "zh":
		lo, hi, hasRatio = 0.7, 3.0, true
	}
	if hasRatio {
		if target == "en" && cjkUnitShare(ou) > 0.2 {
			return "untranslated"
		}
		if target == "zh" && cjkUnitShare(ou) < 0.3 && cjkUnitShare(su) < 0.3 {
			return "untranslated"
		}
		r := float64(len(ou)) / float64(max(1, len(su)))
		if len(su) >= translateMinUnits && r < lo {
			return "short"
		}
		if len(su) >= translateMinUnits && r > hi {
			return "grew"
		}
	}
	lowOut := strings.ToLower(out)
	lowSrc := strings.ToLower(src)
	for _, t := range terms {
		if t == "" || containsGuardCJK(t) {
			continue
		}
		lt := strings.ToLower(t)
		if strings.Contains(lowSrc, lt) && !strings.Contains(lowOut, lt) {
			return "term"
		}
	}
	return ""
}
