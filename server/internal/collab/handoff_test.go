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

	zh := renderCloudHandoff([]*Item{it}, atts, "zh", "2026-12-03T12:00:00Z", viewerID)
	for _, want := range []string{
		"# Checkout · CHK-CDEFG",
		"链接有效期提示",
		"来自 Alice",
		"![截图 1 — 500 banner](https://oss.example.com/get/F1?sig=1)",
		"`memo.wav`: https://oss.example.com/get/F2?sig=2",
		"mark_fixed",
	} {
		if !strings.Contains(zh, want) {
			t.Fatalf("zh handoff missing %q:\n%s", want, zh)
		}
	}
	if strings.Contains(zh, "items.py") {
		t.Fatalf("cloud handoff must not contain local items.py path:\n%s", zh)
	}

	en := renderCloudHandoff([]*Item{it}, atts, "en", "2026-12-03T12:00:00Z", ownerID)
	for _, want := range []string{
		"# CHK-CDEFG for Checkout",
		"Link expiry",
		"![Frame 1 — 500 banner](https://oss.example.com/get/F1?sig=1)",
		"`memo.wav`: https://oss.example.com/get/F2?sig=2",
	} {
		if !strings.Contains(en, want) {
			t.Fatalf("en handoff missing %q:\n%s", want, en)
		}
	}
	if strings.Contains(en, "shared by") {
		t.Fatalf("owner viewing own item should not say shared by:\n%s", en)
	}
}
