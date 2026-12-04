package collab

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/blurt/team-server/internal/httpx"
	"github.com/blurt/team-server/internal/storage"
)

// HandoffInput requests a cloud hand-off Markdown note with short-lived presigned OSS URLs
// and a scoped temporary Agent HTTP API token.
type HandoffInput struct {
	ItemIDs         []string `json:"item_ids"`
	Lang            string   `json:"lang,omitempty"`              // "zh" | "en"
	Mark            bool     `json:"mark,omitempty"`              // mark writable new/todo items as handed_off
	TTLMinutes      int      `json:"ttl_minutes,omitempty"`       // optional 1..10080 (OSS presign URL TTL)
	TokenTTLMinutes int      `json:"token_ttl_minutes,omitempty"` // optional 1..10080 (default 24h)
}

// HandoffResult is returned to desktop clients for Copy Instruction / Copy Full Text.
type HandoffResult struct {
	OK             bool     `json:"ok"`
	ID             string   `json:"id"`
	URL            string   `json:"url"`
	Instruction    string   `json:"instruction"`
	Full           string   `json:"full"`
	Items          []string `json:"items"`
	TTLMinutes     int      `json:"ttl_minutes"`
	ExpiresAt      string   `json:"expires_at"`
	APIBaseURL     string   `json:"api_base_url,omitempty"`
	Token          string   `json:"token,omitempty"`
	TokenID        string   `json:"token_id,omitempty"`
	TokenExpiresAt string   `json:"token_expires_at,omitempty"`
	AllowWrite     bool     `json:"allow_write"`
}

type handoffAPIInfo struct {
	BaseURL        string
	Token          string
	TokenExpiresAt string
	AllowWrite     bool
}

type resolvedAttachment struct {
	Ref           AttachmentRef
	Filename      string
	ContentType   string
	URL           string
	VoiceURL      string
	VoiceFilename string
}

type handoffCopy struct {
	titleOne       string
	titleMany      string
	titleBare      string
	notice         string
	apiIntroWrite  string
	apiIntroRead   string
	apiHeading     string
	apiHeaderWrite string
	apiHeaderRead  string
	apiRefresh     string
	apiReport      string
	apiPatch       string
	apiNoteSample  string
	verify         string
	ruleExternal   string
	said           string
	summary        string
	why            string
	inspiredBy     string
	actual         string
	expected       string
	doneWhen       string
	steps          string
	details        string
	nextSteps      string
	openQuestions  string
	answer         string
	code           string
	frame          string
	clip           string
	span           string
	files          string
	voice          string
	shotNote       string
	typedNote      string
	project        string
	sharedBy       string
	instrOneWrite  string
	instrManyWrite string
	instrOneRead   string
	instrManyRead  string
	kinds          map[string]string
	severities     map[string]string
}

