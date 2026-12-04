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
