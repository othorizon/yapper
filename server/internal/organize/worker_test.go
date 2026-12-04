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

func TestRecordingKeepsFrameRemarksAndOnlySubmittedFiles(t *testing.T) {
	in := JobInput{
		JobType:     "recording",
		Cards:       []CardInput{{MarkedID: "marked", FileID: "plain", Text: "typed", Said: "spoken", VoiceID: "audio", TimeSec: 3.2}},
		Keyframes:   []KeyframeInput{{FileID: "screen", TimeSec: 12.5}},
		VideoFileID: "original",
	}
	got := draftAttachments(in, organizedDraftItem{AttachFileIDs: []string{"original", "foreign"}, Time: &TimeRange{Start: 3, End: 4}}, false)
	if len(got) != 1 || got[0].FileID != "marked" || got[0].Text != "typed" || got[0].Note != "spoken" || got[0].VoiceFileID != "audio" || got[0].TimeSec != 3.2 {
		t.Fatalf("unexpected recording attachments: %+v", got)
	}
	got = draftAttachments(in, organizedDraftItem{}, true)
	if len(got) != 2 || got[1].FileID != "screen" || got[1].TimeSec != 12.5 {
		t.Fatalf("unexpected single-item recording: %+v", got)
	}
}
