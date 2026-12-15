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

	"github.com/blurt/team-server/internal/proxy/prompts"
	"github.com/blurt/team-server/internal/users"
)

func TestPromptBuilders(t *testing.T) {
	if prompts.PromptVersion != "2026-12-15.1" {
		t.Fatalf("unexpected prompt version %s", prompts.PromptVersion)
	}
	ctx := &prompts.PolishContext{
		App:      "飞书",
		Recent:   []string{"这篇文章讲豆包的电脑软件。"},
		Dictated: "我们先把发票的部分写完，",
		Second:   "然后是外卖的那个 case",
	}
	light := prompts.LightMessages("然后是外卖的那个 case", []string{"Claude Code"}, ctx, "chat")
	if len(light) < 5 {
		t.Fatalf("expected system + examples + dictated turn + user, got %d", len(light))
	}
	if !strings.Contains(light[0].Content, `Also heard:`) {
		t.Fatalf("expected SECOND_NOTE in light system prompt when second transcript present")
	}
	last := light[len(light)-1].Content
	for _, want := range []string{"Words: Claude Code", "App: 飞书 (a chat message: keep its tone)", "Recent dictations:\n- 这篇文章讲豆包的电脑软件。", "Also heard: 然后是外卖的那个 case", "Dictation: 然后是外卖的那个 case"} {
		if !strings.Contains(last, want) {
			t.Fatalf("missing %q in light user message:\n%s", want, last)
		}
	}
	if light[len(light)-3].Content != "Dictation: 我们先把发票的部分写完，" || light[len(light)-2].Content != "我们先把发票的部分写完，" {
		t.Fatalf("unexpected dictated history turn: %+v", light[len(light)-3:len(light)-1])
	}

	structLight := prompts.StructureLightMessages("测试一下结构化分段", []string{"Yapper"}, &prompts.PolishContext{App: "Cursor"}, "code")
	if !strings.Contains(structLight[0].Content, "App: only names the destination app") {
		t.Fatalf("expected structure_light system prompt")
	}
	if strings.Contains(structLight[0].Content, "Also heard:") {
		t.Fatalf("did not expect SECOND_NOTE without second transcript")
	}
	if !strings.Contains(structLight[len(structLight)-1].Content, "Words: Yapper") {
		t.Fatalf("expected Words line in structure_light message")
	}

	twoPass := prompts.StructureMessages("Keep the literal Dictation: header.")
	if !strings.Contains(twoPass[0].Content, "Separate independent topics, requirements, or questions with a blank line") {
		t.Fatalf("expected structure system prompt")
	}
	for i := 1; i < len(twoPass)-1; i += 2 {
		if !strings.HasPrefix(twoPass[i].Content, "Dictation: ") {
			t.Fatalf("expected dictation-only structure example at %d, got %q", i, twoPass[i].Content)
		}
	}
	if twoPass[len(twoPass)-1].Content != "Dictation: Keep the literal Dictation: header." {
		t.Fatalf("unexpected two-pass user message: %q", twoPass[len(twoPass)-1].Content)
	}

	// Standard vs high structure prompt variants and version tracking.
	if prompts.PromptVersionFor("light", "high") != prompts.PromptVersion {
		t.Fatalf("light must keep base prompt version even when level=high")
	}
	if prompts.PromptVersionFor("translate", "high") != prompts.PromptVersion {
		t.Fatalf("translate must keep base prompt version even when level=high")
	}
	if prompts.PromptVersionFor("structure_light", "standard") != prompts.PromptVersion {
		t.Fatalf("structure_light standard must keep base prompt version")
	}
	if prompts.PromptVersionFor("structure_light", "high") != prompts.PromptVersionStructureHigh ||
		prompts.PromptVersionFor("structure", "high") != prompts.PromptVersionStructureHigh {
		t.Fatalf("structured high must use %s", prompts.PromptVersionStructureHigh)
	}
	const conservativeClause = "if unsure or if both items are complete, keep both"
	const implicitClause = "Speakers also self-correct without cue words"
	if !strings.Contains(structLight[0].Content, conservativeClause) || strings.Contains(structLight[0].Content, implicitClause) {
		t.Fatalf("standard structure_light should keep conservative self-correction clause")
	}
	structLightHigh := prompts.StructureLightMessagesWithLevel("这批丝带每卷是15厘米，15米", nil, nil, "", "high")
	if !strings.Contains(structLightHigh[0].Content, implicitClause) || strings.Contains(structLightHigh[0].Content, conservativeClause) {
		t.Fatalf("high structure_light should use relaxed implicit self-correction clause")
	}
	twoPassHigh := prompts.StructureMessagesWithLevel("这批丝带每卷是15厘米，15米", "high")
	if !strings.Contains(twoPassHigh[0].Content, implicitClause) || strings.Contains(twoPassHigh[0].Content, conservativeClause) {
		t.Fatalf("high structure should use relaxed implicit self-correction clause")
	}

	tr := prompts.TranslateMessages("我们下午开会。", "auto:zh|en", []string{"Yapper"}, true)
	if len(tr) != 2 {
		t.Fatalf("expected 2 translate messages, got %d", len(tr))
	}
	if !strings.Contains(tr[0].Content, "mostly Simplified Chinese, translate it into English") {
		t.Fatalf("unexpected auto pair rule: %s", tr[0].Content)
	}
	if !strings.Contains(tr[0].Content, "Leave out hesitations") || !strings.Contains(tr[0].Content, `The message starts with "Words:"`) {
		t.Fatalf("expected spoken and terms notes in translate prompt: %s", tr[0].Content)
	}
	if tr[1].Content != "Words: Yapper\nText: 我们下午开会。" {
		t.Fatalf("unexpected translate user content: %q", tr[1].Content)
	}

	trKeep := prompts.TranslateSystem("ja|keep", false, false)
	if !strings.Contains(trKeep, "Japanese (日本語)") || !strings.Contains(trKeep, "if it is already in Japanese") {
		t.Fatalf("unexpected keep translate prompt: %s", trKeep)
	}
}

