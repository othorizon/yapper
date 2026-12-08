package collab

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/httpx"
	"github.com/blurt/team-server/internal/storage"
)

// HandoffInput requests a cloud hand-off Markdown note with token-scoped short URLs
// and a scoped temporary Agent HTTP API token.
type HandoffInput struct {
	ItemIDs         []string `json:"item_ids"`
	Lang            string   `json:"lang,omitempty"`              // "zh" | "en"
	Mark            bool     `json:"mark,omitempty"`              // mark writable new/todo items as handed_off
	TTLMinutes      int      `json:"ttl_minutes,omitempty"`       // deprecated: ignored in favor of TokenTTLMinutes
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
	Ref              AttachmentRef
	Filename         string
	ContentType      string
	URL              string
	VoiceURL         string
	VoiceFilename    string
	VoiceContentType string
}

type handoffCopy struct {
	titleOne              string
	titleMany             string
	titleBare             string
	noticeWrite           string
	noticeRead            string
	apiHeading            string
	apiHeaderWrite        string
	apiReport             string
	apiPatch              string
	apiNoteSample         string
	itemReadOnly          string
	said                  string
	voiceSectionWithQuote string
	voiceSectionNoQuote   string
	summary               string
	why                   string
	inspiredBy            string
	actual                string
	expected              string
	doneWhen              string
	steps                 string
	details               string
	nextSteps             string
	openQuestions         string
	answer                string
	code                  string
	frame                 string
	clipWithSpan          string
	clipNoSpan            string
	span                  string
	filesHeading          string
	shotVoiceWithNote     string
	shotVoiceNoNote       string
	shotNote              string
	typedNote             string
	project               string
	sharedBy              string
	instrOneWrite         string
	instrManyWrite        string
	instrManyMixed        string
	instrOneReadShared    string
	instrOneRead          string
	instrManyRead         string
	kinds                 map[string]string
	severities            map[string]string
}