var handoffLocale = map[string]handoffCopy{
	"en": {
		titleOne:       "%s for %s",
		titleMany:      "%d items for %s",
		titleBare:      "%d items",
		notice:         "> **Link expiry**: This note and the screenshot and attachment links below expire at %s. Download them to a local folder before starting work.",
		apiIntroWrite:  "Report progress and results through the Agent API below. No MCP setup is required.",
		apiIntroRead:   "View only. If any link expires, use the Agent API below to fetch fresh links. No MCP setup is required.",
		apiHeading:     "## Agent API",
		apiHeaderWrite: "Send `Authorization: Bearer %s` on every request. The token is valid until %s and only grants access to the items in this note.",
		apiHeaderRead:  "Send `Authorization: Bearer %s` on every request. The token is valid until %s and grants view-only access to the items in this note.",
		apiRefresh:     "Fetch the latest items and fresh attachment links:",
		apiReport:      "Report progress or results (`status`: `fixing`, `fixed`, `wontfix`, or `reopened`):",
		apiPatch:       "Update item fields (optional; `state` accepts `todo`, `in_progress`, or `to_verify`):",
		apiNoteSample:  "Short summary",
		verify:         "The user confirms each item before it counts as done.",
		ruleExternal:   "Don't push, and don't commit unless the user asks you to.",
		said:           "They said",
		summary:        "Summary",
		why:            "Why",
		inspiredBy:     "Inspired by",
		actual:         "Actual",
		expected:       "Expected",
		doneWhen:       "Done when",
		steps:          "Steps",
		details:        "Details",
		nextSteps:      "Next steps",
		openQuestions:  "Open questions",
		answer:         "Their answer",
		code:           "Suspected code",
		frame:          "Frame",
		clip:           "Video clip",
		span:           "Recording span",
		files:          "Files",
		voice:          "Voice note",
		shotNote:       "Screenshot note",
		typedNote:      "Typed note",
		project:        "project",
		sharedBy:       "shared by",
		instrOneWrite:  "Please handle %s. Details and screenshots are at %s. Download this note and all linked screenshots and attachments to a local folder before %s. Use temporary token %s with %s/api/v1/agent to report progress and results. API usage is at the top of the note. The token is valid until %s.",
		instrManyWrite: "Please handle these %d items. Details and screenshots are at %s. Download this note and all linked screenshots and attachments to a local folder before %s. Use temporary token %s with %s/api/v1/agent to report progress and results on each item. API usage is at the top of the note. The token is valid until %s.",
		instrOneRead:   "Please review %s. Details and screenshots are at %s. Download this note and all linked screenshots and attachments to a local folder before %s. This item is view only. If a link expires, use temporary token %s with GET %s/api/v1/agent/handoff to fetch fresh links. The token is valid until %s.",
		instrManyRead:  "Please review these %d items. Details and screenshots are at %s. Download this note and all linked screenshots and attachments to a local folder before %s. These items are view only. If a link expires, use temporary token %s with GET %s/api/v1/agent/handoff to fetch fresh links. The token is valid until %s.",
		kinds:          map[string]string{"issue": "issue", "idea": "idea", "note": "note", "task": "task"},
		severities:     map[string]string{},
	},
	"zh": {
		titleOne:       "%s · %s",
		titleMany:      "%s 的 %d 个事项",
		titleBare:      "%d 个事项",
		notice:         "> **链接有效期**：此文档和以下截图、附件链接将于 %s 过期。请先下载到本地目录再开始工作。",
		apiIntroWrite:  "开始处理时以及完成后，请通过下方 Agent API 汇报进展，无需配置 MCP。",
		apiIntroRead:   "以下事项仅可查看。若链接过期，可通过下方 Agent API 获取最新内容和附件链接，无需配置 MCP。",
		apiHeading:     "## Agent API",
		apiHeaderWrite: "请在请求头中携带 `Authorization: Bearer %s`。该令牌有效期至 %s，仅可访问本次提供的事项。",
		apiHeaderRead:  "请在请求头中携带 `Authorization: Bearer %s`。该令牌有效期至 %s，仅可查看本次提供的事项。",
		apiRefresh:     "获取最新内容和新的附件下载链接：",
		apiReport:      "汇报进展或结果（`status` 可选 `fixing`、`fixed`、`wontfix`、`reopened`）：",
		apiPatch:       "更新事项字段（可选；`state` 仅支持 `todo`、`in_progress`、`to_verify`）：",
		apiNoteSample:  "简短说明",
		verify:         "每一条均需用户确认后才算完成。",
		ruleExternal:   "不要推送；除非用户要求，也不要提交。",
		said:           "原话",
		summary:        "概要",
		why:            "为什么",
		inspiredBy:     "灵感来源",
		actual:         "实际效果",
		expected:       "预期效果",
		doneWhen:       "完成标准",
		steps:          "复现步骤",
		details:        "详情",
		nextSteps:      "下一步",
		openQuestions:  "待定问题",
		answer:         "用户的回答",
		code:           "疑似代码位置",
		frame:          "截图",
		clip:           "视频片段",
		span:           "录屏区间",
		files:          "文件",
		voice:          "语音备注",
		shotNote:       "截图备注",
		typedNote:      "文字备注",
		project:        "项目",
		sharedBy:       "来自",
		instrOneWrite:  "请处理 %s，详情和截图见 %s。下载链接将于 %s 过期，请先将说明、截图和附件下载到本地目录再开始工作。开始处理时以及完成后，请使用临时令牌 %s 通过 %s/api/v1/agent 汇报进展，具体接口见说明文档顶部。该令牌有效期至 %s。",
		instrManyWrite: "请处理这 %d 个事项，详情和截图见 %s。下载链接将于 %s 过期，请先将说明、截图和附件下载到本地目录再开始工作。开始处理时以及完成后，请使用临时令牌 %s 通过 %s/api/v1/agent 逐条汇报进展，具体接口见说明文档顶部。该令牌有效期至 %s。",
		instrOneRead:   "请参考 %s，详情和截图见 %s。下载链接将于 %s 过期，请先将说明、截图和附件下载到本地目录再开始工作。该事项仅可查看；若链接过期，可使用临时令牌 %s 调用 GET %s/api/v1/agent/handoff 重新获取。该令牌有效期至 %s。",
		instrManyRead:  "请参考这 %d 个事项，详情和截图见 %s。下载链接将于 %s 过期，请先将说明、截图和附件下载到本地目录再开始工作。上述事项仅可查看；若链接过期，可使用临时令牌 %s 调用 GET %s/api/v1/agent/handoff 重新获取。该令牌有效期至 %s。",
		kinds:          map[string]string{"issue": "问题", "idea": "想法", "note": "笔记", "task": "待办"},
		severities:     map[string]string{"critical": "严重", "high": "高", "medium": "中", "low": "低"},
	},
}

