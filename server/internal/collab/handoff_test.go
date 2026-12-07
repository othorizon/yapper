package collab

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestRenderCloudHandoffZhAndEn(t *testing.T) {
	ownerID := uuid.New()
	viewerID := uuid.New()
	pid := "01JABCDEF0123456789ABCDEFG"
	it := &Item{
		ID:          "01JITEM000123456789ABCDEFG",
		ProjectID:   &pid,
		ProjectName: "Checkout",
		ProjectKey:  "CHK",
		OwnerID:     ownerID,
		OwnerName:   "Alice",
		ItemCode:    "CHK-CDEFG",
		Kind:        "issue",
		State:       "new",
		Title:       "Payment button fails",
		Quote:       "点支付按钮直接报 500",
		Severity:    "high",
		SourceMeta: map[string]any{
			"fields": map[string]any{
				"summary": "Clicking checkout triggers 500 error",
				"steps":   []any{"Open cart", "Click pay"},
			},
		},
	}
	base := "https://yapper.example.com"
	tok := "blt_ho_testtoken123456"
	atts := map[string][]resolvedAttachment{
		it.ID: {
			{
				Ref:         AttachmentRef{FileID: "F1", Kind: "frame", Filename: "shot.png", Caption: "500 banner"},
				Filename:    "shot.png",
				ContentType: "image/png",
				URL:         buildHandoffFileURL(base, tok, "F1", "shot.png", "image/png"),
			},
			{
				Ref:         AttachmentRef{FileID: "F2", Kind: "voice", Filename: "memo.wav"},
				Filename:    "memo.wav",
				ContentType: "audio/wav",
				URL:         buildHandoffFileURL(base, tok, "F2", "memo.wav", "audio/wav"),
			},
			// Second legacy kind:"voice" entry (e.g. user-dropped audio synced by an older client)
			// must fall back to Attached files instead of Voice recording.
			{
				Ref:         AttachmentRef{FileID: "F2B", Kind: "voice", Filename: "legacy-drop.wav"},
				Filename:    "legacy-drop.wav",
				ContentType: "audio/wav",
				URL:         buildHandoffFileURL(base, tok, "F2B", "legacy-drop.wav", "audio/wav"),
			},
			{
				Ref:         AttachmentRef{FileID: "F3", Kind: "file", Filename: "sample-bug.wav"},
				Filename:    "sample-bug.wav",
				ContentType: "audio/wav",
				URL:         buildHandoffFileURL(base, tok, "F3", "sample-bug.wav", "audio/wav"),
			},
		},
	}

	writeAPI := handoffAPIInfo{
		BaseURL:        base,
		Token:          tok,
		TokenExpiresAt: "2026-12-04T12:00:00Z",
		AllowWrite:     true,
	}
	writableMap := map[string]bool{it.ID: true}

	zh := renderCloudHandoff([]*Item{it}, atts, writableMap, "zh", viewerID, writeAPI)
	for _, want := range []string{
		"# Checkout · CHK-CDEFG",
		"> 有效期至 2026-12-04T12:00:00Z。附件链接返回 302 重定向（curl 需加 `-L`）。",
		"来自 Alice",
		"**语音原声**（上方「原话」的原始录音，已转写）",
		"`memo.wav`: https://yapper.example.com/h/blt_ho_testtoken123456/f/F2/memo.wav",
		"**附加文件**\n- `legacy-drop.wav`: https://yapper.example.com/h/blt_ho_testtoken123456/f/F2B/legacy-drop.wav\n- `sample-bug.wav`: https://yapper.example.com/h/blt_ho_testtoken123456/f/F3/sample-bug.wav",
		"![截图 1 — 500 banner](https://yapper.example.com/h/blt_ho_testtoken123456/f/F1/shot.png)",
		"## Agent API",
		"Authorization: Bearer blt_ho_testtoken123456",
		"https://yapper.example.com/api/v1/agent/items/" + it.ID + "/report",
		"PATCH \"https://yapper.example.com/api/v1/agent/items/" + it.ID + "\"",
	} {
		if !strings.Contains(zh, want) {
			t.Fatalf("zh handoff missing %q:\n%s", want, zh)
		}
	}
	for _, forbid := range []string{"items.py", "mark_fixed", "<HANDOFF_TOKEN>", "无需配置 MCP", "不要推送"} {
		if strings.Contains(zh, forbid) {
			t.Fatalf("zh cloud handoff must not contain %q:\n%s", forbid, zh)
		}
	}

	en := renderCloudHandoff([]*Item{it}, atts, writableMap, "en", ownerID, writeAPI)
	for _, want := range []string{
		"# CHK-CDEFG for Checkout",
		"> Valid until 2026-12-04T12:00:00Z. Attachment links return a 302 redirect (use `curl -L`).",
		"**Voice recording** (original audio for \"They said\" above; already transcribed)",
		"`memo.wav`: https://yapper.example.com/h/blt_ho_testtoken123456/f/F2/memo.wav",
		"**Attached files**\n- `legacy-drop.wav`",
		"`sample-bug.wav`: https://yapper.example.com/h/blt_ho_testtoken123456/f/F3/sample-bug.wav",
		"![Frame 1 — 500 banner](https://yapper.example.com/h/blt_ho_testtoken123456/f/F1/shot.png)",
		"## Agent API",
		"https://yapper.example.com/api/v1/agent/items/" + it.ID + "/report",
	} {
		if !strings.Contains(en, want) {
			t.Fatalf("en handoff missing %q:\n%s", want, en)
		}
	}
	for _, forbid := range []string{"shared by", "mark_fixed", "No MCP setup", "Don't push"} {
		if strings.Contains(en, forbid) {
			t.Fatalf("en cloud handoff must not contain %q:\n%s", forbid, en)
		}
	}

	// Read-only handoff omits Agent API block entirely (since /h/{token} already refreshes all links).
	readOnlyAPI := handoffAPIInfo{
		BaseURL:        base,
		Token:          tok,
		TokenExpiresAt: "2026-12-04T12:00:00Z",
		AllowWrite:     false,
	}
	zhRO := renderCloudHandoff([]*Item{it}, atts, map[string]bool{it.ID: false}, "zh", viewerID, readOnlyAPI)
	if !strings.Contains(zhRO, "> 仅可查看，有效期至 2026-12-04T12:00:00Z。") {
		t.Fatalf("zh read-only handoff missing read-only header:\n%s", zhRO)
	}
	if strings.Contains(zhRO, "## Agent API") || strings.Contains(zhRO, "/report") || strings.Contains(zhRO, "PATCH") {
		t.Fatalf("zh read-only handoff must not include Agent API or write endpoints:\n%s", zhRO)
	}

	enRO := renderCloudHandoff([]*Item{it}, atts, map[string]bool{it.ID: false}, "en", viewerID, readOnlyAPI)
	if !strings.Contains(enRO, "> View only. Valid until 2026-12-04T12:00:00Z.") {
		t.Fatalf("en read-only handoff missing read-only header:\n%s", enRO)
	}
	if strings.Contains(enRO, "## Agent API") || strings.Contains(enRO, "/report") || strings.Contains(enRO, "PATCH") {
		t.Fatalf("en read-only handoff must not include Agent API or write endpoints:\n%s", enRO)
	}

	// Mixed writable + read-only handoff annotates only the read-only item.
	roItem := &Item{
		ID:        "01JITEMRO00000000000000002",
		OwnerID:   ownerID,
		OwnerName: "Alice",
		ItemCode:  "CHK-RO002",
		Kind:      "note",
		State:     "new",
		Title:     "Reference spec",
	}
	mixedZh := renderCloudHandoff([]*Item{it, roItem}, atts, map[string]bool{it.ID: true, roItem.ID: false}, "zh", viewerID, writeAPI)
	if !strings.Contains(mixedZh, "uid "+roItem.ID+" · 笔记 · 来自 Alice · 仅可查看") {
		t.Fatalf("expected view-only annotation on read-only item in mixed zh handoff:\n%s", mixedZh)
	}
	if strings.Contains(mixedZh, "uid "+it.ID+" · 问题 · 高 · 来自 Alice · 仅可查看") {
		t.Fatalf("writable item must not carry view-only annotation:\n%s", mixedZh)
	}
	mixedEn := renderCloudHandoff([]*Item{it, roItem}, atts, map[string]bool{it.ID: true, roItem.ID: false}, "en", viewerID, writeAPI)
	if !strings.Contains(mixedEn, "uid "+roItem.ID+" · note · shared by Alice · view only") {
		t.Fatalf("expected view-only annotation on read-only item in mixed en handoff:\n%s", mixedEn)
	}
}

