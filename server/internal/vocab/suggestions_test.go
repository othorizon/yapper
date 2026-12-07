package vocab

import (
	"fmt"
	"testing"
	"time"
)

func TestCapSuggestedTermsKeepsLatestTwentyAndAllActive(t *testing.T) {
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	merged := map[string]Term{
		"active1": {Term: "Yapper", TermKey: "active1", Source: "manual", State: "active", UpdatedAt: base},
		"active2": {Term: "LookEE", TermKey: "active2", Source: "team", State: "active", UpdatedAt: base},
	}
	for i := 1; i <= 25; i++ {
		key := fmt.Sprintf("sug%02d", i)
		merged[key] = Term{
			Term:      fmt.Sprintf("Sug%02d", i),
			TermKey:   key,
			Source:    "auto",
			State:     "suggested",
			UpdatedAt: base.Add(time.Duration(i) * time.Minute),
		}
	}

	got := capSuggestedTerms(merged, MaxSuggestedTerms)
	var active, suggested []Term
	for _, item := range got {
		if item.State == "suggested" {
			suggested = append(suggested, item)
		} else {
			active = append(active, item)
		}
	}
	if len(active) != 2 {
		t.Fatalf("expected 2 active terms, got %d", len(active))
	}
	if len(suggested) != 20 {
		t.Fatalf("expected 20 suggested terms, got %d", len(suggested))
	}
	if suggested[0].Term != "Sug25" || suggested[19].Term != "Sug06" {
		t.Fatalf("expected newest-first Sug25..Sug06, got first=%q last=%q", suggested[0].Term, suggested[19].Term)
	}
}