func TestCleanOutputAndStructured(t *testing.T) {
	if got := cleanOutput("<think>reasoning</think>\nDictation: 我 用 Claude Code。"); got != "我用 Claude Code。" {
		t.Fatalf("cleanOutput = %q", got)
	}
	if got := cleanOutput(`"hello world"`); got != "hello world" {
		t.Fatalf("cleanOutput outer quotes = %q", got)
	}
	if got := cleanOutput("我们给勋章增加一个“未获得时是否展示”的开关。"); got != "我们给勋章增加一个“未获得时是否展示”的开关。" {
		t.Fatalf("cleanOutput inner quotes must stay: %q", got)
	}

	in := "## 标题\n\n我们给勋章增加一个“**未获得时**是否展示”的开关。\n\n\n手动发放支持批量手机号。\n\n计划如下：\n\n1. 第一项\n\n2. 第二项\n\n总结一句。"
	want := "标题\n\n我们给勋章增加一个“未获得时是否展示”的开关。\n\n手动发放支持批量手机号。\n\n计划如下：\n1. 第一项\n2. 第二项\n\n总结一句。"
	if got := cleanStructured(in); got != want {
		t.Fatalf("cleanStructured mismatch:\ngot:\n%q\nwant:\n%q", got, want)
	}
}

func TestLiteralPolishFraming(t *testing.T) {
	for _, raw := range []string{"Dictation: example", "Output: hi", "result：ok", "keep <think>this</think> tag", "literal <think>"} {
		if cleanOutput(raw, raw) != raw || cleanStructured(raw, raw) != raw {
			t.Errorf("removed dictated text from %q", raw)
		}
	}
	if got := cleanStructured("<think>hidden</think>Result: hello", "hello"); got != "hello" {
		t.Errorf("model framing left in %q", got)
	}
}