func TestRenderCloudHandoffVoiceWithoutQuote(t *testing.T) {
	ownerID := uuid.New()
	it := &Item{
		ID:       "01JVOICEONLY00000000000001",
		OwnerID:  ownerID,
		ItemCode: "IN-0001",
		Kind:     "note",
		State:    "new",
		Title:    "Voice note 10:15",
		Quote:    "",
	}
	atts := map[string][]resolvedAttachment{
		it.ID: {
			{
				Ref:         AttachmentRef{FileID: "FV1", Kind: "voice", Filename: "001.wav"},
				Filename:    "001.wav",
				ContentType: "audio/wav",
				URL:         "https://yapper.example.com/h/blt_ho_v/f/FV1/001.wav",
			},
		},
	}
	api := handoffAPIInfo{
		BaseURL:        "https://yapper.example.com",
		Token:          "blt_ho_v",
		TokenExpiresAt: "2026-12-05T12:00:00Z",
		AllowWrite:     true,
	}
	zh := renderCloudHandoff([]*Item{it}, atts, map[string]bool{it.ID: true}, "zh", ownerID, api)
	if !strings.Contains(zh, "**语音原声**（未转写）") {
		t.Fatalf("expected untranscribed voice label in zh:\n%s", zh)
	}
	en := renderCloudHandoff([]*Item{it}, atts, map[string]bool{it.ID: true}, "en", ownerID, api)
	if !strings.Contains(en, "**Voice recording** (not transcribed)") {
		t.Fatalf("expected untranscribed voice label in en:\n%s", en)
	}
}