var handoffLocale = map[string]handoffCopy{
	"en": {
		titleOne:              "%s for %s",
		titleMany:             "%d items for %s",
		titleBare:             "%d items",
		noticeWrite:           "> Valid until %s. Attachment links return a 302 redirect (use `curl -L`).",
		noticeRead:            "> View only. Valid until %s. Attachment links return a 302 redirect (use `curl -L`).",
		apiHeading:            "## Agent API",
		apiHeaderWrite:        "Send `Authorization: Bearer %s` on every request (scoped to the items in this note).",
		apiReport:             "Report progress (`fixing` when starting, `fixed` when done, `wontfix` if not fixing, `reopened` to reopen):",
		apiPatch:              "Update fields (optional; `state` accepts `todo`, `in_progress`, or `to_verify`):",
		apiNoteSample:         "Short summary",
		itemReadOnly:          "view only",
		said:                  "They said",
		voiceSectionWithQuote: "**Voice recording** (original audio for \"They said\" above; already transcribed)",
		voiceSectionNoQuote:   "**Voice recording** (not transcribed)",
		summary:               "Summary",
		why:                   "Why",
		inspiredBy:            "Inspired by",
		actual:                "Actual",
		expected:              "Expected",
		doneWhen:              "Done when",
		steps:                 "Steps",
		details:               "Details",
		nextSteps:             "Next steps",
		openQuestions:         "Open questions",
		answer:                "Their answer",
		code:                  "Suspected code",
		frame:                 "Frame",
		clipWithSpan:          "**Video clip** (recording %s)",
		clipNoSpan:            "**Video clip**",
		span:                  "Recording span",
		filesHeading:          "**Attached files**",
		shotVoiceWithNote:     "Screenshot voice (original audio for the screenshot note above; already transcribed)",
		shotVoiceNoNote:       "Screenshot voice (not transcribed)",
		shotNote:              "Screenshot note",
		typedNote:             "Typed note",
		project:               "project",
		sharedBy:              "shared by",
		instrOneWrite:         "Please handle %s. Run `curl -sS \"%s\"` to read the note. Report progress when you start and when you finish as described in the note.",
		instrManyWrite:        "Please handle these %d items. Run `curl -sS \"%s\"` to read the note. Report progress on each item when you start and when you finish as described in the note.",
		instrManyMixed:        "Please handle these %d items. Run `curl -sS \"%s\"` to read the note. Report progress on each writable item as described in the note.",
		instrOneReadShared:    "Please handle %s (shared by %s, view only). Run `curl -sS \"%s\"` to read the note.",
		instrOneRead:          "Please handle %s (view only). Run `curl -sS \"%s\"` to read the note.",
		instrManyRead:         "Please handle these %d items (view only). Run `curl -sS \"%s\"` to read the note.",
		kinds:                 map[string]string{"issue": "issue", "idea": "idea", "note": "note", "task": "task"},
		severities:            map[string]string{},
	},
	"zh": {
		titleOne:              "%s · %s",
		titleMany:             "%s 的 %d 个事项",
		titleBare:             "%d 个事项",
		noticeWrite:           "> 有效期至 %s。附件链接返回 302 重定向（curl 需加 `-L`）。",
		noticeRead:            "> 仅可查看，有效期至 %s。附件链接返回 302 重定向（curl 需加 `-L`）。",
		apiHeading:            "## Agent API",
		apiHeaderWrite:        "请求头携带 `Authorization: Bearer %s`（仅限本次事项）。",
		apiReport:             "汇报进展（`fixing` 开始处理 / `fixed` 已完成 / `wontfix` 不修 / `reopened` 重新打开）：",
		apiPatch:              "更新字段（可选，`state` 仅支持 `todo`、`in_progress`、`to_verify`）：",
		apiNoteSample:         "简短说明",
		itemReadOnly:          "仅可查看",
		said:                  "原话",
		voiceSectionWithQuote: "**语音原声**（上方「原话」的原始录音，已转写）",
		voiceSectionNoQuote:   "**语音原声**（未转写）",
		summary:               "概要",
		why:                   "为什么",
		inspiredBy:            "灵感来源",
		actual:                "实际效果",
		expected:              "预期效果",
		doneWhen:              "完成标准",
		steps:                 "复现步骤",
		details:               "详情",
		nextSteps:             "下一步",
		openQuestions:         "待定问题",
		answer:                "用户的回答",
		code:                  "疑似代码位置",
		frame:                 "截图",
		clipWithSpan:          "**视频片段**（录屏 %s）",
		clipNoSpan:            "**视频片段**",
		span:                  "录屏区间",
		filesHeading:          "**附加文件**",
		shotVoiceWithNote:     "截图语音（上方截图备注的原始录音，已转写）",
		shotVoiceNoNote:       "截图语音（未转写）",
		shotNote:              "截图备注",
		typedNote:             "文字备注",
		project:               "项目",
		sharedBy:              "来自",
		instrOneWrite:         "请处理 %s，运行 `curl -sS \"%s\"` 获取说明。开始和完成后请按说明汇报进展。",
		instrManyWrite:        "请处理这 %d 个事项，运行 `curl -sS \"%s\"` 获取说明。开始和完成后请按说明逐条汇报进展。",
		instrManyMixed:        "请处理这 %d 个事项，运行 `curl -sS \"%s\"` 获取说明。可编辑的事项请按说明逐条汇报进展。",
		instrOneReadShared:    "请处理 %s（由 %s 共享，仅可查看），运行 `curl -sS \"%s\"` 获取说明。",
		instrOneRead:          "请处理 %s（仅可查看），运行 `curl -sS \"%s\"` 获取说明。",
		instrManyRead:         "请处理这 %d 个事项（仅可查看），运行 `curl -sS \"%s\"` 获取说明。",
		kinds:                 map[string]string{"issue": "问题", "idea": "想法", "note": "笔记", "task": "待办"},
		severities:            map[string]string{"critical": "严重", "high": "高", "medium": "中", "low": "低"},
	},
}