func TestSanitizeExtremeASR(t *testing.T) {
	loop := strings.Repeat("春夏秋冬", 6)
	nested := strings.Repeat(strings.Repeat("甲", 20)+strings.Repeat("乙", 20), 10)
	for raw, want := range map[string]string{
		strings.Repeat("山", 20):       "山",
		"🌱" + loop + "。":              "🌱春夏秋冬。",
		strings.Repeat("青山绿水春夏秋冬", 6): "青山绿水春夏秋冬",
		nested:                          "甲乙",
		"重复" + strings.Repeat("哈喽", 10): "重复哈喽",
		"7" + loop:                      "7春夏秋冬",
		"v2 版本 " + strings.Repeat("山", 20) + " 100 次": "v2 版本 山 100 次",
		"下午 3 点" + loop + "，第 2 项":                    "下午 3 点春夏秋冬，第 2 项",
	} {
		if got := sanitizeExtremeASR(raw); got != want || sanitizeExtremeASR(got) != got {
			t.Errorf("folded to %q, want stable %q", got, want)
		}
	}
	for _, raw := range []string{
		strings.Repeat("山", 19), strings.Repeat("春夏秋冬", 5), strings.Repeat("山河湖", 6),
		strings.Repeat("春夏秋冬，", 6), strings.Repeat("青山绿水春夏秋冬天", 6),
		strings.Repeat("一二三四", 6), strings.Repeat("哈", 20), strings.Repeat("7", 30),
		"dir/" + loop, "“" + loop + "”", loop + "=",
	} {
		if got := sanitizeExtremeASR(raw); got != raw {
			t.Errorf("changed protected input %q to %q", raw, got)
		}
	}
}

func TestPolishUnitsAndCollapseRepeats(t *testing.T) {
	us := polishUnits("直接用 C L I 跑 30 秒")
	if strings.Join(us, "|") != "直|接|用|cli|跑|3|0|秒" {
		t.Fatalf("unexpected units: %v", us)
	}
	col := collapseRepeats("我我我就是就是测试 the the plan")
	if col != "我就是测试 the plan" {
		t.Fatalf("collapseRepeats = %q", col)
	}
}

func TestCloudGuardAndStripEcho(t *testing.T) {
	// Multi-paragraph + Chinese quotes passes structured guard.
	raw := "我们给勋章增加一个未获得时是否展示在勋章墙的开关。关闭的话，也就是用户没有获得时就不会展示在勋章墙。手动发放支持批量手机号。这个勋章不需要在小程序做弹窗逻辑。"
	out := "我们给勋章增加一个“未获得时是否展示在勋章墙”的开关。关闭的话，也就是用户没有获得时就不会展示在勋章墙。\n\n手动发放支持批量手机号。\n\n这个勋章不需要在小程序做弹窗逻辑。"
	g := cloudGuard(raw, out, nil, true)
	if !g.Pass {
		t.Fatalf("expected structured multi-paragraph output to pass, got reason=%q", g.Reason)
	}

	// Summary rejected as shrunk.
	rawLong := "第一是把测试环境搭好，第二是文档要更新一下然后发给小李，第三是周五之前把演示准备好这个比较急"
	if g := cloudGuard(rawLong, "搭测试环境。", nil, false); g.Pass || g.Reason != "shrunk" {
		t.Fatalf("expected shrunk, got %+v", g)
	}

	// Translation in polish rejected as script_swap.
	if g := cloudGuard("帮我把这段话翻译成英文然后发给小李", "Sure! Here is the translation: Please send this to Xiao Li.", nil, false); g.Pass || g.Reason != "script_swap" {
		t.Fatalf("expected script_swap, got %+v", g)
	}

	// List in Light rejected as listed.
	if g := cloudGuard("今天下午要做的事情，第一件是去超市买菜，第二件是回家做饭。", "今天下午要做的事情：\n1. 去超市买菜\n2. 回家做饭", nil, false); g.Pass || g.Reason != "listed" {
		t.Fatalf("expected listed, got %+v", g)
	}

	// stripEcho trims repeated before-text that wasn't spoken again.
	trimmed, n := stripEcho("我们先把发票写完，然后处理外卖。", "我们先把发票写完，", "然后处理外卖")
	if n == 0 || trimmed != "然后处理外卖。" {
		t.Fatalf("stripEcho = (%q, %d)", trimmed, n)
	}
	// Spoken again: kept.
	kept, n2 := stripEcho("然后处理外卖，然后处理外卖。", "然后处理外卖", "然后处理外卖然后处理外卖")
	if n2 != 0 || kept != "然后处理外卖，然后处理外卖。" {
		t.Fatalf("stripEcho should keep repeated speech, got (%q, %d)", kept, n2)
	}
}

