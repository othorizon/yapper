package releases

import (
	"strings"
	"testing"
)

func TestValidFileName(t *testing.T) {
	good := []string{"Yapper-1.3.0-202612061200-universal.dmg", "Yapper_1.3.0_x64-setup.exe", "Yapper_1.3.0_x64_en-US.msi", "Yapper 1.dmg"}
	bad := []string{"", ".", "..", "a/b.dmg", `a\b.dmg`, "../x.dmg", "a..dmg", "a\x00.dmg", "a\n.dmg", "a\x7f.dmg", `a".dmg`, strings.Repeat("a", 256)}
	for _, f := range good {
		if !ValidFileName(f) {
			t.Errorf("ValidFileName(%q) = false, want true", f)
		}
	}
	for _, f := range bad {
		if ValidFileName(f) {
			t.Errorf("ValidFileName(%q) = true, want false", f)
		}
	}
}

func TestReleaseValidate(t *testing.T) {
	valid := func() *Release {
		return testRelease(ChannelStable, "1.3.0", "202612061200",
			append([]Artifact{macArtifact(ArchUniversal, "Yapper-1.3.0-202612061200-universal.dmg")}, winArtifacts("1.3.0")...)...)
	}
	if err := valid().Validate(); err != nil {
		t.Fatalf("valid release rejected: %v", err)
	}

	cases := map[string]func(r *Release){
		"schema":            func(r *Release) { r.Schema = 2 },
		"channel":           func(r *Release) { r.Channel = "beta" },
		"build short":       func(r *Release) { r.Build = "20261206120" },
		"build letters":     func(r *Release) { r.Build = "2026120612ab" },
		"version":           func(r *Release) { r.Version = "v1.3" },
		"no artifacts":      func(r *Release) { r.Artifacts = nil },
		"platform":          func(r *Release) { r.Artifacts[0].Platform = "linux" },
		"mac arch":          func(r *Release) { r.Artifacts[0].Arch = "aarch64" },
		"windows arch":      func(r *Release) { r.Artifacts[1].Arch = ArchUniversal },
		"mac kind":          func(r *Release) { r.Artifacts[0].Kind = KindMSI },
		"windows kind":      func(r *Release) { r.Artifacts[1].Kind = KindDMG },
		"file slash":        func(r *Release) { r.Artifacts[0].File = "x/../y.dmg" },
		"file backslash":    func(r *Release) { r.Artifacts[0].File = `x\y.dmg` },
		"file control":      func(r *Release) { r.Artifacts[0].File = "x\ty.dmg" },
		"sha256":            func(r *Release) { r.Artifacts[0].SHA256 = "ABC" },
		"negative size":     func(r *Release) { r.Artifacts[0].Size = -1 },
		"missing sparkle":   func(r *Release) { r.Artifacts[0].SparkleSignature = " " },
		"missing tauri sig": func(r *Release) { r.Artifacts[1].TauriSignature = "" },
		"duplicate file":    func(r *Release) { r.Artifacts[2].File = r.Artifacts[1].File },
		"duplicate slot":    func(r *Release) { r.Artifacts[2].Kind = KindNSIS; r.Artifacts[2].TauriSignature = "x" },
	}
	for name, mutate := range cases {
		r := valid()
		mutate(r)
		if err := r.Validate(); err == nil {
			t.Errorf("%s: expected validation error", name)
		}
	}
	// MSI needs no signature.
	r := valid()
	r.Artifacts[2].TauriSignature = ""
	if err := r.Validate(); err != nil {
		t.Errorf("msi without signature rejected: %v", err)
	}
}

func TestParseLatest(t *testing.T) {
	l, err := ParseLatest([]byte(`{"schema":1,"channel":"dev","updated_at":"2026-12-06T12:00:00Z","platforms":{"macos":"202612061200"}}`))
	if err != nil || l.Platforms[PlatformMacOS] != "202612061200" {
		t.Fatalf("ParseLatest = %+v, %v", l, err)
	}
	l, err = ParseLatest([]byte(`{"schema":1,"channel":"stable","updated_at":"2026-12-06T12:00:00Z"}`))
	if err != nil || l.Platforms == nil {
		t.Fatalf("empty platforms should parse to an empty map: %+v, %v", l, err)
	}
	for _, bad := range []string{
		`{"schema":2,"channel":"stable","platforms":{}}`,
		`{"schema":1,"channel":"nightly","platforms":{}}`,
		`{"schema":1,"channel":"stable","platforms":{"linux":"202612061200"}}`,
		`{"schema":1,"channel":"stable","platforms":{"macos":"latest"}}`,
		`not json`,
	} {
		if _, err := ParseLatest([]byte(bad)); err == nil {
			t.Errorf("ParseLatest(%s) accepted", bad)
		}
	}
}

func TestReleaseFindPrefersExactArch(t *testing.T) {
	r := testRelease(ChannelStable, "1.3.0", "202612061200",
		macArtifact(ArchUniversal, "u.dmg"), macArtifact(ArchARM64, "a.dmg"))
	if a, ok := r.Find(PlatformMacOS, KindDMG, ArchARM64); !ok || a.File != "a.dmg" {
		t.Fatalf("arm64 → %v %v, want a.dmg", a, ok)
	}
	if a, ok := r.Find(PlatformMacOS, KindDMG, ArchX86_64); !ok || a.File != "u.dmg" {
		t.Fatalf("x86_64 → %v %v, want universal", a, ok)
	}
	only := testRelease(ChannelStable, "1.3.0", "202612061200", macArtifact(ArchARM64, "a.dmg"))
	if a, ok := only.Find(PlatformMacOS, KindDMG, ArchX86_64); ok {
		t.Fatalf("x86_64 without universal → %v, want none", a)
	}
}

func TestKeys(t *testing.T) {
	if got := LatestKey("/p/releases/", "stable"); got != "p/releases/stable/latest.json" {
		t.Errorf("LatestKey = %q", got)
	}
	if got := ReleaseKey("", "dev", "202612061200"); got != "dev/builds/202612061200/release.json" {
		t.Errorf("ReleaseKey = %q", got)
	}
	if got := ArtifactKey("releases", "dev", "202612061200", "a.dmg"); got != "releases/dev/builds/202612061200/a.dmg" {
		t.Errorf("ArtifactKey = %q", got)
	}
}