func TestRenderCloudHandoffClipAndTimeAndPrivacySanitize(t *testing.T) {
	ownerID := uuid.New()
	viewerID := uuid.New()
	it := &Item{
		ID:          "01JITEM000999999999ABCDEFG",
		OwnerID:     ownerID,
		OwnerName:   "Alice",
		ItemCode:    "IN-CDEFG",
		Kind:        "issue",
		State:       "todo",
		Permission:  "read",
		Title:       "Broken drawer animation",
		SourceMeta: map[string]any{
			"session_id":           "20261204-101010",
			"source_video_file_id": "uf_private_full_recording",
			"time":                 map[string]any{"start": 12.0, "end": 35.0},
		},
	}
	atts := map[string][]resolvedAttachment{
		it.ID: {
			{
				Ref:         AttachmentRef{FileID: "FCLIP", Kind: "clip", Filename: "clip.mp4"},
				Filename:    "clip.mp4",
				ContentType: "video/mp4",
				URL:         "https://yapper.example.com/h/blt_ho_cliptest123456/f/FCLIP/clip.mp4",
			},
		},
	}

	apiInfo := handoffAPIInfo{
		BaseURL:        "https://yapper.example.com",
		Token:          "blt_ho_cliptest123456",
		TokenExpiresAt: "2026-12-05T12:00:00Z",
		AllowWrite:     true,
	}

	zh := renderCloudHandoff([]*Item{it}, atts, map[string]bool{it.ID: true}, "zh", viewerID, apiInfo)
	for _, want := range []string{
		"录屏区间 0:12–0:35",
		"**视频片段**（录屏 0:12–0:35）",
		"`clip.mp4`: https://yapper.example.com/h/blt_ho_cliptest123456/f/FCLIP/clip.mp4",
	} {
		if !strings.Contains(zh, want) {
			t.Fatalf("zh clip handoff missing %q:\n%s", want, zh)
		}
	}
	en := renderCloudHandoff([]*Item{it}, atts, map[string]bool{it.ID: true}, "en", ownerID, apiInfo)
	for _, want := range []string{
		"Recording span 0:12–0:35",
		"**Video clip** (recording 0:12–0:35)",
		"`clip.mp4`: https://yapper.example.com/h/blt_ho_cliptest123456/f/FCLIP/clip.mp4",
	} {
		if !strings.Contains(en, want) {
			t.Fatalf("en clip handoff missing %q:\n%s", want, en)
		}
	}

	// Non-owner must never receive source_video_file_id.
	sanitizeItemForViewer(it)
	if _, exists := it.SourceMeta["source_video_file_id"]; exists {
		t.Fatalf("expected source_video_file_id to be stripped for non-owner")
	}

	// Owner keeps source_video_file_id.
	ownerIt := &Item{
		Permission: "owner",
		SourceMeta: map[string]any{"source_video_file_id": "uf_private_full_recording"},
	}
	sanitizeItemForViewer(ownerIt)
	if ownerIt.SourceMeta["source_video_file_id"] != "uf_private_full_recording" {
		t.Fatalf("expected owner to retain source_video_file_id")
	}
}

