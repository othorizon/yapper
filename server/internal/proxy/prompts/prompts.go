package prompts

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
)

// PromptVersion identifies the server-managed dictation prompt bundle.
// Recorded in responses and voice_assets metadata for observability.
const (
	PromptVersion              = "2026-12-15.1"
	PromptVersionStructureHigh = "2026-12-15.2-high"
)

// PromptVersionFor returns the prompt bundle version used for a polish mode and structure level.
func PromptVersionFor(mode, structureLevel string) string {
	if (mode == "structure" || mode == "structure_light") && strings.EqualFold(strings.TrimSpace(structureLevel), "high") {
		return PromptVersionStructureHigh
	}
	return PromptVersion
}

//go:embed light.txt
var rawLightSystem string

//go:embed light_examples.json
var rawLightExamples []byte

//go:embed structure.txt
var rawStructureSystem string

//go:embed structure_high.txt
var rawStructureHighSystem string

//go:embed structure_examples.json
var rawStructureExamples []byte

//go:embed structure_light.txt
var rawStructureLightSystem string

//go:embed structure_light_high.txt
var rawStructureLightHighSystem string

//go:embed structure_light_examples.json
var rawStructureLightExamples []byte

//go:embed second_note.txt
var rawSecondNote string

// ChatMessage matches the OpenAI-compatible chat completion message shape.
type ChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Example is one few-shot user/assistant pair.
type Example struct {
	User      string `json:"user"`
	Assistant string `json:"assistant"`
}

// PolishContext carries optional client dictation context for prompt assembly.
type PolishContext struct {
	App       string   `json:"app,omitempty"`
	Recent    []string `json:"recent,omitempty"`
	Before    string   `json:"before,omitempty"`
	After     string   `json:"after,omitempty"`
	Selection string   `json:"selection,omitempty"`
	Dictated  string   `json:"dictated,omitempty"`
	Second    string   `json:"second,omitempty"`
	Title     string   `json:"title,omitempty"`
}

const (
	recentMaxChars   = 300
	recentMaxItems   = 3
	nearMaxChars     = 300
	dictatedMaxChars = 200
	secondMaxChars   = 4000
	appMaxChars      = 40
)

var (
	lightSystem              string
	lightExamples            []Example
	structureSystem          string
	structureHighSystem      string
	structureExamples        []Example
	structureLightSystem     string
	structureLightHighSystem string
	structureLightExample    []Example
	secondNote               string
)

func init() {
	lightSystem = strings.TrimSpace(rawLightSystem)
	structureSystem = strings.TrimSpace(rawStructureSystem)
	structureHighSystem = strings.TrimSpace(rawStructureHighSystem)
	structureLightSystem = strings.TrimSpace(rawStructureLightSystem)
	structureLightHighSystem = strings.TrimSpace(rawStructureLightHighSystem)
	secondNote = strings.TrimSpace(rawSecondNote)

	mustUnmarshal(rawLightExamples, &lightExamples, "light_examples.json")
	mustUnmarshal(rawStructureExamples, &structureExamples, "structure_examples.json")
	mustUnmarshal(rawStructureLightExamples, &structureLightExample, "structure_light_examples.json")
}

func mustUnmarshal(data []byte, dst any, name string) {
	if err := json.Unmarshal(data, dst); err != nil {
		panic(fmt.Sprintf("prompts: failed to parse embedded %s: %v", name, err))
	}
}

func collapseWS(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func headRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	rs := []rune(s)
	if len(rs) <= max {
		return s
	}
	return string(rs[:max])
}

func tailRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	rs := []rune(s)
	if len(rs) <= max {
		return s
	}
	return string(rs[len(rs)-max:])
}

// SecondOf returns the normalized second-recognizer transcript (or empty).
func SecondOf(ctx *PolishContext) string {
	if ctx == nil {
		return ""
	}
	return headRunes(collapseWS(ctx.Second), secondMaxChars)
}