func TestCloudMechanicalChecks(t *testing.T) {
	// Same boundaries as test_cloud_mechanical_checks in test_polish.py.
	items := "第一种方案可以先试着开窗，第二种方案可以先试着关门"
	list := "1. 开窗\n2. 关门"
	for _, tc := range []struct {
		raw, out string
		core     int
		reason   string
	}{
		{strings.Repeat("等一下，", 6), "等一下。", 3, ""},
		{"走，走，走", "走", 3, ""},
		{"C L I tools, CLI tools", "CLI tools", 2, ""},
		{"走，走，走，走", "走", 1, ""},
		{"one two three four five six seven eight, one two three four five six seven eight", "one two three four five six seven eight", 8, ""},
		{strings.Repeat("1234,", 6), "1234", 24, "shrunk"},
		{items, list, 24, ""},
		{"请" + items, list, 25, "shrunk"},
		{"哪天开会？", "明天上午开会。", 4, "answer"},
		{"can we meet at the park today?", "we can meet at the park today after lunch instead", 7, "answer"},
		{"can we meet at the park today?", "we can meet at the park today after lunch", 7, ""},
		{"哪天开会？", "明天开会。", 4, ""},
		{"开会在哪天？", "开会在周五?", 5, ""},
		{"开会在哪天。", "开会在周五。", 5, ""},
	} {
		g := cloudGuard(tc.raw, tc.out, nil, true)
		if g.Reason != tc.reason || g.Stats.Core != tc.core || g.Pass != (tc.reason == "") {
			t.Errorf("%q: got %+v, want core=%d reason=%q", tc.raw, g, tc.core, tc.reason)
		}
	}
	if g := cloudGuard("哪天开会？", "明天上午开会。", allowedUnits([]string{"上午"}, nil), false); !g.Pass {
		t.Errorf("context counted as novel: %+v", g)
	}
}

func TestTranslateGuard(t *testing.T) {
	if why := translateGuard("我们明天下午三点开会。", "We are meeting tomorrow at 3 PM.", "en", nil); why != "" {
		t.Fatalf("expected valid en translation, got %q", why)
	}
	if why := translateGuard("我们明天下午三点开会。", "我们明天下午三点开会，谢谢大家。", "en", nil); why != "untranslated" {
		t.Fatalf("expected untranslated, got %q", why)
	}
	if why := translateGuard("用 Claude Code 跑测试", "Run tests with cloud code.", "en", []string{"Claude Code"}); why != "term" {
		t.Fatalf("expected term refusal, got %q", why)
	}
	if why := translateGuard("git status", "git status", "en|keep", nil); why != "" {
		t.Fatalf("expected unchanged command to pass, got %q", why)
	}
}

func TestResolvePolishModel(t *testing.T) {
	prov := &users.ProviderSettings{
		DefaultText:          "deepseek-v4.1-flash",
		DefaultStructureHigh: "qwen3.8-max",
	}
	cases := []struct {
		name       string
		structured bool
		level      string
		want       string
	}{
		{"light standard", false, "standard", "deepseek-v4.1-flash"},
		{"light ignores high tier", false, "high", "deepseek-v4.1-flash"},
		{"structured standard", true, "standard", "deepseek-v4.1-flash"},
		{"structured high", true, "high", "qwen3.8-max"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolvePolishModel(prov, tc.structured, tc.level); got != tc.want {
				t.Fatalf("resolvePolishModel(structured=%v, level=%q) = %q, want %q",
					tc.structured, tc.level, got, tc.want)
			}
		})
	}
	// Empty settings fall back cleanly.
	empty := &users.ProviderSettings{}
	if got := resolvePolishModel(empty, false, "standard"); got != "deepseek-v4.1-flash" {
		t.Fatalf("fallback standard = %q, want deepseek-v4.1-flash", got)
	}
	if got := resolvePolishModel(empty, true, "high"); got != "qwen3.8-max" {
		t.Fatalf("fallback high = %q, want qwen3.8-max", got)
	}
}

