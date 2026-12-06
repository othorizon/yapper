// Package releases serves desktop app updates and downloads from manifests kept in OSS.
// The contract is docs/design/updates.md; cmd/releases-publish writes what this package reads.
package releases

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// SchemaVersion is the only manifest schema this server understands.
const SchemaVersion = 1

// Channels.
const (
	ChannelStable = "stable"
	ChannelDev    = "dev"
)

// Platforms.
const (
	PlatformMacOS   = "macos"
	PlatformWindows = "windows"
)

// Architectures.
const (
	ArchARM64     = "arm64"
	ArchX86_64    = "x86_64"
	ArchUniversal = "universal"
)

// Artifact kinds.
const (
	KindDMG  = "dmg"
	KindNSIS = "nsis"
	KindMSI  = "msi"
)

var (
	buildRe   = regexp.MustCompile(`^[0-9]{12}$`)
	versionRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
	sha256Re  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// platformKinds lists the arch and kind values allowed for each platform.
var platformKinds = map[string]struct {
	arches map[string]bool
	kinds  map[string]bool
}{
	PlatformMacOS: {
		arches: map[string]bool{ArchARM64: true, ArchX86_64: true, ArchUniversal: true},
		kinds:  map[string]bool{KindDMG: true},
	},
	PlatformWindows: {
		arches: map[string]bool{ArchX86_64: true},
		kinds:  map[string]bool{KindNSIS: true, KindMSI: true},
	},
}

// Latest is R/<channel>/latest.json: which build each platform currently points at.
type Latest struct {
	Schema    int               `json:"schema"`
	Channel   string            `json:"channel"`
	UpdatedAt time.Time         `json:"updated_at"`
	Platforms map[string]string `json:"platforms"`
}

// Release is R/<channel>/builds/<build>/release.json: one build and its files.
type Release struct {
	Schema      int        `json:"schema"`
	Channel     string     `json:"channel"`
	Version     string     `json:"version"`
	Build       string     `json:"build"`
	Commit      string     `json:"commit,omitempty"`
	PublishedAt time.Time  `json:"published_at"`
	Notes       string     `json:"notes,omitempty"`
	Artifacts   []Artifact `json:"artifacts"`
}

// Artifact is one downloadable file of a build.
type Artifact struct {
	Platform         string `json:"platform"`
	Arch             string `json:"arch"`
	Kind             string `json:"kind"`
	File             string `json:"file"`
	Size             int64  `json:"size"`
	SHA256           string `json:"sha256"`
	SparkleSignature string `json:"sparkle_signature,omitempty"`
	TauriSignature   string `json:"tauri_signature,omitempty"`
}

// ValidChannel reports whether c is a known channel.
func ValidChannel(c string) bool { return c == ChannelStable || c == ChannelDev }

// ValidBuild reports whether b is a 12-digit UTC build stamp (YYYYMMDDHHMM).
func ValidBuild(b string) bool { return buildRe.MatchString(b) }

// ValidPlatform reports whether p is a known platform.
func ValidPlatform(p string) bool { _, ok := platformKinds[p]; return ok }

// ValidFileName reports whether f is a bare file name safe to use as an OSS key
// segment and in a Content-Disposition header.
func ValidFileName(f string) bool {
	if f == "" || len(f) > 255 || f == "." || strings.Contains(f, "..") {
		return false
	}
	for _, r := range f {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == '"' {
			return false
		}
	}
	return true
}

// Validate checks a latest.json against the contract.
func (l *Latest) Validate() error {
	if l.Schema != SchemaVersion {
		return fmt.Errorf("latest.json: unsupported schema %d", l.Schema)
	}
	if !ValidChannel(l.Channel) {
		return fmt.Errorf("latest.json: invalid channel %q", l.Channel)
	}
	for p, b := range l.Platforms {
		if !ValidPlatform(p) {
			return fmt.Errorf("latest.json: unknown platform %q", p)
		}
		if !ValidBuild(b) {
			return fmt.Errorf("latest.json: invalid build %q for %s", b, p)
		}
	}
	return nil
}

// Validate checks a release.json against the contract.
func (r *Release) Validate() error {
	if r.Schema != SchemaVersion {
		return fmt.Errorf("release.json: unsupported schema %d", r.Schema)
	}
	if !ValidChannel(r.Channel) {
		return fmt.Errorf("release.json: invalid channel %q", r.Channel)
	}
	if !ValidBuild(r.Build) {
		return fmt.Errorf("release.json: invalid build %q", r.Build)
	}
	if !versionRe.MatchString(r.Version) {
		return fmt.Errorf("release.json: version %q is not semver (MAJOR.MINOR.PATCH)", r.Version)
	}
	if len(r.Artifacts) == 0 {
		return errors.New("release.json: no artifacts")
	}
	files := map[string]bool{}
	slots := map[string]bool{}
	for i := range r.Artifacts {
		a := &r.Artifacts[i]
		if err := a.Validate(); err != nil {
			return fmt.Errorf("release.json: artifact %d: %w", i, err)
		}
		if files[a.File] {
			return fmt.Errorf("release.json: file %q listed twice", a.File)
		}
		files[a.File] = true
		slot := a.Platform + "/" + a.Arch + "/" + a.Kind
		if slots[slot] {
			return fmt.Errorf("release.json: two %s artifacts", slot)
		}
		slots[slot] = true
	}
	return nil
}

// Validate checks one artifact entry.
func (a *Artifact) Validate() error {
	pk, ok := platformKinds[a.Platform]
	if !ok {
		return fmt.Errorf("unknown platform %q", a.Platform)
	}
	if !pk.arches[a.Arch] {
		return fmt.Errorf("invalid arch %q for %s", a.Arch, a.Platform)
	}
	if !pk.kinds[a.Kind] {
		return fmt.Errorf("invalid kind %q for %s", a.Kind, a.Platform)
	}
	if !ValidFileName(a.File) {
		return fmt.Errorf("invalid file name %q", a.File)
	}
	if a.Size < 0 {
		return fmt.Errorf("%s: negative size", a.File)
	}
	if !sha256Re.MatchString(a.SHA256) {
		return fmt.Errorf("%s: sha256 must be 64 lowercase hex characters", a.File)
	}
	if a.Kind == KindDMG && strings.TrimSpace(a.SparkleSignature) == "" {
		return fmt.Errorf("%s: missing sparkle_signature", a.File)
	}
	if a.Kind == KindNSIS && strings.TrimSpace(a.TauriSignature) == "" {
		return fmt.Errorf("%s: missing tauri_signature", a.File)
	}
	return nil
}

// File returns the artifact with the given file name.
func (r *Release) File(name string) (*Artifact, bool) {
	for i := range r.Artifacts {
		if r.Artifacts[i].File == name {
			return &r.Artifacts[i], true
		}
	}
	return nil, false
}

// Find returns the artifact for platform/kind with exactly this arch, else the
// universal one. It returns false when neither exists.
func (r *Release) Find(platform, kind, arch string) (*Artifact, bool) {
	var universal *Artifact
	for i := range r.Artifacts {
		a := &r.Artifacts[i]
		if a.Platform != platform || a.Kind != kind {
			continue
		}
		if a.Arch == arch {
			return a, true
		}
		if a.Arch == ArchUniversal {
			universal = a
		}
	}
	return universal, universal != nil
}

// ParseLatest decodes and validates latest.json.
func ParseLatest(data []byte) (*Latest, error) {
	var l Latest
	if err := json.Unmarshal(data, &l); err != nil {
		return nil, fmt.Errorf("latest.json: %w", err)
	}
	if err := l.Validate(); err != nil {
		return nil, err
	}
	if l.Platforms == nil {
		l.Platforms = map[string]string{}
	}
	return &l, nil
}

// ParseRelease decodes and validates release.json.
func ParseRelease(data []byte) (*Release, error) {
	var r Release
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("release.json: %w", err)
	}
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return &r, nil
}

// LatestKey is the OSS key of a channel's latest.json under prefix R.
func LatestKey(prefix, channel string) string {
	return joinKey(prefix, channel, "latest.json")
}

// ReleaseKey is the OSS key of one build's release.json.
func ReleaseKey(prefix, channel, build string) string {
	return joinKey(prefix, channel, "builds", build, "release.json")
}

// ArtifactKey is the OSS key of one build's file.
func ArtifactKey(prefix, channel, build, file string) string {
	return joinKey(prefix, channel, "builds", build, file)
}

func joinKey(prefix string, parts ...string) string {
	p := strings.Trim(prefix, "/")
	k := strings.Join(parts, "/")
	if p == "" {
		return k
	}
	return p + "/" + k
}
