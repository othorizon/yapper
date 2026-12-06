package releases

import (
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/blurt/team-server/internal/auth"
)

type harness struct {
	t     *testing.T
	store *memStore
	svc   *Service
	srv   *httptest.Server
}

// newHarness mounts the routes the way router.go does: update checks behind a
// RequireUser-like middleware, the download route outside it.
func newHarness(t *testing.T) *harness {
	t.Helper()
	store := newMemStore()
	fa := newFakeAuth()
	svc := NewService(store, fa, Options{
		Prefix:        testPrefix,
		PublicBaseURL: "https://yapper.example.com/",
		PresignTTL:    10 * time.Minute,
		JWTSigningKey: "test-jwt-secret",
	}, nil)
	r := chi.NewRouter()
	svc.RegisterDownloadRoute(r)
	r.Group(func(pr chi.Router) {
		pr.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				u, aerr := fa.AuthenticateUser(req)
				if aerr != nil {
					aerr.Write(w)
					return
				}
				next.ServeHTTP(w, req.WithContext(auth.WithPrincipal(req.Context(), u)))
			})
		})
		svc.RegisterRoutes(pr)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return &harness{t: t, store: store, svc: svc, srv: srv}
}

var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (h *harness) get(path, authz string) (*http.Response, []byte) {
	h.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, h.srv.URL+path, nil)
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	resp, err := noRedirect.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, body
}

var goodAuth = "Bearer good-" + activeUID.String()

// publishBoth publishes a stable release with universal + arm64 DMGs and a Windows build.
func (h *harness) publishBoth() *Release {
	rel := testRelease(ChannelStable, "1.3.0", "202612061200",
		append([]Artifact{
			macArtifact(ArchUniversal, "Yapper-1.3.0-202612061200-universal.dmg"),
			macArtifact(ArchARM64, "Yapper-1.3.0-202612061200-arm64.dmg"),
		}, winArtifacts("1.3.0")...)...)
	h.store.publish(h.t, ChannelStable, map[string]string{PlatformMacOS: rel.Build, PlatformWindows: rel.Build}, rel)
	return rel
}

func TestEndpointsRequireUser(t *testing.T) {
	h := newHarness(t)
	h.publishBoth()
	for _, p := range []string{
		"/api/v1/releases/latest?channel=stable",
		"/api/v1/releases/appcast.xml?channel=stable&arch=arm64",
		"/api/v1/releases/tauri?channel=stable&arch=x86_64&build=1",
	} {
		if resp, _ := h.get(p, ""); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s without auth: %d, want 401", p, resp.StatusCode)
		}
		if resp, _ := h.get(p, "Bearer stale"); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s with stale token: %d, want 401", p, resp.StatusCode)
		}
	}
	// Handlers also refuse when mounted without the middleware.
	rec := httptest.NewRecorder()
	h.svc.handleLatest(rec, httptest.NewRequest(http.MethodGet, "/api/v1/releases/latest", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("handler without principal: %d", rec.Code)
	}
}

func TestEndpointsEmptyState(t *testing.T) {
	for _, unconfigured := range []bool{false, true} {
		h := newHarness(t)
		h.store.unconfigued = unconfigured

		resp, body := h.get("/api/v1/releases/latest?channel=stable", goodAuth)
		if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != `{"channel":"stable","platforms":{}}` {
			t.Errorf("latest empty: %d %s", resp.StatusCode, body)
		}
		resp, body = h.get("/api/v1/releases/appcast.xml?channel=stable&arch=arm64", goodAuth)
		if resp.StatusCode != http.StatusOK || strings.Contains(string(body), "<item>") {
			t.Errorf("appcast empty: %d %s", resp.StatusCode, body)
		}
		if _, f := parseAppcast(t, body); f != nil {
			t.Errorf("appcast empty has an item")
		}
		resp, _ = h.get("/api/v1/releases/tauri?channel=stable&arch=x86_64&build=202601010000", goodAuth)
		if resp.StatusCode != http.StatusNoContent {
			t.Errorf("tauri empty: %d", resp.StatusCode)
		}
		resp, _ = h.get("/api/v1/releases/download/stable/202612061200/a.dmg", goodAuth)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("download empty: %d", resp.StatusCode)
		}
	}
}