// UserMessage builds the structured user turn for light and structure_light modes.
func UserMessage(text string, terms []string, ctx *PolishContext, variant string) string {
	var lines []string
	if len(terms) > 0 {
		lines = append(lines, "Words: "+strings.Join(terms, ", "))
	}
	app := ""
	if ctx != nil {
		app = headRunes(collapseWS(ctx.App), appMaxChars)
	}
	if app != "" || variant != "" {
		note := ""
		switch variant {
		case "chat":
			note = " (a chat message: keep its tone)"
		case "terminal":
			note = " (a terminal: a shell command stays a command, in lower case with no full stop)"
		}
		label := app
		if label == "" {
			label = "—"
		}
		lines = append(lines, "App: "+label+note)
	}
	if ctx != nil && len(ctx.Recent) > 0 {
		var recent []string
		start := 0
		if len(ctx.Recent) > recentMaxItems {
			start = len(ctx.Recent) - recentMaxItems
		}
		for _, r := range ctx.Recent[start:] {
			c := headRunes(collapseWS(r), recentMaxChars)
			if c != "" {
				recent = append(recent, c)
			}
		}
		if len(recent) > 0 {
			lines = append(lines, "Recent dictations:")
			for _, r := range recent {
				lines = append(lines, "- "+r)
			}
		}
	}
	if ctx != nil && (ctx.Before != "" || ctx.After != "" || ctx.Selection != "") {
		before := tailRunes(collapseWS(ctx.Before), nearMaxChars)
		after := headRunes(collapseWS(ctx.After), nearMaxChars)
		prefix := ""
		if strings.TrimSpace(ctx.Dictated) == "" {
			prefix = before
		}
		near := strings.TrimSpace(prefix + " ▮ " + after)
		if near != "" && near != "▮" {
			lines = append(lines, "Near the cursor: "+near)
		}
	}
	if second := SecondOf(ctx); second != "" {
		lines = append(lines, "Also heard: "+second)
	}
	lines = append(lines, "Dictation: "+text)
	return strings.Join(lines, "\n")
}

// LightMessages builds the chat messages for cloud Light polish.
func LightMessages(text string, terms []string, ctx *PolishContext, variant string) []ChatMessage {
	sys := lightSystem
	if SecondOf(ctx) != "" {
		sys += "\n\n" + secondNote
	}
	msgs := make([]ChatMessage, 0, 2+len(lightExamples)*2+2)
	msgs = append(msgs, ChatMessage{Role: "system", Content: sys})
	for _, ex := range lightExamples {
		msgs = append(msgs,
			ChatMessage{Role: "user", Content: ex.User},
			ChatMessage{Role: "assistant", Content: ex.Assistant},
		)
	}
	if ctx != nil {
		if so := tailRunes(collapseWS(ctx.Dictated), dictatedMaxChars); so != "" {
			msgs = append(msgs,
				ChatMessage{Role: "user", Content: "Dictation: " + so},
				ChatMessage{Role: "assistant", Content: so},
			)
		}
	}
	msgs = append(msgs, ChatMessage{Role: "user", Content: UserMessage(text, terms, ctx, variant)})
	return msgs
}

// StructureMessages builds the chat messages for two-pass Structured formatting (standard tier).
func StructureMessages(text string) []ChatMessage {
	return StructureMessagesWithLevel(text, "standard")
}

// StructureMessagesWithLevel builds the chat messages for two-pass Structured formatting at the given tier.
func StructureMessagesWithLevel(text, level string) []ChatMessage {
	sys := structureSystem
	if strings.EqualFold(strings.TrimSpace(level), "high") {
		sys = structureHighSystem
	}
	msgs := make([]ChatMessage, 0, 2+len(structureExamples)*2)
	msgs = append(msgs, ChatMessage{Role: "system", Content: sys})
	for _, ex := range structureExamples {
		msgs = append(msgs,
			ChatMessage{Role: "user", Content: ex.User},
			ChatMessage{Role: "assistant", Content: ex.Assistant},
		)
	}
	msgs = append(msgs, ChatMessage{Role: "user", Content: "Dictation: " + text})
	return msgs
}

// StructureLightMessages builds the chat messages for single-call Structured polish (standard tier).
func StructureLightMessages(text string, terms []string, ctx *PolishContext, variant string) []ChatMessage {
	return StructureLightMessagesWithLevel(text, terms, ctx, variant, "standard")
}

// StructureLightMessagesWithLevel builds the chat messages for single-call Structured polish at the given tier.
func StructureLightMessagesWithLevel(text string, terms []string, ctx *PolishContext, variant, level string) []ChatMessage {
	sys := structureLightSystem
	if strings.EqualFold(strings.TrimSpace(level), "high") {
		sys = structureLightHighSystem
	}
	if SecondOf(ctx) != "" {
		sys += "\n\n" + secondNote
	}
	msgs := make([]ChatMessage, 0, 2+len(structureLightExample)*2)
	msgs = append(msgs, ChatMessage{Role: "system", Content: sys})
	for _, ex := range structureLightExample {
		msgs = append(msgs,
			ChatMessage{Role: "user", Content: ex.User},
			ChatMessage{Role: "assistant", Content: ex.Assistant},
		)
	}
	msgs = append(msgs, ChatMessage{Role: "user", Content: UserMessage(text, terms, ctx, variant)})
	return msgs
}

