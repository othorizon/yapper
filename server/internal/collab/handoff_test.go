package collab

import (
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
	atts := map[string][]resolvedAttachment{
		it.ID: {
			{
				Ref:         AttachmentRef{FileID: "F1", Kind: "frame", Filename: "shot.png", Caption: "500 banner"},
				Filename:    "shot.png",
				ContentType: "image/png",
				URL:         "https://oss.example.com/get/F1?sig=1",
			},
			{
				Ref:         AttachmentRef{FileID: "F2", Kind: "voice", Filename: "memo.wav"},
				Filename:    "memo.wav",
				ContentType: "audio/wav",
				URL:         "https://oss.example.com/get/F2?sig=2",
			},
		},
	}

	writeAPI := handoffAPIInfo{
		BaseURL:        "https://yapper.example.com",
		Token:          "blt_ho_testtoken123456",
		TokenExpiresAt: "2026-12-04T12:00:00Z",
		AllowWrite:     true,
	}

	zh := renderCloudHandoff([]*Item{it}, atts, "zh", "2026-12-03T12:00:00Z", viewerID, writeAPI)
	for _, want := range []string{
		"# Checkout · CHK-CDEFG",
		"链接有效期",
		"来自 Alice",
		"![截图 1 — 500 banner](https://oss.example.com/get/F1?sig=1)",
		"`memo.wav`: https://oss.example.com/get/F2?sig=2",
		"## Agent API",
		"Authorization: Bearer blt_ho_testtoken123456",
		"GET https://yapper.example.com/api/v1/agent/handoff",
		"https://yapper.example.com/api/v1/agent/items/" + it.ID + "/report",
		"PATCH \"https://yapper.example.com/api/v1/agent/items/" + it.ID + "\"",
	} {
		if !strings.Contains(zh, want) {
			t.Fatalf("zh handoff missing %q:\n%s", want, zh)
		}
	}
	for _, forbid := range []string{"items.py", "mark_fixed"} {
		if strings.Contains(zh, forbid) {
			t.Fatalf("zh cloud handoff must not contain %q:\n%s", forbid, zh)
		}
	}

	en := renderCloudHandoff([]*Item{it}, atts, "en", "2026-12-03T12:00:00Z", ownerID, writeAPI)
	for _, want := range []string{
		"# CHK-CDEFG for Checkout",
		"Link expiry",
		"![Frame 1 — 500 banner](https://oss.example.com/get/F1?sig=1)",
		"`memo.wav`: https://oss.example.com/get/F2?sig=2",
		"## Agent API",
		"No MCP setup is required.",
		"https://yapper.example.com/api/v1/agent/items/" + it.ID + "/report",
	} {
		if !strings.Contains(en, want) {
			t.Fatalf("en handoff missing %q:\n%s", want, en)
		}
	}
	for _, forbid := range []string{"shared by", "mark_fixed"} {
		if strings.Contains(en, forbid) {
			t.Fatalf("en cloud handoff must not contain %q:\n%s", forbid, en)
		}
	}

	readOnlyAPI := handoffAPIInfo{
		BaseURL:        "https://yapper.example.com",
		Token:          "<HANDOFF_TOKEN>",
		TokenExpiresAt: "2026-12-04T12:00:00Z",
		AllowWrite:     false,
	}
	zhRO := renderCloudHandoff([]*Item{it}, atts, "zh", "2026-12-03T12:00:00Z", viewerID, readOnlyAPI)
	if !strings.Contains(zhRO, "仅可查看") || !strings.Contains(zhRO, "GET https://yapper.example.com/api/v1/agent/handoff") {
		t.Fatalf("zh read-only handoff missing read-only guidance:\n%s", zhRO)
	}
	if strings.Contains(zhRO, "/report") || strings.Contains(zhRO, "PATCH") {
		t.Fatalf("zh read-only handoff must not include write endpoints:\n%s", zhRO)
	}

	enRO := renderCloudHandoff([]*Item{it}, atts, "en", "2026-12-03T12:00:00Z", viewerID, readOnlyAPI)
	if !strings.Contains(enRO, "View only.") || !strings.Contains(enRO, "GET https://yapper.example.com/api/v1/agent/handoff") {
		t.Fatalf("en read-only handoff missing read-only guidance:\n%s", enRO)
	}
	if strings.Contains(enRO, "/report") || strings.Contains(enRO, "PATCH") {
		t.Fatalf("en read-only handoff must not include write endpoints:\n%s", enRO)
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
				URL:         "https://oss.example.com/get/FCLIP?sig=1",
			},
		},
	}

	apiInfo := handoffAPIInfo{
		BaseURL:        "https://yapper.example.com",
		Token:          "blt_ho_cliptest123456",
		TokenExpiresAt: "2026-12-05T12:00:00Z",
		AllowWrite:     true,
	}

	zh := renderCloudHandoff([]*Item{it}, atts, "zh", "2026-12-04T12:00:00Z", viewerID, apiInfo)
	for _, want := range []string{"录屏区间 0:12–0:35", "**视频片段**", "`clip.mp4`: https://oss.example.com/get/FCLIP?sig=1"} {
		if !strings.Contains(zh, want) {
			t.Fatalf("zh clip handoff missing %q:\n%s", want, zh)
		}
	}
	en := renderCloudHandoff([]*Item{it}, atts, "en", "2026-12-04T12:00:00Z", ownerID, apiInfo)
	for _, want := range []string{"Recording span 0:12–0:35", "**Video clip**", "`clip.mp4`: https://oss.example.com/get/FCLIP?sig=1"} {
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
				URL:           "https://oss.example.com/get/FSHOT1?sig=1",
				VoiceURL:      "https://oss.example.com/get/FVOICE1?sig=2",
				VoiceFilename: "voice-1.wav",
			},
		},
	}
	apiInfo := handoffAPIInfo{
		BaseURL:        "https://yapper.example.com",
		Token:          "blt_ho_shotvoice123456",
		TokenExpiresAt: "2026-12-05T12:00:00Z",
		AllowWrite:     true,
	}

	zh := renderCloudHandoff([]*Item{it}, atts, "zh", "2026-12-04T12:00:00Z", ownerID, apiInfo)
	for _, want := range []string{
		"![截图 1 · 0:14](https://oss.example.com/get/FSHOT1?sig=1)",
		"- 文字备注: 保存后未关闭",
		"> 截图备注: 这个保存按钮在深色模式下几乎看不清",
		"- 语音备注: https://oss.example.com/get/FVOICE1?sig=2",
	} {
		if !strings.Contains(zh, want) {
			t.Fatalf("zh frame note handoff missing %q:\n%s", want, zh)
		}
	}

	en := renderCloudHandoff([]*Item{it}, atts, "en", "2026-12-04T12:00:00Z", ownerID, apiInfo)
	for _, want := range []string{
		"![Frame 1 · 0:14](https://oss.example.com/get/FSHOT1?sig=1)",
		"- Typed note: 保存后未关闭",
		"> Screenshot note: 这个保存按钮在深色模式下几乎看不清",
		"- Voice note: https://oss.example.com/get/FVOICE1?sig=2",
	} {
		if !strings.Contains(en, want) {
			t.Fatalf("en frame note handoff missing %q:\n%s", want, en)
		}
	}
}