func TestEndpointsValidateParams(t *testing.T) {
	h := newHarness(t)
	for p, want := range map[string]int{
		"/api/v1/releases/latest?channel=beta":                     http.StatusBadRequest,
		"/api/v1/releases/latest":                                  http.StatusOK, // defaults to stable
		"/api/v1/releases/appcast.xml?channel=stable":              http.StatusBadRequest,
		"/api/v1/releases/appcast.xml?channel=stable&arch=aarch64": http.StatusBadRequest,
		"/api/v1/releases/tauri?channel=stable":                    http.StatusNoContent, // arch defaults to x86_64
		"/api/v1/releases/tauri?channel=stable&arch=ia64":          http.StatusBadRequest,
	} {
		if resp, body := h.get(p, goodAuth); resp.StatusCode != want {
			t.Errorf("%s: %d %s, want %d", p, resp.StatusCode, body, want)
		}
	}
}

func TestLatestEndpoint(t *testing.T) {
	h := newHarness(t)
	rel := h.publishBoth()
	resp, body := h.get("/api/v1/releases/latest?channel=stable", goodAuth)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("latest: %d %s", resp.StatusCode, body)
	}
	var out LatestResponse
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	mac, win := out.Platforms[PlatformMacOS], out.Platforms[PlatformWindows]
	if out.Channel != "stable" || mac.Build != rel.Build || mac.Version != "1.3.0" || len(mac.Artifacts) != 2 || len(win.Artifacts) != 2 {
		t.Fatalf("unexpected latest: %s", body)
	}
	a := win.Artifacts[0]
	if a.DownloadURL != "/api/v1/releases/download/stable/202612061200/Yapper_1.3.0_x64-setup.exe" || a.Kind != KindNSIS || a.SHA256 != hex64 {
		t.Fatalf("unexpected artifact: %+v", a)
	}
	for _, field := range []string{`"published_at":"2026-12-06T12:00:00Z"`, `"size":99`} {
		if !strings.Contains(string(body), field) {
			t.Errorf("latest body lacks %s: %s", field, body)
		}
	}
	if mac.Notes != rel.Notes || win.Notes != rel.Notes {
		t.Errorf("notes: %q / %q", mac.Notes, win.Notes)
	}
	if strings.Contains(string(body), "signature") {
		t.Errorf("latest should not expose signatures: %s", body)
	}
}

type parsedItem struct {
	Title        string `xml:"title"`
	PubDate      string `xml:"pubDate"`
	Version      string `xml:"http://www.andymatuschak.org/xml-namespaces/sparkle version"`
	ShortVersion string `xml:"http://www.andymatuschak.org/xml-namespaces/sparkle shortVersionString"`
	MinSystem    string `xml:"http://www.andymatuschak.org/xml-namespaces/sparkle minimumSystemVersion"`
	Description  struct {
		Format string `xml:"http://www.andymatuschak.org/xml-namespaces/sparkle format,attr"`
		Text   string `xml:",chardata"`
	} `xml:"description"`
	Enclosure struct {
		URL         string `xml:"url,attr"`
		Length      int64  `xml:"length,attr"`
		Type        string `xml:"type,attr"`
		EdSignature string `xml:"http://www.andymatuschak.org/xml-namespaces/sparkle edSignature,attr"`
	} `xml:"enclosure"`
}

func parseAppcast(t *testing.T, body []byte) (string, *parsedItem) {
	t.Helper()
	var feed struct {
		XMLName xml.Name `xml:"rss"`
		Version string   `xml:"version,attr"`
		Channel struct {
			Title string       `xml:"title"`
			Items []parsedItem `xml:"item"`
		} `xml:"channel"`
	}
	if err := xml.Unmarshal(body, &feed); err != nil {
		t.Fatalf("appcast is not well-formed XML: %v\n%s", err, body)
	}
	if feed.Version != "2.0" || !strings.Contains(string(body), `xmlns:sparkle="`+SparkleNamespace+`"`) {
		t.Fatalf("appcast header: %s", body)
	}
	if len(feed.Channel.Items) > 1 {
		t.Fatalf("appcast has %d items", len(feed.Channel.Items))
	}
	if len(feed.Channel.Items) == 0 {
		return feed.Channel.Title, nil
	}
	return feed.Channel.Title, &feed.Channel.Items[0]
}

