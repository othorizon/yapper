package users

import (
	"testing"

	"github.com/blurt/team-server/internal/config"
)

func TestStructureLevelParsingAndNormalization(t *testing.T) {
	for raw, want := range map[string]string{
		"standard":   StructureLevelStandard,
		" STANDARD ": StructureLevelStandard,
		"high":       StructureLevelHigh,
		" High ":     StructureLevelHigh,
	} {
		got, ok := ParseStructureLevel(raw)
		if !ok || got != want {
			t.Fatalf("ParseStructureLevel(%q) = (%q, %v), want (%q, true)", raw, got, ok, want)
		}
		if norm := NormalizeStructureLevel(raw); norm != want {
			t.Fatalf("NormalizeStructureLevel(%q) = %q, want %q", raw, norm, want)
		}
	}

	for _, invalid := range []string{"", "   ", "ultra", "auto", "medium"} {
		if got, ok := ParseStructureLevel(invalid); ok || got != "" {
			t.Fatalf("ParseStructureLevel(%q) = (%q, %v), want ('', false)", invalid, got, ok)
		}
		if norm := NormalizeStructureLevel(invalid); norm != StructureLevelStandard {
			t.Fatalf("NormalizeStructureLevel(%q) = %q, want %q", invalid, norm, StructureLevelStandard)
		}
	}
}

func TestDefaultProviderSettingsAndModelAllowlist(t *testing.T) {
	svc := NewService(&config.Config{
		DashScopeBaseURL:          "https://dashscope.aliyuncs.com/compatible-mode/v1",
		DefaultASRModel:           "qwen3-asr-flash",
		DefaultTextModel:          "deepseek-v4.1-flash",
		DefaultStructureHighModel: "qwen3.8-max",
		DefaultVisionModel:        "qwen3.6-flash",
	}, nil)

	prov := svc.DefaultProviderSettings()
	if prov.DefaultStructureHigh != "qwen3.8-max" {
		t.Fatalf("DefaultStructureHigh = %q, want qwen3.8-max", prov.DefaultStructureHigh)
	}
	for _, m := range []string{"qwen3-asr-flash", "deepseek-v4.1-flash", "qwen3.8-max", "qwen3.6-flash"} {
		if !prov.IsModelAllowed(m) {
			t.Fatalf("expected model %q to be allowed", m)
		}
	}
	if prov.IsModelAllowed("gpt-4o-unauthorized") {
		t.Fatalf("unexpectedly allowed unlisted model")
	}

	// Custom admin-configured DefaultStructureHigh is also allowed even if Models list is older.
	prov.DefaultStructureHigh = "qwen3.9-max-custom"
	if !prov.IsModelAllowed("qwen3.9-max-custom") {
		t.Fatalf("expected updated DefaultStructureHigh to be allowed")
	}
}
