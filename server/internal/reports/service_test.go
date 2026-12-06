package reports

import (
	"errors"
	"fmt"
	"testing"
	"time"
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
