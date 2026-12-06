package releases

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/storage"
)

// memStore is an in-memory Store that counts reads.
type memStore struct {
	mu          sync.Mutex
	objects     map[string][]byte
	gets        map[string]int
	unconfigued bool
	fail        error
	gate        chan struct{} // when set, GetObject waits for it
}

func newMemStore() *memStore {
	return &memStore{objects: map[string][]byte{}, gets: map[string]int{}}
}

func (m *memStore) Configured() bool { return !m.unconfigued }

func (m *memStore) GetObject(ctx context.Context, key string) ([]byte, string, error) {
	if m.gate != nil {
		<-m.gate
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gets[key]++
	if m.fail != nil {
		return nil, "", m.fail
	}
	d, ok := m.objects[key]
	if !ok {
		return nil, "", fmt.Errorf("%s: %w", key, storage.ErrObjectNotFound)
	}
	return d, "application/json", nil
}

func (m *memStore) PresignGetWithParams(key string, ttl time.Duration, params map[string]string) (string, error) {
	q := url.Values{}
	for k, v := range params {
		q.Set(k, v)
	}
	q.Set("ttl", ttl.String())
	return "https://oss.test/" + key + "?" + q.Encode(), nil
}

func (m *memStore) getCount(key string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.gets[key]
}

func (m *memStore) putJSON(t *testing.T, key string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.objects[key] = b
	m.mu.Unlock()
}

// fakeAuth accepts "Bearer good-<uid>" and treats "Bearer stale" as an expired token.
type fakeAuth struct {
	users map[uuid.UUID]*auth.Principal
}

func (f *fakeAuth) AuthenticateUser(r *http.Request) (*auth.Principal, *auth.AuthError) {
	h := r.Header.Get("Authorization")
	if h == "" {
		return nil, &auth.AuthError{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "authentication required"}
	}
	raw, ok := strings.CutPrefix(h, "Bearer good-")
	if !ok {
		return nil, &auth.AuthError{Status: http.StatusUnauthorized, Code: "auth_expired", Message: "invalid or expired access token"}
	}
	uid, err := uuid.Parse(raw)
	if err != nil {
		return nil, &auth.AuthError{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "bad uid"}
	}
	return f.ActiveUser(r.Context(), uid)
}

func (f *fakeAuth) ActiveUser(ctx context.Context, uid uuid.UUID) (*auth.Principal, *auth.AuthError) {
	u, ok := f.users[uid]
	if !ok {
		return nil, &auth.AuthError{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "user not found"}
	}
	if u.Status != "active" {
		return nil, &auth.AuthError{Status: http.StatusForbidden, Code: "account_disabled", Message: "user account is disabled"}
	}
	return u, nil
}

const testPrefix = "team/releases"

var (
	activeUID   = uuid.MustParse("11111111-1111-1111-1111-111111111111")
	disabledUID = uuid.MustParse("22222222-2222-2222-2222-222222222222")
	hex64       = strings.Repeat("ab", 32)
)

func newFakeAuth() *fakeAuth {
	return &fakeAuth{users: map[uuid.UUID]*auth.Principal{
		activeUID:   {UserID: activeUID, Status: "active", Role: "member"},
		disabledUID: {UserID: disabledUID, Status: "disabled", Role: "member"},
	}}
}

func macArtifact(arch, file string) Artifact {
	return Artifact{Platform: PlatformMacOS, Arch: arch, Kind: KindDMG, File: file, Size: 1234, SHA256: hex64, SparkleSignature: "ed-sig-" + arch}
}

func winArtifacts(version string) []Artifact {
	return []Artifact{
		{Platform: PlatformWindows, Arch: ArchX86_64, Kind: KindNSIS, File: "Yapper_" + version + "_x64-setup.exe", Size: 99, SHA256: hex64, TauriSignature: "tauri-sig"},
		{Platform: PlatformWindows, Arch: ArchX86_64, Kind: KindMSI, File: "Yapper_" + version + "_x64_en-US.msi", Size: 98, SHA256: hex64},
	}
}

func testRelease(channel, version, build string, arts ...Artifact) *Release {
	return &Release{
		Schema: 1, Channel: channel, Version: version, Build: build, Commit: "acde6ca",
		PublishedAt: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC), Notes: "Fixes <things> & stuff",
		Artifacts: arts,
	}
}

// publish writes release.json files and a latest.json pointing at them.
func (m *memStore) publish(t *testing.T, channel string, platforms map[string]string, rels ...*Release) {
	t.Helper()
	for _, r := range rels {
		if err := r.Validate(); err != nil {
			t.Fatalf("fixture release invalid: %v", err)
		}
		m.putJSON(t, ReleaseKey(testPrefix, channel, r.Build), r)
	}
	m.putJSON(t, LatestKey(testPrefix, channel), &Latest{
		Schema: 1, Channel: channel, UpdatedAt: time.Now().UTC(), Platforms: platforms,
	})
}