// CreateHandoff generates a cloud-only hand-off Markdown note with fresh presigned OSS URLs for every attachment
// and uploads the note itself to OSS so remote agents on any machine can download and read everything.
func (s *Service) CreateHandoff(ctx context.Context, userID uuid.UUID, in HandoffInput) (*HandoffResult, error) {
	if s.storage == nil {
		return nil, errors.New("cloud storage is not configured on server")
	}
	seen := map[string]bool{}
	ids := make([]string, 0, len(in.ItemIDs))
	for _, raw := range in.ItemIDs {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("%w: item_ids is required", ErrInvalidInput)
	}

	ttl := s.storage.DefaultPresignTTL()
	if in.TTLMinutes > 0 {
		mins := in.TTLMinutes
		if mins < 1 {
			mins = 1
		}
		if mins > 10080 {
			mins = 10080
		}
		ttl = time.Duration(mins) * time.Minute
	}
	ttlMinutes := int(math.Max(1, math.Round(ttl.Minutes())))
	now := time.Now().UTC().Truncate(time.Second)
	expiresAt := now.Add(ttl).Format(time.RFC3339)

	items := make([]*Item, 0, len(ids))
	accessLevels := make([]AccessLevel, 0, len(ids))
	attMap := make(map[string][]resolvedAttachment, len(ids))

	for _, id := range ids {
		acc, err := s.ResolveItemAccess(ctx, userID, id)
		if err != nil {
			return nil, err
		}
		if !acc.CanRead() {
			return nil, ErrForbidden
		}
		it, err := s.GetItem(ctx, userID, id)
		if err != nil {
			return nil, err
		}
		if it.State == "discarded" {
			return nil, fmt.Errorf("%w: discarded item %s cannot be handed off", ErrInvalidInput, it.ItemCode)
		}

		resolved := make([]resolvedAttachment, 0, len(it.Attachments))
		for _, att := range it.Attachments {
			if strings.TrimSpace(att.FileID) == "" {
				continue
			}
			dlURL, rec, err := s.storage.PresignDownloadWithTTL(ctx, userID, att.FileID, ttl)
			if err != nil {
				if errors.Is(err, storage.ErrFilePending) || errors.Is(err, storage.ErrFileNotFound) {
					return nil, fmt.Errorf("%w: %s", ErrAttachmentsNotReady, att.FileID)
				}
				if errors.Is(err, storage.ErrFileForbidden) {
					return nil, ErrForbidden
				}
				return nil, err
			}
			fname := att.Filename
			if strings.TrimSpace(fname) == "" {
				fname = rec.Filename
			}
			var voiceURL, voiceFilename string
			if vfid := strings.TrimSpace(att.VoiceFileID); vfid != "" {
				vURL, vRec, vErr := s.storage.PresignDownloadWithTTL(ctx, userID, vfid, ttl)
				if vErr != nil {
					if errors.Is(vErr, storage.ErrFilePending) || errors.Is(vErr, storage.ErrFileNotFound) {
						return nil, fmt.Errorf("%w: %s", ErrAttachmentsNotReady, vfid)
					}
					if errors.Is(vErr, storage.ErrFileForbidden) {
						return nil, ErrForbidden
					}
					return nil, vErr
				}
				voiceURL = vURL
				voiceFilename = vRec.Filename
			}
			resolved = append(resolved, resolvedAttachment{
				Ref:           att,
				Filename:      fname,
				ContentType:   rec.ContentType,
				URL:           dlURL,
				VoiceURL:      voiceURL,
				VoiceFilename: voiceFilename,
			})
		}
		items = append(items, it)
		accessLevels = append(accessLevels, acc)
		attMap[it.ID] = resolved
	}

	lang := "en"
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(in.Lang)), "zh") {
		lang = "zh"
	}
	hid := "H-" + httpx.NewULID()

	outIDs := make([]string, 0, len(items))
	anyWritable := false
	for idx, it := range items {
		outIDs = append(outIDs, it.ID)
		if accessLevels[idx].CanWrite() && !isHumanTerminalState(it.State) {
			anyWritable = true
		}
	}

	tokenTTL := s.handoffTokenTTL
	if tokenTTL <= 0 {
		tokenTTL = 24 * time.Hour
	}
	if in.TokenTTLMinutes > 0 {
		mins := in.TokenTTLMinutes
		if mins < 1 {
			mins = 1
		}
		if mins > 10080 {
			mins = 10080
		}
		tokenTTL = time.Duration(mins) * time.Minute
	}

	var tokenPlain, tokenID, tokenExpiresAt string
	if s.auth != nil {
		plain, info, err := s.auth.CreateHandoffToken(ctx, userID, hid, outIDs, anyWritable, tokenTTL)
		if err != nil {
			return nil, err
		}
		tokenPlain = plain
		tokenID = info.ID
		tokenExpiresAt = info.ExpiresAt.UTC().Format(time.RFC3339)
	}

	apiBase := s.publicBaseURL
	// Keep the long-lived bearer secret out of OSS object storage; the OSS copy uses a placeholder
	// while the clipboard Full Text and short Instruction carry the real scoped token.
	ossFull := renderCloudHandoff(items, attMap, lang, expiresAt, userID, handoffAPIInfo{
		BaseURL:        apiBase,
		Token:          "<HANDOFF_TOKEN>",
		TokenExpiresAt: tokenExpiresAt,
		AllowWrite:     anyWritable,
	})
	full := renderCloudHandoff(items, attMap, lang, expiresAt, userID, handoffAPIInfo{
		BaseURL:        apiBase,
		Token:          tokenPlain,
		TokenExpiresAt: tokenExpiresAt,
		AllowWrite:     anyWritable,
	})

	noteURL, _, err := s.storage.PutEphemeralShare(ctx, userID, hid, []byte(ossFull), ttl)
	if err != nil {
		return nil, err
	}

	if in.Mark {
		for idx, it := range items {
			if !accessLevels[idx].CanWrite() {
				continue
			}
			if it.State != "new" && it.State != "todo" {
				continue
			}
			handedOff := "handed_off"
			_, _ = s.UpdateItem(ctx, userID, it.ID, UpdateItemInput{
				State: &handedOff,
				WorkMeta: map[string]any{
					"to":      "external",
					"handoff": hid,
				},
			})
		}
	}

	cp := handoffLocale[lang]
	var instr string
	if len(items) == 1 {
		code := items[0].ItemCode
		if code == "" {
			code = items[0].ID
		}
		if anyWritable {
			instr = fmt.Sprintf(cp.instrOneWrite, code, noteURL, expiresAt, tokenPlain, apiBase, tokenExpiresAt)
		} else {
			instr = fmt.Sprintf(cp.instrOneRead, code, noteURL, expiresAt, tokenPlain, apiBase, tokenExpiresAt)
		}
	} else {
		if anyWritable {
			instr = fmt.Sprintf(cp.instrManyWrite, len(items), noteURL, expiresAt, tokenPlain, apiBase, tokenExpiresAt)
		} else {
			instr = fmt.Sprintf(cp.instrManyRead, len(items), noteURL, expiresAt, tokenPlain, apiBase, tokenExpiresAt)
		}
	}

	return &HandoffResult{
		OK:             true,
		ID:             hid,
		URL:            noteURL,
		Instruction:    instr,
		Full:           full,
		Items:          outIDs,
		TTLMinutes:     ttlMinutes,
		ExpiresAt:      expiresAt,
		APIBaseURL:     apiBase,
		Token:          tokenPlain,
		TokenID:        tokenID,
		TokenExpiresAt: tokenExpiresAt,
		AllowWrite:     anyWritable,
	}, nil
}