func TestRenderCloudHandoffIncludesFrameNoteAndVoice(t *testing.T) {
	ownerID := uuid.New()
	it := &Item{
		ID:         "01JSHOTVOICE00000000000001",
		OwnerID:    ownerID,
		ItemCode:   "YP-42",
		Kind:       "issue",
		State:      "todo",
		Permission: "owner",
		Title:      "Low contrast Save button",
	}
	atts := map[string][]resolvedAttachment{
		it.ID: {
			{
				Ref: AttachmentRef{
					FileID:      "FSHOT1",
					Kind:        "frame",
					Filename:    "1.marked.png",
					TimeSec:     14.0,
					Text:        "保存后未关闭",
					Note:        "这个保存按钮在深色模式下几乎看不清",
					VoiceFileID: "FVOICE1",
				},
				Filename:      "1.marked.png",
				ContentType:   "image/png",
				URL:           "https://yapper.example.com/h/blt_ho_sv/f/FSHOT1/1.marked.png",
				VoiceURL:      "https://yapper.example.com/h/blt_ho_sv/f/FVOICE1/voice-1.wav",
				VoiceFilename: "voice-1.wav",
			},
			{
				Ref: AttachmentRef{
					FileID:      "FSHOT2",
					Kind:        "frame",
					Filename:    "2.png",
					TimeSec:     25.0,
					VoiceFileID: "FVOICE2",
				},
				Filename:      "2.png",
				ContentType:   "image/png",
				URL:           "https://yapper.example.com/h/blt_ho_sv/f/FSHOT2/2.png",
				VoiceURL:      "https://yapper.example.com/h/blt_ho_sv/f/FVOICE2/voice-2.wav",
				VoiceFilename: "voice-2.wav",
			},
		},
	}
	apiInfo := handoffAPIInfo{
		BaseURL:        "https://yapper.example.com",
		Token:          "blt_ho_sv",
		TokenExpiresAt: "2026-12-05T12:00:00Z",
		AllowWrite:     true,
	}

	zh := renderCloudHandoff([]*Item{it}, atts, map[string]bool{it.ID: true}, "zh", ownerID, apiInfo)
	for _, want := range []string{
		"![截图 1 · 0:14](https://yapper.example.com/h/blt_ho_sv/f/FSHOT1/1.marked.png)",
		"- 文字备注: 保存后未关闭",
		"> 截图备注: 这个保存按钮在深色模式下几乎看不清",
		"- 截图语音（上方截图备注的原始录音，已转写）: https://yapper.example.com/h/blt_ho_sv/f/FVOICE1/voice-1.wav",
		"![截图 2 · 0:25](https://yapper.example.com/h/blt_ho_sv/f/FSHOT2/2.png)",
		"- 截图语音（未转写）: https://yapper.example.com/h/blt_ho_sv/f/FVOICE2/voice-2.wav",
	} {
		if !strings.Contains(zh, want) {
			t.Fatalf("zh frame note handoff missing %q:\n%s", want, zh)
		}
	}

	en := renderCloudHandoff([]*Item{it}, atts, map[string]bool{it.ID: true}, "en", ownerID, apiInfo)
	for _, want := range []string{
		"![Frame 1 · 0:14](https://yapper.example.com/h/blt_ho_sv/f/FSHOT1/1.marked.png)",
		"- Typed note: 保存后未关闭",
		"> Screenshot note: 这个保存按钮在深色模式下几乎看不清",
		"- Screenshot voice (original audio for the screenshot note above; already transcribed): https://yapper.example.com/h/blt_ho_sv/f/FVOICE1/voice-1.wav",
		"- Screenshot voice (not transcribed): https://yapper.example.com/h/blt_ho_sv/f/FVOICE2/voice-2.wav",
	} {
		if !strings.Contains(en, want) {
			t.Fatalf("en frame note handoff missing %q:\n%s", want, en)
		}
	}
}

