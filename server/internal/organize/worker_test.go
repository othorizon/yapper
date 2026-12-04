package organize

import (
	"strings"
	"testing"
)

func TestBuildOrganizePromptSplitModes(t *testing.T) {
	f := false
	singlePrompt := buildOrganizePrompt(JobInput{
		JobType:    "recording",
		SplitItems: &f,
		Transcript: "First bug then second note",
	}, nil)
	if !strings.Contains(singlePrompt, "single-item") {
		t.Fatalf("expected single-item instruction in prompt, got:\n%s", singlePrompt)
	}

	tr := true
	splitPrompt := buildOrganizePrompt(JobInput{
		JobType:    "recording",
		SplitItems: &tr,
		Transcript: "First bug then second note",
	}, nil)
	if !strings.Contains(splitPrompt, "split-items") {
		t.Fatalf("expected split-items instruction in prompt, got:\n%s", splitPrompt)
	}
}

func TestCoalesceSingleItem(t *testing.T) {
	items := []organizedDraftItem{
		{
			Title:         "Primary issue",
			Kind:          "issue",
			BodyMD:        "First details",
			Quote:         "first quote",
			Time:          &TimeRange{Start: 10.0, End: 25.0},
			AttachFileIDs: []string{"F1", "F2"},
		},
		{
			Title:         "Follow-up detail",
			Kind:          "note",
			BodyMD:        "Second details",
			Quote:         "second quote",
			Time:          &TimeRange{Start: 22.0, End: 48.5},
			AttachFileIDs: []string{"F2", "F3"},
		},
	}
	merged := coalesceSingleItem(items)
	if len(merged) != 1 {
		t.Fatalf("expected 1 merged item, got %d", len(merged))
	}
	got := merged[0]
	if got.Title != "Primary issue" {
		t.Fatalf("unexpected title: %q", got.Title)
	}
	if !strings.Contains(got.BodyMD, "First details") || !strings.Contains(got.BodyMD, "Second details") {
		t.Fatalf("merged body missing details: %q", got.BodyMD)
	}
	if got.Time == nil || got.Time.Start != 10.0 || got.Time.End != 48.5 {
		t.Fatalf("unexpected merged time: %+v", got.Time)
	}
	if len(got.AttachFileIDs) != 3 {
		t.Fatalf("expected 3 deduplicated attachments, got %v", got.AttachFileIDs)
	}
}