func renderCloudHandoff(items []*Item, attMap map[string][]resolvedAttachment, lang, expiresAt string, viewerID uuid.UUID, api handoffAPIInfo) string {
	cp := handoffLocale[lang]

	sameProject := true
	var projName string
	var firstPID string
	for idx, it := range items {
		pid := ""
		if it.ProjectID != nil {
			pid = *it.ProjectID
		}
		if idx == 0 {
			firstPID = pid
			projName = it.ProjectName
		} else if pid != firstPID {
			sameProject = false
		}
	}
	if firstPID == "" {
		sameProject = false
	}

	var heading string
	if len(items) == 1 && sameProject && projName != "" {
		code := items[0].ItemCode
		if code == "" {
			code = items[0].ID
		}
		if lang == "zh" {
			heading = fmt.Sprintf(cp.titleOne, projName, code)
		} else {
			heading = fmt.Sprintf(cp.titleOne, code, projName)
		}
	} else if sameProject && projName != "" {
		if lang == "zh" {
			heading = fmt.Sprintf(cp.titleMany, projName, len(items))
		} else {
			heading = fmt.Sprintf(cp.titleMany, len(items), projName)
		}
	} else {
		heading = fmt.Sprintf(cp.titleBare, len(items))
	}

	apiIntro := cp.apiIntroRead
	if api.AllowWrite {
		apiIntro = cp.apiIntroWrite
	}
	intro := []string{
		fmt.Sprintf(cp.notice, expiresAt),
		apiIntro,
	}
	if api.AllowWrite {
		intro = append(intro, cp.verify, cp.ruleExternal)
	}

	sections := []string{
		"# " + heading,
		strings.Join(intro, "\n"),
	}
	if apiBlock := renderHandoffAPISection(items, cp, api); apiBlock != "" {
		sections = append(sections, apiBlock)
	}
	for idx, it := range items {
		sections = append(sections, renderCloudHandoffItem(idx+1, it, attMap[it.ID], lang, !sameProject, viewerID))
	}
	return strings.Join(sections, "\n\n") + "\n"
}