func TestBuildCloudHandoffInstruction(t *testing.T) {
	ownerID := uuid.New()
	viewerID := uuid.New()
	it := &Item{ID: "01J1", ItemCode: "BA-12", OwnerID: ownerID, OwnerName: "Alice"}
	it2 := &Item{ID: "01J2", ItemCode: "BA-13", OwnerID: ownerID, OwnerName: "Alice"}
	noteURL := "https://yapper.example.com/h/blt_ho_abc123"

	zhOneWrite := buildCloudHandoffInstruction([]*Item{it}, "zh", noteURL, true, false, ownerID)
	wantZhOneWrite := `请处理 BA-12，运行 ` + "`curl -sS \"" + noteURL + "\"`" + ` 获取说明。开始和完成后请按说明汇报进展。`
	if zhOneWrite != wantZhOneWrite {
		t.Fatalf("zhOneWrite = %q, want %q", zhOneWrite, wantZhOneWrite)
	}

	enOneWrite := buildCloudHandoffInstruction([]*Item{it}, "en", noteURL, true, false, ownerID)
	wantEnOneWrite := `Please handle BA-12. Run ` + "`curl -sS \"" + noteURL + "\"`" + ` to read the note. Report progress when you start and when you finish as described in the note.`
	if enOneWrite != wantEnOneWrite {
		t.Fatalf("enOneWrite = %q, want %q", enOneWrite, wantEnOneWrite)
	}

	zhManyMixed := buildCloudHandoffInstruction([]*Item{it, it2}, "zh", noteURL, true, true, viewerID)
	if !strings.Contains(zhManyMixed, "可编辑的事项请按说明逐条汇报进展。") {
		t.Fatalf("unexpected zhManyMixed: %s", zhManyMixed)
	}
	enManyMixed := buildCloudHandoffInstruction([]*Item{it, it2}, "en", noteURL, true, true, viewerID)
	if !strings.Contains(enManyMixed, "Report progress on each writable item as described in the note.") {
		t.Fatalf("unexpected enManyMixed: %s", enManyMixed)
	}

	zhOneReadShared := buildCloudHandoffInstruction([]*Item{it}, "zh", noteURL, false, true, viewerID)
	if zhOneReadShared != `请处理 BA-12（由 Alice 共享，仅可查看），运行 `+"`curl -sS \""+noteURL+"\"`"+` 获取说明。` {
		t.Fatalf("unexpected zhOneReadShared: %s", zhOneReadShared)
	}

	enOneReadShared := buildCloudHandoffInstruction([]*Item{it}, "en", noteURL, false, true, viewerID)
	if enOneReadShared != `Please handle BA-12 (shared by Alice, view only). Run `+"`curl -sS \""+noteURL+"\"`"+` to read the note.` {
		t.Fatalf("unexpected enOneReadShared: %s", enOneReadShared)
	}

	zhManyRead := buildCloudHandoffInstruction([]*Item{it, it2}, "zh", noteURL, false, true, viewerID)
	if zhManyRead != `请处理这 2 个事项（仅可查看），运行 `+"`curl -sS \""+noteURL+"\"`"+` 获取说明。` {
		t.Fatalf("unexpected zhManyRead: %s", zhManyRead)
	}
}

func TestSanitizeHandoffFilenameAndScopeHelpers(t *testing.T) {
	cases := []struct {
		name, ct, id, want string
	}{
		{"shot.png", "image/png", "F1", "shot.png"},
		{"1.marked.png", "image/png", "F2", "1.marked.png"},
		{"voice-20261206-1032.wav", "audio/wav", "F3", "voice-20261206-1032.wav"},
		{"my shot (1).png", "image/png", "F4", "my-shot-1.png"},
		{"产品需求.pdf", "application/pdf", "F5", "F5.pdf"},
		{"", "audio/wav", "F6", "F6.wav"},
		{"../../etc/passwd", "text/plain", "F7", "passwd.txt"},
		{`C:\Users\alice\clip 01.MP4`, "video/mp4", "F8", "clip-01.mp4"},
	}
	for _, tc := range cases {
		got := sanitizeHandoffFilename(tc.name, tc.ct, tc.id)
		if got != tc.want {
			t.Fatalf("sanitizeHandoffFilename(%q, %q, %q) = %q, want %q", tc.name, tc.ct, tc.id, got, tc.want)
		}
	}

	it := &Item{
		ID: "01J1",
		Attachments: []AttachmentRef{
			{FileID: "FSHOT", Kind: "frame", VoiceFileID: "FVOICE"},
			{FileID: "FPDF", Kind: "file"},
		},
		SourceMeta: map[string]any{
			"source_video_file_id": "FPRIVATE_VIDEO",
		},
	}
	if !itemContainsFileID(it, "FSHOT") || !itemContainsFileID(it, "FVOICE") || !itemContainsFileID(it, "FPDF") {
		t.Fatalf("expected item attachments and voice_file_id to be in scope")
	}
	if itemContainsFileID(it, "FPRIVATE_VIDEO") || itemContainsFileID(it, "FOTHER") || itemContainsFileID(it, "") {
		t.Fatalf("private recording or unrelated file must not be in attachment scope")
	}

	// Security headers middleware sets no-store, no-referrer, nosniff, and sandbox CSP on redirects and errors too.
	h := handoffSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://oss.example.com/signed", http.StatusFound)
	}))
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/h/blt_ho_test/f/F1/shot.png", nil)
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusFound {
		t.Fatalf("expected 302, got %d", rr.Code)
	}
	for k, want := range map[string]string{
		"Cache-Control":           "no-store",
		"Referrer-Policy":         "no-referrer",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "default-src 'none'; sandbox",
	} {
		if got := rr.Header().Get(k); got != want {
			t.Fatalf("expected %s=%q, got %q", k, want, got)
		}
	}
}