func TestAppcastArchSelectionAndAttributes(t *testing.T) {
	h := newHarness(t)
	h.publishBoth()

	cases := map[string]string{
		ArchARM64:     "Yapper-1.3.0-202612061200-arm64.dmg",     // exact arch beats universal
		ArchX86_64:    "Yapper-1.3.0-202612061200-universal.dmg", // falls back to universal
		ArchUniversal: "Yapper-1.3.0-202612061200-universal.dmg",
	}
	for arch, wantFile := range cases {
		resp, body := h.get("/api/v1/releases/appcast.xml?channel=stable&arch="+arch, goodAuth)
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/xml") {
			t.Fatalf("appcast %s: %d %s", arch, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		_, it := parseAppcast(t, body)
		if it == nil {
			t.Fatalf("appcast %s: no item", arch)
		}
		if it.Version != "202612061200" || it.ShortVersion != "1.3.0" || it.MinSystem != "13.0" {
			t.Errorf("appcast %s versions: %+v", arch, it)
		}
		if it.Description.Text != "Fixes <things> & stuff" || it.Description.Format != "plain-text" {
			t.Errorf("appcast %s description: %+v", arch, it.Description)
		}
		if it.PubDate != "Sun, 06 Dec 2026 12:00:00 +0000" {
			t.Errorf("pubDate = %q", it.PubDate)
		}
		e := it.Enclosure
		if e.Type != "application/octet-stream" || e.Length != 1234 || e.EdSignature != "ed-sig-"+map[string]string{ArchARM64: "arm64"}[arch]+map[bool]string{true: "universal"}[arch != ArchARM64] {
			t.Errorf("appcast %s enclosure: %+v", arch, e)
		}
		u, err := url.Parse(e.URL)
		if err != nil || u.Scheme != "https" || u.Host != "yapper.example.com" ||
			u.Path != "/api/v1/releases/download/stable/202612061200/"+wantFile || u.Query().Get("t") == "" {
			t.Fatalf("appcast %s enclosure url: %s", arch, e.URL)
		}
		uid, err := VerifyTicket(h.svc.ticketKey, u.Query().Get("t"), "stable", "202612061200", wantFile, time.Now())
		if err != nil || uid != activeUID {
			t.Fatalf("enclosure ticket: %v %v", uid, err)
		}
	}

	// Only an arm64 build: an Intel Mac gets no item.
	h2 := newHarness(t)
	rel := testRelease(ChannelDev, "1.4.0", "202612070000", macArtifact(ArchARM64, "a.dmg"))
	h2.store.publish(t, ChannelDev, map[string]string{PlatformMacOS: rel.Build}, rel)
	_, body := h2.get("/api/v1/releases/appcast.xml?channel=dev&arch=x86_64", goodAuth)
	if _, it := parseAppcast(t, body); it != nil {
		t.Fatalf("x86_64 without universal should have no item: %s", body)
	}
	// Channels are separate.
	_, body = h2.get("/api/v1/releases/appcast.xml?channel=stable&arch=arm64", goodAuth)
	if _, it := parseAppcast(t, body); it != nil {
		t.Fatalf("stable should be empty: %s", body)
	}
}

func TestTauriBuildComparison(t *testing.T) {
	h := newHarness(t)
	rel := h.publishBoth()
	for build, want := range map[string]int{
		"202612061159": http.StatusOK,
		"":             http.StatusOK, // missing counts as 0
		"garbage":      http.StatusOK, // invalid counts as 0
		rel.Build:      http.StatusNoContent,
		"202612061201": http.StatusNoContent,
	} {
		resp, body := h.get("/api/v1/releases/tauri?channel=stable&arch=x86_64&build="+url.QueryEscape(build), goodAuth)
		if resp.StatusCode != want {
			t.Errorf("build %q: %d %s, want %d", build, resp.StatusCode, body, want)
			continue
		}
		if want != http.StatusOK {
			if len(body) != 0 {
				t.Errorf("204 with body: %s", body)
			}
			continue
		}
		var out TauriResponse
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatal(err)
		}
		if out.Version != "1.3.0" || out.Signature != "tauri-sig" || out.PubDate != "2026-12-06T12:00:00Z" || out.Notes != rel.Notes {
			t.Errorf("tauri body: %s", body)
		}
		u, _ := url.Parse(out.URL)
		if u.Host != "yapper.example.com" || u.Path != "/api/v1/releases/download/stable/202612061200/Yapper_1.3.0_x64-setup.exe" || u.Query().Get("t") == "" {
			t.Errorf("tauri url: %s", out.URL)
		}
	}
	// A Windows build without an NSIS artifact offers nothing.
	h2 := newHarness(t)
	r2 := testRelease(ChannelStable, "1.3.0", "202612061200", winArtifacts("1.3.0")[1])
	h2.store.publish(t, ChannelStable, map[string]string{PlatformWindows: r2.Build}, r2)
	if resp, _ := h2.get("/api/v1/releases/tauri?channel=stable&arch=x86_64&build=1", goodAuth); resp.StatusCode != http.StatusNoContent {
		t.Errorf("msi only: %d, want 204", resp.StatusCode)
	}
}