func renderHandoffAPISection(items []*Item, cp handoffCopy, api handoffAPIInfo) string {
	base := strings.TrimRight(strings.TrimSpace(api.BaseURL), "/")
	tok := strings.TrimSpace(api.Token)
	if base == "" && tok == "" {
		return ""
	}
	if tok == "" {
		tok = "<HANDOFF_TOKEN>"
	}
	exp := strings.TrimSpace(api.TokenExpiresAt)
	if exp == "" {
		exp = "expiry"
	}
	sampleUID := "<uid>"
	if len(items) == 1 && strings.TrimSpace(items[0].ID) != "" {
		sampleUID = items[0].ID
	}

	var b strings.Builder
	b.WriteString(cp.apiHeading)
	b.WriteString("\n\n")
	if api.AllowWrite {
		fmt.Fprintf(&b, cp.apiHeaderWrite, tok, exp)
	} else {
		fmt.Fprintf(&b, cp.apiHeaderRead, tok, exp)
	}
	b.WriteString("\n\n")
	fmt.Fprintf(&b, "- %s\n  - `GET %s/api/v1/agent/handoff`\n  - `GET %s/api/v1/agent/items/%s`\n", cp.apiRefresh, base, base, sampleUID)
	if api.AllowWrite {
		fmt.Fprintf(&b, "- %s\n```bash\ncurl -sS -X POST \"%s/api/v1/agent/items/%s/report\" \\\n  -H \"Authorization: Bearer %s\" \\\n  -H \"Content-Type: application/json\" \\\n  -d '{\"status\":\"fixed\",\"note\":\"%s\",\"commit\":\"\",\"pr\":\"\",\"agent\":\"\"}'\n```\n",
			cp.apiReport, base, sampleUID, tok, cp.apiNoteSample)
		fmt.Fprintf(&b, "- %s\n```bash\ncurl -sS -X PATCH \"%s/api/v1/agent/items/%s\" \\\n  -H \"Authorization: Bearer %s\" \\\n  -H \"Content-Type: application/json\" \\\n  -d '{\"body_md\":\"...\",\"expected_version\":1}'\n```",
			cp.apiPatch, base, sampleUID, tok)
	}
	return strings.TrimRight(b.String(), "\n")
}

