package buildinfo

import "testing"

func TestResolve(t *testing.T) {
	vcs := map[string]string{"vcs.revision": "abc123", "vcs.time": "2026-12-07T15:21:20Z", "vcs.modified": "false"}
	cases := []struct {
		name            string
		commit, built   string
		vcs             map[string]string
		wantC, wantTime string
	}{
		{"link-time values win", "deadbeef", "2026-12-08T01:00:00Z", vcs, "deadbeef", "2026-12-08T01:00:00Z"},
		{"docker default falls back to vcs", "unknown", "", vcs, "abc123", "2026-12-07T15:21:20Z"},
		{"go build in a checkout", "", "", vcs, "abc123", "2026-12-07T15:21:20Z"},
		{"uncommitted changes", "", "", map[string]string{"vcs.revision": "abc123", "vcs.modified": "true"}, "abc123-dirty", ""},
		{"nothing known", "", "", nil, "unknown", ""},
		{"commit without build time keeps vcs time", "deadbeef", "", vcs, "deadbeef", "2026-12-07T15:21:20Z"},
	}
	for _, c := range cases {
		got := resolve(c.commit, c.built, c.vcs)
		if got.Commit != c.wantC || got.BuiltAt != c.wantTime {
			t.Errorf("%s: resolve(%q, %q) = %+v, want commit %q built_at %q", c.name, c.commit, c.built, got, c.wantC, c.wantTime)
		}
	}
}