func TestDownload(t *testing.T) {
	h := newHarness(t)
	h.publishBoth()
	const file = "Yapper-1.3.0-202612061200-universal.dmg"
	base := "/api/v1/releases/download/stable/202612061200/"
	now := time.Now()
	mint := func(uid [16]byte, f string, exp time.Time) string {
		return url.QueryEscape(MintTicket(h.svc.ticketKey, uid, "stable", "202612061200", f, exp))
	}
	valid := mint(activeUID, file, now.Add(time.Hour))

	type tc struct {
		path, authz string
		status      int
		code        string
	}
	cases := map[string]tc{
		"no auth":                    {base + file, "", 401, "unauthorized"},
		"stale bearer only":          {base + file, "Bearer stale", 401, "auth_expired"},
		"bearer":                     {base + file, goodAuth, 302, ""},
		"valid ticket":               {base + file + "?t=" + valid, "", 302, ""},
		"stale bearer + valid tkt":   {base + file + "?t=" + valid, "Bearer stale", 302, ""},
		"expired ticket":             {base + file + "?t=" + mint(activeUID, file, now.Add(-time.Second)), "", 401, "invalid_ticket"},
		"expired ticket + bearer":    {base + file + "?t=" + mint(activeUID, file, now.Add(-time.Second)), goodAuth, 302, ""},
		"tampered ticket":            {base + file + "?t=" + strings.Replace(valid, "1111", "2222", 1), "", 401, "invalid_ticket"},
		"ticket for another file":    {base + "Yapper-1.3.0-202612061200-arm64.dmg?t=" + valid, "", 401, "invalid_ticket"},
		"ticket for disabled user":   {base + file + "?t=" + mint(disabledUID, file, now.Add(time.Hour)), "", 403, "account_disabled"},
		"unlisted file":              {base + "other.dmg", goodAuth, 404, "not_found"},
		"unlisted file valid ticket": {base + "other.dmg?t=" + mint(activeUID, "other.dmg", now.Add(time.Hour)), "", 404, "not_found"},
		"unknown build":              {"/api/v1/releases/download/stable/202612061300/" + file, goodAuth, 404, "not_found"},
		"bad build":                  {"/api/v1/releases/download/stable/latest/" + file, goodAuth, 404, "not_found"},
		"bad channel":                {"/api/v1/releases/download/beta/202612061200/" + file, goodAuth, 404, "not_found"},
		"unlisted, no auth":          {base + "other.dmg", "", 401, "unauthorized"},
	}
	for name, c := range cases {
		resp, body := h.get(c.path, c.authz)
		if resp.StatusCode != c.status {
			t.Errorf("%s: %d %s, want %d", name, resp.StatusCode, body, c.status)
			continue
		}
		if c.code != "" {
			var e struct{ Code string }
			_ = json.Unmarshal(body, &e)
			if e.Code != c.code {
				t.Errorf("%s: code %q, want %q", name, e.Code, c.code)
			}
		}
		if c.status == http.StatusFound {
			loc, _ := url.Parse(resp.Header.Get("Location"))
			if loc.Host != "oss.test" || !strings.HasSuffix(loc.Path, "/"+testPrefix+"/stable/builds/202612061200/"+file) {
				t.Errorf("%s: location %s", name, loc)
			}
			if got := loc.Query().Get("response-content-disposition"); got != `attachment; filename="`+file+`"` {
				t.Errorf("%s: disposition %q", name, got)
			}
			if loc.Query().Get("ttl") != "10m0s" {
				t.Errorf("%s: presign ttl %q", name, loc.Query().Get("ttl"))
			}
		}
	}
}

func TestDownloadEscapedFileName(t *testing.T) {
	h := newHarness(t)
	rel := testRelease(ChannelStable, "1.3.0", "202612061200", macArtifact(ArchUniversal, "Yapper 1.3+b.dmg"))
	h.store.publish(t, ChannelStable, map[string]string{PlatformMacOS: rel.Build}, rel)
	p := DownloadPath(ChannelStable, rel.Build, "Yapper 1.3+b.dmg")
	resp, body := h.get(p, goodAuth)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("%s: %d %s", p, resp.StatusCode, body)
	}
	// And via the ticket URL the appcast hands out.
	_, xmlBody := h.get("/api/v1/releases/appcast.xml?channel=stable&arch=arm64", goodAuth)
	_, it := parseAppcast(t, xmlBody)
	u, _ := url.Parse(it.Enclosure.URL)
	resp, body = h.get(u.RequestURI(), "")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("ticket download of escaped name: %d %s", resp.StatusCode, body)
	}
}
