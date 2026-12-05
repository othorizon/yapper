package reports

import (
	"strings"
	"testing"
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

func TestRenderDeterministicMarkdownAndMemberFilter(t *testing.T) {
	sec := ReportSections{
		Completed: []ReportEntry{
			{Text: "[YP-1] 修复上传超时", AuthorID: "u1", AuthorName: "Alice", ProjectName: "Core", Timestamp: "14:20"},
			{Text: "[YP-2] 更新文档", AuthorID: "u2", AuthorName: "Bob", ProjectName: "Core", Timestamp: "15:10"},
		},
		Risks: []ReportEntry{
			{Text: "OSS 网关偶发超时", AuthorID: "u1", AuthorName: "Alice", Timestamp: "16:00"},
		},
	}
	md := RenderDeterministicMarkdown("2026-12-04", "团队", sec)
	if !strings.Contains(md, "核心完成与交付") || !strings.Contains(md, "[YP-1]") || !strings.Contains(md, "Alice（2 条）") {
		t.Fatalf("unexpected rendered markdown:\n%s", md)
	}
	onlyU1 := filterSectionsByMember(sec, "u1")
	if len(onlyU1.Completed) != 1 || onlyU1.Completed[0].AuthorID != "u1" {
		t.Fatalf("member filter leaked other author: %+v", onlyU1)
	}
}
