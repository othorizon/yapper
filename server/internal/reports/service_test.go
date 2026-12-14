package reports

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/blurt/team-server/internal/memory"
)

func TestDayBoundsAsiaShanghai(t *testing.T) {
	svc := NewService(nil, nil, nil, nil, Options{Timezone: "Asia/Shanghai", FinalizeHour: 2}, nil)
	start, end, err := svc.dayBounds("2026-12-04")
	if err != nil {
		t.Fatalf("dayBounds failed: %v", err)
	}
	// 2026-12-04 00:00:00 +0800 == 2026-12-03 16:00:00 UTC
	if start.Format("2006-01-02T15:04:05Z") != "2026-12-03T16:00:00Z" {
		t.Fatalf("unexpected start UTC: %s", start.Format("2006-01-02T15:04:05Z"))
	}
	if end.Sub(start).Hours() != 24 {
		t.Fatalf("expected 24h span, got %v", end.Sub(start))
	}
}

func TestADayClosesAtTheFinalizeHourOfTheNextDay(t *testing.T) {
	svc := NewService(nil, nil, nil, nil, Options{Timezone: "Asia/Shanghai", FinalizeHour: 2}, nil)
	loc, _ := time.LoadLocation("Asia/Shanghai")
	cases := []struct {
		at   string
		want bool
	}{
		{"2026-12-04 23:59", false},
		{"2026-12-05 01:59", false},
		{"2026-12-05 02:00", true},
		{"2026-12-07 09:00", true},
	}
	for _, c := range cases {
		at, _ := time.ParseInLocation("2006-01-02 15:04", c.at, loc)
		if got := svc.closedAt("2026-12-04", at); got != c.want {
			t.Fatalf("closedAt(2026-12-04, %s) = %v, want %v", c.at, got, c.want)
		}
	}
}

func TestAllOverviewDegraded(t *testing.T) {
	dbErr := errors.New("connection refused")
	deg1 := fmt.Errorf("project p1: %w: timeout", ErrOverviewDegraded)
	deg2 := fmt.Errorf("project p2: %w", fmt.Errorf("%w: 503", ErrOverviewDegraded))

	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"direct", ErrOverviewDegraded, true},
		{"wrapped", deg1, true},
		{"joined_all_degraded", errors.Join(deg1, deg2), true},
		{"joined_mixed_db_err", errors.Join(deg1, fmt.Errorf("project p3: %w", dbErr)), false},
		{"only_db_err", dbErr, false},
	}
	for _, tc := range cases {
		if got := allOverviewDegraded(tc.err); got != tc.want {
			t.Errorf("%s: allOverviewDegraded(%v) = %v, want %v", tc.name, tc.err, got, tc.want)
		}
	}
}

func TestCitableSignatureNormalizesWhitespace(t *testing.T) {
	a := citableSignature("  Gateway   今天有进展 \n", []ProgressEntry{
		{Text: "修复  PROJ-1\t超时", HistoryContext: "延续  2026-06-01 "},
	})
	b := citableSignature("Gateway 今天有进展", []ProgressEntry{
		{Text: "修复 PROJ-1 超时", HistoryContext: "延续 2026-06-01"},
	})
	if a != b {
		t.Fatalf("whitespace-only drift should keep same citableSignature:\n%q\nvs\n%q", a, b)
	}
	c := citableSignature("Gateway 今天有进展", []ProgressEntry{
		{Text: "修复 PROJ-2 重试", HistoryContext: "延续 2026-06-01"},
	})
	if a == c {
		t.Fatalf("semantic highlight change must produce a different citableSignature")
	}
}

func TestNormalizeOverviewContentHidesSentinel(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"whitespace", "   \n\t ", ""},
		{"exact_marker", OverviewInsufficientMarker, ""},
		{"backtick_wrapped", "`[[NO_OVERVIEW]]`", ""},
		{"fenced_with_newline", "```\n[[NO_OVERVIEW]]\n```", ""},
		{"short_heading_plus_marker", "## 项目全景\n\n[[NO_OVERVIEW]]", ""},
		{"lowercase_marker", "[[no_overview]]", ""},
		{"real_overview_preserved", "## 项目大方向概述\n\n核心主线稳步推进。", "## 项目大方向概述\n\n核心主线稳步推进。"},
	}
	for _, tc := range cases {
		if got := normalizeOverviewContent(tc.in); got != tc.want {
			t.Errorf("%s: normalizeOverviewContent(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestOverviewModelNeedsSyncAndPromptContract(t *testing.T) {
	desired := overviewMentalModelRequest("p1", "Lookee")
	if !desired.Trigger.ExcludeMentalModels || desired.Trigger.Mode != "delta" || desired.Trigger.RefreshAfterConsolidation {
		t.Fatalf("unexpected overview trigger: %+v", desired.Trigger)
	}
	for _, mustContain := range []string{"项目大方向概述", "风险预警", "规划建议", OverviewInsufficientMarker} {
		if !strings.Contains(desired.SourceQuery, mustContain) {
			t.Fatalf("overviewSourceQuery missing %q", mustContain)
		}
	}

	tr := desired.Trigger
	same := &memory.MentalModel{
		ID:          desired.ID,
		Name:        desired.Name,
		SourceQuery: desired.SourceQuery,
		Tags:        desired.Tags,
		MaxTokens:   desired.MaxTokens,
		Trigger:     &tr,
	}
	if overviewModelNeedsSync(same, desired) {
		t.Fatalf("identical mental model should not need sync")
	}

	staleQuery := *same
	staleQuery.SourceQuery = "旧版流水账提示词"
	if !overviewModelNeedsSync(&staleQuery, desired) {
		t.Fatalf("drifted source_query must trigger sync")
	}

	renamed := *same
	renamed.Name = "OldName · 项目全景"
	if !overviewModelNeedsSync(&renamed, desired) {
		t.Fatalf("renamed project must trigger sync")
	}

	oldTrigger := memory.MentalModelTrigger{Mode: "delta", RefreshAfterConsolidation: false, ExcludeMentalModels: false}
	staleTrigger := *same
	staleTrigger.Trigger = &oldTrigger
	if !overviewModelNeedsSync(&staleTrigger, desired) {
		t.Fatalf("trigger without exclude_mental_models must trigger sync")
	}
}