// CreateHandoff mints a scoped temporary hand-off token and returns a short instruction pointing to
// GET /h/{token} plus the full Markdown note whose attachment links route through GET /h/{token}/f/{fileID}/{filename}.
func (s *Service) CreateHandoff(ctx context.Context, userID uuid.UUID, in HandoffInput) (*HandoffResult, error) {
	if s.storage == nil {
		return nil, errors.New("cloud storage is not configured on server")
	}
	if s.auth == nil {
		return nil, errors.New("auth service is not configured on server")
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
			rec, err := s.storage.VerifyDownloadAccess(ctx, userID, att.FileID)
			if err != nil {
				if errors.Is(err, storage.ErrFilePending) || errors.Is(err, storage.ErrFileNotFound) {
					return nil, fmt.Errorf("%w: %s", ErrAttachmentsNotReady, att.FileID)
				}
				if errors.Is(err, storage.ErrFileForbidden) {
					return nil, ErrForbidden
				}
				return nil, err
			}
			fname := strings.TrimSpace(att.Filename)
			if fname == "" {
				fname = rec.Filename
			}
			var voiceFilename, voiceContentType string
			if vfid := strings.TrimSpace(att.VoiceFileID); vfid != "" {
				vRec, vErr := s.storage.VerifyDownloadAccess(ctx, userID, vfid)
				if vErr != nil {
					if errors.Is(vErr, storage.ErrFilePending) || errors.Is(vErr, storage.ErrFileNotFound) {
						return nil, fmt.Errorf("%w: %s", ErrAttachmentsNotReady, vfid)
					}
					if errors.Is(vErr, storage.ErrFileForbidden) {
						return nil, ErrForbidden
					}
					return nil, vErr
				}
				voiceFilename = vRec.Filename
				voiceContentType = vRec.ContentType
			}
			resolved = append(resolved, resolvedAttachment{
				Ref:              att,
				Filename:         fname,
				ContentType:      rec.ContentType,
				VoiceFilename:    voiceFilename,
				VoiceContentType: voiceContentType,
			})
		}
		items = append(items, it)
		accessLevels = append(accessLevels, acc)
		attMap[it.ID] = resolved
	}

	lang := auth.NormalizeHandoffLang(in.Lang)
	hid := "H-" + httpx.NewULID()

	outIDs := make([]string, 0, len(items))
	writableMap := make(map[string]bool, len(items))
	anyWritable := false
	anyReadOnly := false
	for idx, it := range items {
		outIDs = append(outIDs, it.ID)
		canWrite := accessLevels[idx].CanWrite() && !isHumanTerminalState(it.State)
		writableMap[it.ID] = canWrite
		if canWrite {
			anyWritable = true
		} else {
			anyReadOnly = true
		}
	}

	tokenTTL := s.handoffTokenTTL
	if tokenTTL <= 0 {
		tokenTTL = 24 * time.Hour
	}
	if in.TokenTTLMinutes > 0 {
		tokenTTL = time.Duration(in.TokenTTLMinutes) * time.Minute
	}
	if tokenTTL < auth.MinHandoffTokenTTL {
		tokenTTL = auth.MinHandoffTokenTTL
	}
	if tokenTTL > auth.MaxHandoffTokenTTL {
		tokenTTL = auth.MaxHandoffTokenTTL
	}

	tokenPlain, info, err := s.auth.CreateHandoffToken(ctx, userID, hid, outIDs, anyWritable, lang, tokenTTL)
	if err != nil {
		return nil, err
	}
	tokenID := info.ID
	tokenExpiresAt := info.ExpiresAt.UTC().Format(time.RFC3339)
	ttlMinutes := int(math.Max(1, math.Round(tokenTTL.Minutes())))

	apiBase := s.effectivePublicBaseURL()
	noteURL := buildHandoffNoteURL(apiBase, tokenPlain)
	for itemID, list := range attMap {
		for i := range list {
			list[i].URL = buildHandoffFileURL(apiBase, tokenPlain, list[i].Ref.FileID, list[i].Filename, list[i].ContentType)
			if vfid := strings.TrimSpace(list[i].Ref.VoiceFileID); vfid != "" {
				list[i].VoiceURL = buildHandoffFileURL(apiBase, tokenPlain, vfid, list[i].VoiceFilename, list[i].VoiceContentType)
			}
		}
		attMap[itemID] = list
	}

	full := renderCloudHandoff(items, attMap, writableMap, lang, userID, handoffAPIInfo{
		BaseURL:        apiBase,
		Token:          tokenPlain,
		TokenExpiresAt: tokenExpiresAt,
		AllowWrite:     anyWritable,
	})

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

	instr := buildCloudHandoffInstruction(items, lang, noteURL, anyWritable, anyReadOnly, userID)

	return &HandoffResult{
		OK:             true,
		ID:             hid,
		URL:            noteURL,
		Instruction:    instr,
		Full:           full,
		Items:          outIDs,
		TTLMinutes:     ttlMinutes,
		ExpiresAt:      tokenExpiresAt,
		APIBaseURL:     apiBase,
		Token:          tokenPlain,
		TokenID:        tokenID,
		TokenExpiresAt: tokenExpiresAt,
		AllowWrite:     anyWritable,
	}, nil
}