func renderCloudHandoffItem(n int, it *Item, atts []resolvedAttachment, lang string, showProject bool, viewerID uuid.UUID) string {
	cp := handoffLocale[lang]
	kind := it.Kind
	if kind == "" {
		kind = "note"
	}
	kindLabel := cp.kinds[kind]
	if kindLabel == "" {
		kindLabel = kind
	}
	meta := []string{"uid " + it.ID, kindLabel}
	if sev := strings.TrimSpace(it.Severity); sev != "" {
		if label := cp.severities[strings.ToLower(sev)]; label != "" {
			meta = append(meta, label)
		} else {
			meta = append(meta, sev)
		}
	}
	if showProject && it.ProjectName != "" {
		meta = append(meta, cp.project+" "+it.ProjectName)
	}
	if it.OwnerID != viewerID && it.OwnerName != "" {
		meta = append(meta, cp.sharedBy+" "+it.OwnerName)
	}

	code := it.ItemCode
	if code == "" {
		code = it.ID
	}
	title := strings.TrimSpace(it.Title)
	if title == "" {
		title = code
	}

	if tMap, ok := it.SourceMeta["time"].(map[string]any); ok {
		sVal, sOK := floatField(tMap["start"])
		eVal, eOK := floatField(tMap["end"])
		if sOK && eOK {
			meta = append(meta, fmt.Sprintf("%s %s–%s", cp.span, formatMMSS(sVal), formatMMSS(eVal)))
		} else if sOK {
			meta = append(meta, fmt.Sprintf("%s %s", cp.span, formatMMSS(sVal)))
		}
	}

	parts := []string{
		fmt.Sprintf("## %d. %s · %s", n, code, title),
		strings.Join(meta, " · "),
	}

	if q := strings.TrimSpace(it.Quote); q != "" {
		lines := strings.Split(q, "\n")
		quoted := make([]string, 0, len(lines))
		for _, ln := range lines {
			if ln == "" {
				quoted = append(quoted, ">")
			} else {
				quoted = append(quoted, "> "+ln)
			}
		}
		parts = append(parts, fmt.Sprintf("**%s**\n%s", cp.said, strings.Join(quoted, "\n")))
	}

	renderedStructured := false
	if fields, ok := it.SourceMeta["fields"].(map[string]any); ok && len(fields) > 0 {
		task := kind == "task"
		fieldSpecs := []struct {
			key   string
			label string
		}{
			{"summary", cp.summary},
			{"why", cp.why},
			{"inspired_by", cp.inspiredBy},
			{"actual", cp.actual},
			{"expected", cp.expected},
		}
		for _, spec := range fieldSpecs {
			if task && spec.key == "expected" {
				continue
			}
			if v := stringField(fields[spec.key]); v != "" {
				parts = append(parts, fmt.Sprintf("**%s**\n%s", spec.label, v))
				renderedStructured = true
			}
		}
		if steps := stringListField(fields["steps"]); len(steps) > 0 {
			numbered := make([]string, 0, len(steps))
			for i, st := range steps {
				numbered = append(numbered, fmt.Sprintf("%d. %s", i+1, st))
			}
			parts = append(parts, fmt.Sprintf("**%s**\n%s", cp.steps, strings.Join(numbered, "\n")))
			renderedStructured = true
		}
		if v := stringField(fields["details"]); v != "" {
			parts = append(parts, fmt.Sprintf("**%s**\n%s", cp.details, v))
			renderedStructured = true
		}
		var doneWhen []string
		if task {
			if v := stringField(fields["expected"]); v != "" {
				doneWhen = append(doneWhen, v)
			}
		}
		if v := stringField(fields["done_when"]); v != "" {
			if len(doneWhen) == 0 || doneWhen[0] != v {
				doneWhen = append(doneWhen, v)
			}
		}
		if len(doneWhen) > 0 {
			parts = append(parts, fmt.Sprintf("**%s**\n%s", cp.doneWhen, strings.Join(doneWhen, "\n")))
			renderedStructured = true
		}
		for _, pair := range []struct {
			key   string
			label string
		}{
			{"next_steps", cp.nextSteps},
			{"open_questions", cp.openQuestions},
		} {
			if vals := stringListField(fields[pair.key]); len(vals) > 0 {
				bullets := make([]string, 0, len(vals))
				for _, x := range vals {
					bullets = append(bullets, "- "+x)
				}
				parts = append(parts, fmt.Sprintf("**%s**\n%s", pair.label, strings.Join(bullets, "\n")))
				renderedStructured = true
			}
		}
		if v := stringField(fields["answer"]); v != "" {
			parts = append(parts, fmt.Sprintf("**%s**\n%s", cp.answer, v))
			renderedStructured = true
		}
		if refs := stringListField(fields["code_refs"]); len(refs) > 0 {
			quotedRefs := make([]string, 0, len(refs))
			for _, r := range refs {
				quotedRefs = append(quotedRefs, "`"+r+"`")
			}
			parts = append(parts, fmt.Sprintf("**%s** %s", cp.code, strings.Join(quotedRefs, ", ")))
			renderedStructured = true
		}
	}

	if !renderedStructured {
		if body := strings.TrimSpace(it.BodyMD); body != "" {
			parts = append(parts, fmt.Sprintf("**%s**\n%s", cp.details, body))
		}
	}

	var clipLines []string
	var fileLines []string
	var frameParts []string
	frameIdx := 0
	for _, a := range atts {
		isFrame := a.Ref.Kind == "frame" || strings.HasPrefix(strings.ToLower(a.ContentType), "image/")
		if isFrame {
			frameIdx++
			label := fmt.Sprintf("%s %d", cp.frame, frameIdx)
			if a.Ref.TimeSec > 0 {
				sec := int(math.Round(a.Ref.TimeSec))
				label += fmt.Sprintf(" · %d:%02d", sec/60, sec%60)
			}
			if capText := strings.TrimSpace(a.Ref.Caption); capText != "" {
				capText = strings.NewReplacer("]", ")", "[", "(", "\n", " ").Replace(capText)
				label += " — " + capText
			}
			frameLines := []string{fmt.Sprintf("![%s](%s)", label, a.URL)}
			if typed := strings.TrimSpace(a.Ref.Text); typed != "" {
				frameLines = append(frameLines, fmt.Sprintf("- %s: %s", cp.typedNote, typed))
			}
			if note := strings.TrimSpace(a.Ref.Note); note != "" {
				frameLines = append(frameLines, fmt.Sprintf("> %s: %s", cp.shotNote, note))
			}
			if vURL := strings.TrimSpace(a.VoiceURL); vURL != "" {
				frameLines = append(frameLines, fmt.Sprintf("- %s: %s", cp.voice, vURL))
			}
			frameParts = append(frameParts, strings.Join(frameLines, "\n"))
		} else if a.Ref.Kind == "clip" {
			name := a.Filename
			if name == "" {
				name = "clip.mp4"
			}
			clipLines = append(clipLines, fmt.Sprintf("- `%s`: %s", name, a.URL))
		} else {
			name := a.Filename
			if name == "" {
				if a.Ref.Kind == "voice" {
					name = cp.voice
				} else {
					name = a.Ref.FileID
				}
			}
			fileLines = append(fileLines, fmt.Sprintf("- `%s`: %s", name, a.URL))
		}
	}
	if len(clipLines) > 0 {
		parts = append(parts, fmt.Sprintf("**%s**\n%s", cp.clip, strings.Join(clipLines, "\n")))
	}
	if len(fileLines) > 0 {
		parts = append(parts, fmt.Sprintf("**%s**\n%s", cp.files, strings.Join(fileLines, "\n")))
	}
	parts = append(parts, frameParts...)
	return strings.Join(parts, "\n\n")
}

func floatField(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

func formatMMSS(sec float64) string {
	s := int(math.Round(sec))
	if s < 0 {
		s = 0
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

func stringField(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func stringListField(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, x := range arr {
		if s := stringField(x); s != "" {
			out = append(out, s)
		}
	}
	return out
}
