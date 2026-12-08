// Package buildinfo says which source the running server was built from, so a deploy can be checked against git
// (GET /healthz → "commit").
//
// The image build passes them in (server/Dockerfile: GIT_COMMIT / BUILD_TIME build args → -ldflags -X), because the
// Docker build context has no .git. A plain `go build` inside a checkout needs no flags: Go records the revision
// itself (debug.ReadBuildInfo "vcs.revision" / "vcs.time" / "vcs.modified"), and that is used when nothing was set.
package buildinfo

import (
	"runtime/debug"
	"sync"
)

// Set at link time: go build -ldflags "-X github.com/blurt/team-server/internal/buildinfo.Commit=<sha> -X ...BuildTime=<RFC 3339>".
var (
	Commit    = ""
	BuildTime = ""
)

// Info is what /healthz reports.
type Info struct {
	// Commit: the full git SHA, with "-dirty" when Go saw uncommitted changes; "unknown" when neither source has it.
	Commit string
	// BuiltAt: when the image was built (RFC 3339), else the commit's time from Go's VCS stamp; "" when unknown.
	BuiltAt string
}

var (
	once   sync.Once
	cached Info
)

// Get resolves once: the link-time values first, then Go's VCS stamp.
func Get() Info {
	once.Do(func() {
		var settings map[string]string
		if bi, ok := debug.ReadBuildInfo(); ok {
			settings = make(map[string]string, len(bi.Settings))
			for _, s := range bi.Settings {
				settings[s.Key] = s.Value
			}
		}
		cached = resolve(Commit, BuildTime, settings)
	})
	return cached
}

func resolve(commit, buildTime string, vcs map[string]string) Info {
	out := Info{Commit: commit, BuiltAt: buildTime}
	if out.Commit == "" || out.Commit == "unknown" {
		out.Commit = "unknown"
		if rev := vcs["vcs.revision"]; rev != "" {
			out.Commit = rev
			if vcs["vcs.modified"] == "true" {
				out.Commit += "-dirty"
			}
		}
	}
	if out.BuiltAt == "" {
		out.BuiltAt = vcs["vcs.time"]
	}
	return out
}