func buildHandoffNoteURL(baseURL, token string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	return base + "/h/" + strings.TrimSpace(token)
}

func buildHandoffFileURL(baseURL, token, fileID, filename, contentType string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	safeName := sanitizeHandoffFilename(filename, contentType, fileID)
	return fmt.Sprintf("%s/h/%s/f/%s/%s", base, strings.TrimSpace(token), strings.TrimSpace(fileID), safeName)
}

// sanitizeHandoffFilename produces a shell- and Markdown-safe filename segment ending with an
// extension so `curl -sSLO "<url>"` saves a directly usable file (e.g. `.png`, `.wav`, `.pdf`).
func sanitizeHandoffFilename(filename, contentType, fileID string) string {
	raw := strings.TrimSpace(filename)
	raw = strings.ReplaceAll(raw, "\\", "/")
	base := path.Base(raw)
	if base == "." || base == "/" || base == ".." {
		base = ""
	}

	var ext string
	if idx := strings.LastIndex(base, "."); idx > 0 {
		cand := strings.ToLower(base[idx:])
		if isSafeExt(cand) {
			ext = cand
			base = base[:idx]
		}
	}
	if ext == "" {
		ext = extFromContentType(contentType)
	}

	var stem strings.Builder
	prevDash := false
	for i := 0; i < len(base); i++ {
		c := base[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' {
			if c == '-' && prevDash {
				continue
			}
			stem.WriteByte(c)
			prevDash = (c == '-')
		} else {
			if !prevDash && stem.Len() > 0 {
				stem.WriteByte('-')
				prevDash = true
			}
		}
	}
	cleanStem := strings.Trim(stem.String(), ".-_")
	if cleanStem == "" {
		cleanStem = strings.TrimSpace(fileID)
		if cleanStem == "" {
			cleanStem = "file"
		}
	}
	if len(cleanStem) > 80 {
		cleanStem = strings.TrimRight(cleanStem[:80], ".-_")
		if cleanStem == "" {
			cleanStem = "file"
		}
	}
	return cleanStem + ext
}

