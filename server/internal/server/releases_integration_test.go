package server_test

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/blurt/team-server/internal/config"
	"github.com/blurt/team-server/internal/db"
	"github.com/blurt/team-server/internal/releases"
	"github.com/blurt/team-server/internal/server"
)

// TestReleaseRoutesThroughTheRealRouter checks the wiring in router.go with real
// JWT auth: update checks need a signed-in user; the download route sits outside
// RequireUser and accepts a ticket even next to an expired Bearer token.
func TestReleaseRoutesThroughTheRealRouter(t *testing.T) {
	dbURL := testDatabaseURL(t)
	ctx := context.Background()
	pool, err := db.Connect(ctx, dbURL)
	if err != nil {
		t.Skipf("PostgreSQL not reachable at %s (%v)", dbURL, err)
	}
	t.Cleanup(pool.Close)
	_, _ = pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}
	cfg := &config.Config{
		Port:              8080,
		PublicBaseURL:     "https://yapper.example.com",
		JWTSigningKey:     "test-jwt-secret-releases",
		EncryptionKey:     "test-enc-secret-releases",
		DevLocalAuth:      true,
		AccessTokenTTL:    15 * time.Minute,
		RefreshTokenTTL:   24 * time.Hour,
		DesktopCodeTTL:    time.Minute,
		HandoffTokenTTL:   time.Hour,
		TeamTimezone:      "Asia/Shanghai",
		OSSPresignTTL:     10 * time.Minute,
		OSSReleasesPrefix: config.ReleasesPrefix("", "ci"),
		AssetWorkers:      1,
		OrganizeWorkers:   1,
	}
	oss := newMemOSS()
	app := server.NewApp(cfg, pool, oss, nil)
	t.Cleanup(app.Close)
	ts := httptest.NewServer(app.Router)
	t.Cleanup(ts.Close)
	env := &visEnv{t: t, ts: ts, app: app}
	member := env.login("member@company.com", "Member")

	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(path, bearer string) (*http.Response, []byte) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := noRedirect.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, b
	}

	if resp, _ := get("/api/v1/releases/latest", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("latest without auth: %d", resp.StatusCode)
	}
	if resp, body := get("/api/v1/releases/latest?channel=stable", member.token); resp.StatusCode != 200 ||
		strings.TrimSpace(string(body)) != `{"channel":"stable","platforms":{}}` {
		t.Fatalf("latest before publish: %d %s", resp.StatusCode, body)
	}

	// Publish a build straight into the fake bucket (the reader caches the empty answer for 60 s,
	// so ask about the dev channel, which nobody has read yet).
	const file = "Yapper-1.3.0-202612061200-universal.dmg"
	rel := releases.Release{
		Schema: 1, Channel: "dev", Version: "1.3.0", Build: "202612061200", PublishedAt: time.Now().UTC(),
		Artifacts: []releases.Artifact{{Platform: "macos", Arch: "universal", Kind: "dmg", File: file, Size: 10,
			SHA256: strings.Repeat("0", 64), SparkleSignature: "c2ln"}},
	}
	relJSON, _ := json.Marshal(rel)
	latestJSON, _ := json.Marshal(releases.Latest{Schema: 1, Channel: "dev", Platforms: map[string]string{"macos": rel.Build}})
	_, _ = oss.PutObject(ctx, releases.ReleaseKey("ci/releases", "dev", rel.Build), "application/json", relJSON)
	_, _ = oss.PutObject(ctx, releases.LatestKey("ci/releases", "dev"), "application/json", latestJSON)

	resp, body := get("/api/v1/releases/appcast.xml?channel=dev&arch=arm64", member.token)
	if resp.StatusCode != 200 {
		t.Fatalf("appcast: %d %s", resp.StatusCode, body)
	}
	var feed struct {
		Items []struct {
			Enclosure struct {
				URL string `xml:"url,attr"`
			} `xml:"enclosure"`
		} `xml:"channel>item"`
	}
	if err := xml.Unmarshal(body, &feed); err != nil || len(feed.Items) != 1 {
		t.Fatalf("appcast items: %v %s", err, body)
	}
	enc, _ := url.Parse(feed.Items[0].Enclosure.URL)
	if enc.Host != "yapper.example.com" || enc.Query().Get("t") == "" {
		t.Fatalf("enclosure url: %s", enc)
	}

	if resp, _ := get(enc.Path, ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("download without auth: %d", resp.StatusCode)
	}
	resp, body = get(enc.RequestURI(), "expired.or.garbage")
	if resp.StatusCode != http.StatusFound || !strings.Contains(resp.Header.Get("Location"), "ci/releases/dev/builds/202612061200/"+file) {
		t.Fatalf("ticket + stale bearer: %d %s %s", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	if resp, _ := get(enc.Path, member.token); resp.StatusCode != http.StatusFound {
		t.Fatalf("download with bearer: %d", resp.StatusCode)
	}

	// A disabled account's tickets stop working.
	if _, err := pool.Exec(ctx, `UPDATE users SET status = 'disabled' WHERE id = $1`, member.id); err != nil {
		t.Fatal(err)
	}
	if resp, _ := get(enc.RequestURI(), ""); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("ticket of disabled user: %d", resp.StatusCode)
	}
}