func TestResolveChatProxyModel(t *testing.T) {
	prov := &users.ProviderSettings{
		DefaultText:   "deepseek-v4.1-flash",
		DefaultVision: "qwen3.6-flash",
	}
	if got := resolveChatProxyModel(prov, false); got != "deepseek-v4.1-flash" {
		t.Fatalf("text model = %q, want deepseek-v4.1-flash", got)
	}
	if got := resolveChatProxyModel(prov, true); got != "qwen3.6-flash" {
		t.Fatalf("vision model = %q, want qwen3.6-flash", got)
	}
	empty := &users.ProviderSettings{}
	if got := resolveChatProxyModel(empty, false); got != "deepseek-v4.1-flash" {
		t.Fatalf("fallback text = %q", got)
	}
	if got := resolveChatProxyModel(empty, true); got != "qwen3.6-flash" {
		t.Fatalf("fallback vision = %q", got)
	}
}

func TestInvokePolishUpstreamRetryBareOn400(t *testing.T) {
	calls := 0
	var sawBare bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if calls == 1 {
			if _, ok := body["enable_thinking"]; !ok {
				t.Errorf("expected enable_thinking on first attempt")
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"unsupported parameter"}`))
			return
		}
		_, hasThink := body["enable_thinking"]
		_, hasTemp := body["temperature"]
		sawBare = !hasThink && !hasTemp
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"已整理。"}}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
	}))
	defer ts.Close()

	svc := &Service{httpClient: ts.Client()}
	text, usage, status, err := svc.invokePolishUpstream(context.Background(), ts.URL, "sk-test", "deepseek-v4.1-flash", []prompts.ChatMessage{{Role: "user", Content: "hi"}}, 100)
	if err != nil || status != 200 || text != "已整理。" || usage.TotalTokens != 15 || !sawBare || calls != 2 {
		t.Fatalf("unexpected retry result: text=%q usage=%+v status=%d err=%v sawBare=%v calls=%d", text, usage, status, err, sawBare, calls)
	}
}

func TestLookupPolishVocabulary(t *testing.T) {
	uid := uuid.New()
	svc := &Service{}
	if _, err := svc.lookupPolishVocabulary(context.Background(), uid, "hint", nil, true); err == nil {
		t.Fatal("expected error when vocabulary lookup is nil")
	}
	var gotLimit int
	var gotRel bool
	svc.SetVocabularyLookup(func(ctx context.Context, gotUID uuid.UUID, hint string, limit int, relevantOnly bool) ([]string, error) {
		gotLimit, gotRel = limit, relevantOnly
		return []string{"LookEE"}, nil
	})
	terms, err := svc.lookupPolishVocabulary(context.Background(), uid, "about lookee", []string{"lookee", "Yapper"}, true)
	if err != nil || gotLimit != 40 || !gotRel || strings.Join(terms, ",") != "LookEE,Yapper" {
		t.Fatalf("unexpected terms=%v err=%v limit=%d rel=%v", terms, err, gotLimit, gotRel)
	}

	svc.SetVocabularyLookup(func(context.Context, uuid.UUID, string, int, bool) ([]string, error) {
		return nil, errors.New("boom")
	})
	if _, err := svc.lookupPolishVocabulary(context.Background(), uid, "hint", nil, true); err == nil {
		t.Fatal("expected lookup error to propagate")
	}
}