func isSafeExt(ext string) bool {
	if len(ext) < 2 || len(ext) > 12 || ext[0] != '.' {
		return false
	}
	for i := 1; i < len(ext); i++ {
		c := ext[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

func extFromContentType(ct string) string {
	ct = strings.ToLower(strings.TrimSpace(strings.Split(ct, ";")[0]))
	switch ct {
	case "image/png":
		return ".png"
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "audio/wav", "audio/x-wav", "audio/wave":
		return ".wav"
	case "audio/mp4", "audio/m4a", "audio/x-m4a":
		return ".m4a"
	case "audio/mpeg":
		return ".mp3"
	case "audio/ogg":
		return ".ogg"
	case "video/mp4":
		return ".mp4"
	case "video/quicktime":
		return ".mov"
	case "video/webm":
		return ".webm"
	case "application/pdf":
		return ".pdf"
	case "text/plain":
		return ".txt"
	case "text/markdown":
		return ".md"
	case "application/json":
		return ".json"
	default:
		return ""
	}
}

func buildCloudHandoffInstruction(items []*Item, lang, noteURL string, anyWritable, anyReadOnly bool, viewerID uuid.UUID) string {
	lang = auth.NormalizeHandoffLang(lang)
	cp := handoffLocale[lang]
	if len(items) == 1 {
		it := items[0]
		code := it.ItemCode
		if code == "" {
			code = it.ID
		}
		if anyWritable {
			return fmt.Sprintf(cp.instrOneWrite, code, noteURL)
		}
		if it.OwnerID != viewerID && strings.TrimSpace(it.OwnerName) != "" {
			return fmt.Sprintf(cp.instrOneReadShared, code, strings.TrimSpace(it.OwnerName), noteURL)
		}
		return fmt.Sprintf(cp.instrOneRead, code, noteURL)
	}
	if anyWritable && anyReadOnly {
		return fmt.Sprintf(cp.instrManyMixed, len(items), noteURL)
	}
	if anyWritable {
		return fmt.Sprintf(cp.instrManyWrite, len(items), noteURL)
	}
	return fmt.Sprintf(cp.instrManyRead, len(items), noteURL)
}

func renderCloudHandoff(items []*Item, attMap map[string][]resolvedAttachment, writableMap map[string]bool, lang string, viewerID uuid.UUID, api handoffAPIInfo) string {
	lang = auth.NormalizeHandoffLang(lang)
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

	exp := strings.TrimSpace(api.TokenExpiresAt)
	if exp == "" {
		exp = "expiry"
	}

	notice := fmt.Sprintf(cp.noticeRead, exp)
	if api.AllowWrite {
		notice = fmt.Sprintf(cp.noticeWrite, exp)
	}

	sections := []string{
		"# " + heading,
		notice,
	}
	if apiBlock := renderHandoffAPISection(items, cp, api); apiBlock != "" {
		sections = append(sections, apiBlock)
	}
	for idx, it := range items {
		markItemReadOnly := false
		if api.AllowWrite && writableMap != nil {
			if canWrite, exists := writableMap[it.ID]; exists && !canWrite {
				markItemReadOnly = true
			}
		}
		sections = append(sections, renderCloudHandoffItem(idx+1, it, attMap[it.ID], lang, !sameProject, viewerID, markItemReadOnly))
	}
	return strings.Join(sections, "\n\n") + "\n"
}

func renderHandoffAPISection(items []*Item, cp handoffCopy, api handoffAPIInfo) string {
	if !api.AllowWrite {
		return ""
	}
	base := strings.TrimRight(strings.TrimSpace(api.BaseURL), "/")
	tok := strings.TrimSpace(api.Token)
	if base == "" && tok == "" {
		return ""
	}
	if tok == "" {
		tok = "<HANDOFF_TOKEN>"
	}
	sampleUID := "<uid>"
	if len(items) == 1 && strings.TrimSpace(items[0].ID) != "" {
		sampleUID = items[0].ID
	}

	var b strings.Builder
	b.WriteString(cp.apiHeading)
	b.WriteString("\n\n")
	fmt.Fprintf(&b, cp.apiHeaderWrite, tok)
	b.WriteString("\n\n")
	fmt.Fprintf(&b, "- %s\n```bash\ncurl -sS -X POST \"%s/api/v1/agent/items/%s/report\" \\\n  -H \"Authorization: Bearer %s\" \\\n  -H \"Content-Type: application/json\" \\\n  -d '{\"status\":\"fixed\",\"note\":\"%s\",\"commit\":\"\",\"pr\":\"\",\"agent\":\"\"}'\n```\n",
		cp.apiReport, base, sampleUID, tok, cp.apiNoteSample)
	fmt.Fprintf(&b, "- %s\n```bash\ncurl -sS -X PATCH \"%s/api/v1/agent/items/%s\" \\\n  -H \"Authorization: Bearer %s\" \\\n  -H \"Content-Type: application/json\" \\\n  -d '{\"body_md\":\"...\",\"expected_version\":1}'\n```",
		cp.apiPatch, base, sampleUID, tok)
	return strings.TrimRight(b.String(), "\n")
}

func renderCloudHandoffItem(n int, it *Item, atts []resolvedAttachment, lang string, showProject bool, viewerID uuid.UUID, markReadOnly bool) string {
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

	var spanText string
	if tMap, ok := it.SourceMeta["time"].(map[string]any); ok {
		sVal, sOK := floatField(tMap["start"])
		eVal, eOK := floatField(tMap["end"])
		if sOK && eOK {
			spanText = fmt.Sprintf("%s–%s", formatMMSS(sVal), formatMMSS(eVal))
		} else if sOK {
			spanText = formatMMSS(sVal)
		}
		if spanText != "" {
			meta = append(meta, fmt.Sprintf("%s %s", cp.span, spanText))
		}
	}
	if markReadOnly {
		meta = append(meta, cp.itemReadOnly)
	}

	parts := []string{
		fmt.Sprintf("## %d. %s · %s", n, code, title),
		strings.Join(meta, " · "),
	}

	quote := strings.TrimSpace(it.Quote)
	if quote != "" {
		lines := strings.Split(quote, "\n")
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

	var voiceLines []string
	var clipLines []string
	var fileLines []string
	var frameParts []string
	frameIdx := 0
	for _, a := range atts {
		attKind := strings.ToLower(strings.TrimSpace(a.Ref.Kind))
		isFrame := attKind == "frame" || (attKind == "" && strings.HasPrefix(strings.ToLower(a.ContentType), "image/"))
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
			note := strings.TrimSpace(a.Ref.Note)
			if note != "" {
				frameLines = append(frameLines, fmt.Sprintf("> %s: %s", cp.shotNote, note))
			}
			if vURL := strings.TrimSpace(a.VoiceURL); vURL != "" {
				vLabel := cp.shotVoiceNoNote
				if note != "" {
					vLabel = cp.shotVoiceWithNote
				}
				frameLines = append(frameLines, fmt.Sprintf("- %s: %s", vLabel, vURL))
			}
			frameParts = append(frameParts, strings.Join(frameLines, "\n"))
		} else if attKind == "voice" {
			name := a.Filename
			if name == "" {
				name = a.Ref.FileID + ".wav"
			}
			// An item has at most one recorded source.voice; any extra kind:"voice" entries
			// (e.g. user-attached audio synced by older clients) belong under Attached files.
			if len(voiceLines) == 0 {
				voiceLines = append(voiceLines, fmt.Sprintf("- `%s`: %s", name, a.URL))
			} else {
				fileLines = append(fileLines, fmt.Sprintf("- `%s`: %s", name, a.URL))
			}
		} else if attKind == "clip" {
			name := a.Filename
			if name == "" {
				name = "clip.mp4"
			}
			clipLines = append(clipLines, fmt.Sprintf("- `%s`: %s", name, a.URL))
		} else {
			name := a.Filename
			if name == "" {
				name = a.Ref.FileID
			}
			fileLines = append(fileLines, fmt.Sprintf("- `%s`: %s", name, a.URL))
		}
	}

	if len(voiceLines) > 0 {
		heading := cp.voiceSectionNoQuote
		if quote != "" {
			heading = cp.voiceSectionWithQuote
		}
		parts = append(parts, fmt.Sprintf("%s\n%s", heading, strings.Join(voiceLines, "\n")))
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

	parts = append(parts, frameParts...)
	if len(clipLines) > 0 {
		clipHead := cp.clipNoSpan
		if spanText != "" {
			clipHead = fmt.Sprintf(cp.clipWithSpan, spanText)
		}
		parts = append(parts, fmt.Sprintf("%s\n%s", clipHead, strings.Join(clipLines, "\n")))
	}
	if len(fileLines) > 0 {
		parts = append(parts, fmt.Sprintf("%s\n%s", cp.filesHeading, strings.Join(fileLines, "\n")))
	}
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