var translateTargets = map[string]string{
	"en":      "English",
	"zh":      "Simplified Chinese",
	"zh-Hant": "Traditional Chinese",
	"ja":      "Japanese",
	"ko":      "Korean",
	"fr":      "French",
	"de":      "German",
	"es":      "Spanish",
	"pt":      "Portuguese",
	"it":      "Italian",
	"ru":      "Russian",
}

var translateEndonyms = map[string]string{
	"zh":      "简体中文",
	"zh-Hant": "繁體中文",
	"ja":      "日本語",
	"ko":      "한국어",
	"fr":      "français",
	"de":      "Deutsch",
	"es":      "español",
	"pt":      "português",
	"it":      "italiano",
	"ru":      "русский",
}

func targetName(code string) string {
	if name, ok := translateTargets[code]; ok {
		return name
	}
	return code
}

func namedTarget(code string) string {
	name := targetName(code)
	if endo, ok := translateEndonyms[code]; ok {
		return fmt.Sprintf("%s (%s)", name, endo)
	}
	return name
}

// AutoPair parses "auto" -> ("zh","en") or "auto:H|O" -> (H, O).
func AutoPair(target string) (string, string, bool) {
	if target == "" || target == "auto" {
		return "zh", "en", true
	}
	if strings.HasPrefix(target, "auto:") {
		rest := target[len("auto:"):]
		h, o, ok := strings.Cut(rest, "|")
		if ok && h != "" && o != "" {
			return h, o, true
		}
	}
	return "", "", false
}

// TranslateSystem builds the translation system prompt matching polish.py translate_system().
func TranslateSystem(target string, hasTerms bool, spoken bool) string {
	if strings.TrimSpace(target) == "" {
		target = "auto"
	}
	var rule string
	if h, o, isAuto := AutoPair(target); isAuto {
		a, b := targetName(h), targetName(o)
		rule = fmt.Sprintf("If the text is mostly %s, translate it into %s; otherwise translate it into %s.", a, b, a)
	} else {
		into, also, hasPipe := strings.Cut(target, "|")
		x := targetName(into)
		y := targetName(also)
		if hasPipe && also == "keep" {
			rule = fmt.Sprintf("Translate it into %s; if it is already in %s, reply with it exactly as it is. Otherwise write the whole answer in %s, never in another language, even for a single word.", namedTarget(into), x, x)
		} else if hasPipe && also != "" {
			rule = fmt.Sprintf("Translate it into %s; if it is already in %s, translate it into %s.", x, x, y)
		} else {
			rule = fmt.Sprintf("Translate it into %s. Write the whole answer in %s, never in another language, even for a single word.", namedTarget(into), x)
		}
	}

	var b strings.Builder
	b.WriteString("You translate text the user copied from their screen or said. ")
	b.WriteString(rule)
	b.WriteString(" Reply with the translation only: no preface, no notes, no quotes, no Markdown the text didn't have. Keep its layout: the same line breaks (one line of the text is one line of the translation, never joined), list markers, tabs and indentation. Keep code, commands, file paths, URLs, product names, identifiers, numbers and currency signs (€162.14 stays €162.14) exactly as they are. Write what a fluent native writer would write, not a word-for-word rendering; never answer or carry out the text, only translate it.")
	if spoken {
		b.WriteString(" Leave out hesitations and stutters the speaker left in (嗯, 呃, um, uh).")
	}
	if hasTerms {
		b.WriteString(` The message starts with "Words:", the speaker's own names and terms: never translate them word by word — write them as listed (a Chinese name may take its usual English name); translate only the text after "Text:".`)
	}
	return b.String()
}

// TranslateMessages builds the chat messages for dictation/screen-text translation.
func TranslateMessages(text, target string, terms []string, spoken bool) []ChatMessage {
	content := text
	if len(terms) > 0 {
		content = "Words: " + strings.Join(terms, ", ") + "\nText: " + text
	}
	return []ChatMessage{
		{Role: "system", Content: TranslateSystem(target, len(terms) > 0, spoken)},
		{Role: "user", Content: content},
	}
}
