package reports

import (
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
