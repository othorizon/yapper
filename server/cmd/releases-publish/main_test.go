package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/blurt/team-server/internal/releases"
	"github.com/blurt/team-server/internal/storage"
)

// memStore is an in-memory objectStore that records the order of writes.
type memStore struct {
	mu      sync.Mutex
	objects map[string][]byte
	parts   map[string]map[int][]byte
	ops     []string
	failPut string // PutObject on a key with this suffix fails
	aborted []string
}

func newMemStore() *memStore {
	return &memStore{objects: map[string][]byte{}, parts: map[string]map[int][]byte{}}
}

func (m *memStore) PutObject(ctx context.Context, key, ct string, data []byte) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failPut != "" && strings.HasSuffix(key, m.failPut) {
		m.ops = append(m.ops, "put-fail "+key)
		return "", errors.New("HTTP 500")
	}
	m.objects[key] = append([]byte(nil), data...)
	m.ops = append(m.ops, "put "+key)
	return "etag", nil
}

func (m *memStore) GetObject(ctx context.Context, key string) ([]byte, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ops = append(m.ops, "get "+key)
	d, ok := m.objects[key]
	if !ok {
		return nil, "", fmt.Errorf("%s: %w", key, storage.ErrObjectNotFound)
	}
	return d, "application/json", nil
}

func (m *memStore) InitMultipart(ctx context.Context, key, ct string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := "up-" + key
	m.parts[id] = map[int][]byte{}
	m.ops = append(m.ops, "init "+key)
	return id, nil
}

func (m *memStore) UploadPart(ctx context.Context, key, id string, n int, data []byte) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.parts[id][n] = append([]byte(nil), data...)
	return fmt.Sprintf("e%d", n), nil
}

func (m *memStore) CompleteMultipart(ctx context.Context, key, id string, parts []storage.CompletedPart) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var buf bytes.Buffer
	for i, p := range parts {
		if p.PartNumber != i+1 || p.ETag != fmt.Sprintf("e%d", i+1) {
			return "", fmt.Errorf("bad part list %+v", parts)
		}
		buf.Write(m.parts[id][p.PartNumber])
	}
	m.objects[key] = buf.Bytes()
	m.ops = append(m.ops, fmt.Sprintf("complete %s (%d parts)", key, len(parts)))
	return "etag", nil
}

func (m *memStore) AbortMultipart(ctx context.Context, key, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.aborted = append(m.aborted, key)
	return nil
}

func (m *memStore) writes() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, op := range m.ops {
		if !strings.HasPrefix(op, "get ") {
			out = append(out, op)
		}
	}
	return out
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// releaseDir lays out what CI hands the publisher.
func releaseDir(t *testing.T) string {
	dir := t.TempDir()
	write(t, dir, "Yapper-1.3.0-202612061200-universal.dmg", "dmg bytes 0123456789")
	write(t, dir, "Yapper-1.3.0-202612061200-universal.dmg.sparkle-sig", "  c3BhcmtsZQ==\n")
	write(t, dir, "Yapper_1.3.0_x64-setup.exe", "exe bytes")
	write(t, dir, "Yapper_1.3.0_x64-setup.exe.sig", "dGF1cmk=\n")
	write(t, dir, "Yapper_1.3.0_x64_en-US.msi", "msi bytes")
	write(t, dir, "Yapper_1.3.0_x64_en-US.msi.sig", "ignored")
	write(t, dir, "SHA256SUMS.txt", "ignored")
	return dir
}

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

var credEnv = map[string]string{
	"RELEASES_OSS_REGION": "cn-hangzhou", "RELEASES_OSS_ENDPOINT": "https://oss-cn-hangzhou.aliyuncs.com",
	"RELEASES_OSS_BUCKET": "b", "RELEASES_OSS_ACCESS_KEY_ID": "ak", "RELEASES_OSS_ACCESS_KEY_SECRET": "super-secret-sk",
	"RELEASES_OSS_PREFIX": "/prod/releases/",
}

func runWith(t *testing.T, store *memStore, e map[string]string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(context.Background(), args, env(e), &out, &errb, func(func(string) string) (objectStore, error) {
		if store == nil {
			return nil, nil
		}
		return store, nil
	})
	if strings.Contains(out.String()+errb.String(), "super-secret-sk") {
		t.Fatal("secret printed")
	}
	return code, out.String(), errb.String()
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestScanDir(t *testing.T) {
	var skipped []string
	files, err := scanDir(releaseDir(t), func(n string) { skipped = append(skipped, n) })
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 3 || len(skipped) != 1 || skipped[0] != "SHA256SUMS.txt" {
		t.Fatalf("files=%d skipped=%v", len(files), skipped)
	}
	byKind := map[string]releases.Artifact{}
	for _, f := range files {
		byKind[f.Kind] = f.Artifact
	}
	dmg, nsis, msi := byKind[releases.KindDMG], byKind[releases.KindNSIS], byKind[releases.KindMSI]
	if dmg.Platform != "macos" || dmg.Arch != "universal" || dmg.SparkleSignature != "c3BhcmtsZQ==" ||
		dmg.Size != int64(len("dmg bytes 0123456789")) || dmg.SHA256 != sha("dmg bytes 0123456789") {
		t.Errorf("dmg: %+v", dmg)
	}
	if nsis.Platform != "windows" || nsis.Arch != "x86_64" || nsis.TauriSignature != "dGF1cmk=" {
		t.Errorf("nsis: %+v", nsis)
	}
	if msi.Arch != "x86_64" || msi.TauriSignature != "" || msi.SparkleSignature != "" {
		t.Errorf("msi: %+v", msi)
	}
}

func TestScanDirArchesAndErrors(t *testing.T) {
	for name, want := range map[string]string{"Y-1-2-arm64.dmg": "arm64", "Y-1-2-x86_64.dmg": "x86_64"} {
		dir := t.TempDir()
		write(t, dir, name, "x")
		write(t, dir, name+".sparkle-sig", `sparkle:edSignature="QUJD" length="1"`)
		files, err := scanDir(dir, nil)
		if err != nil || files[0].Arch != want || files[0].SparkleSignature != "QUJD" {
			t.Errorf("%s: %+v %v", name, files, err)
		}
	}
	bad := map[string]map[string]string{
		"dmg without sig":        {"Y-1-2-universal.dmg": "x"},
		"dmg with empty sig":     {"Y-1-2-universal.dmg": "x", "Y-1-2-universal.dmg.sparkle-sig": " \n"},
		"setup.exe without sig":  {"Y_1_x64-setup.exe": "x"},
		"dmg without arch":       {"Yapper.dmg": "x", "Yapper.dmg.sparkle-sig": "s"},
		"arm64 windows":          {"Y_1_arm64-setup.exe": "x", "Y_1_arm64-setup.exe.sig": "s"},
		"msi without arch":       {"Y_1.msi": "x"},
		"nothing to publish":     {"notes.txt": "x"},
		"quote in name":          {`Y"-1-universal.dmg`: "x", `Y"-1-universal.dmg.sparkle-sig`: "s"},
		"two universal dmgs (1)": {"A-universal.dmg": "x", "A-universal.dmg.sparkle-sig": "s", "B-universal.dmg": "y", "B-universal.dmg.sparkle-sig": "s"},
	}
	for name, fs := range bad {
		dir := t.TempDir()
		for f, c := range fs {
			write(t, dir, f, c)
		}
		files, err := scanDir(dir, nil)
		if err == nil && name == "two universal dmgs (1)" {
			// scanning succeeds; the release manifest rejects the duplicate slot
			rel := &releases.Release{Schema: 1, Channel: "stable", Version: "1.0.0", Build: "202612061200"}
			for _, f := range files {
				rel.Artifacts = append(rel.Artifacts, f.Artifact)
			}
			err = rel.Validate()
		}
		if err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestPublishOrderAndManifests(t *testing.T) {
	store := newMemStore()
	dir := releaseDir(t)
	notes := filepath.Join(t.TempDir(), "notes.txt")
	write(t, filepath.Dir(notes), "notes.txt", "Faster <sync> & fixes\n\n")

	code, out, errOut := runWith(t, store, credEnv, "--channel", "stable", "--version", "1.3.0", "--build", "202612061200",
		"--commit", "acde6ca", "--notes-file", notes, dir)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	R := "prod/releases/stable"
	want := []string{
		"put " + R + "/builds/202612061200/Yapper-1.3.0-202612061200-universal.dmg",
		"put " + R + "/builds/202612061200/Yapper_1.3.0_x64-setup.exe",
		"put " + R + "/builds/202612061200/Yapper_1.3.0_x64_en-US.msi",
		"put " + R + "/builds/202612061200/release.json",
		"put " + R + "/latest.json",
	}
	if got := store.writes(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("writes:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !strings.Contains(out, "published stable 1.3.0 (build 202612061200) to prod/releases: macos windows") {
		t.Errorf("summary: %s", out)
	}

	rel, err := releases.ParseRelease(store.objects[R+"/builds/202612061200/release.json"])
	if err != nil {
		t.Fatalf("release.json does not parse with the server's reader: %v", err)
	}
	if rel.Notes != "Faster <sync> & fixes" || rel.Commit != "acde6ca" || len(rel.Artifacts) != 3 {
		t.Errorf("release.json: %+v", rel)
	}
	if !bytes.Contains(store.objects[R+"/builds/202612061200/release.json"], []byte("Faster <sync> & fixes")) {
		t.Errorf("notes should be stored unescaped")
	}
	latest, err := releases.ParseLatest(store.objects[R+"/latest.json"])
	if err != nil {
		t.Fatal(err)
	}
	if latest.Platforms["macos"] != "202612061200" || latest.Platforms["windows"] != "202612061200" || latest.Channel != "stable" {
		t.Errorf("latest.json: %+v", latest)
	}
	if string(store.objects[R+"/builds/202612061200/Yapper_1.3.0_x64-setup.exe"]) != "exe bytes" {
		t.Errorf("artifact content not uploaded")
	}
}

func TestStableWindowsReleaseKeepsMacBuild(t *testing.T) {
	store := newMemStore()
	const key = "prod/releases/stable/latest.json"
	store.objects[key] = []byte(`{"schema":1,"channel":"stable","updated_at":"2026-12-01T00:00:00Z","platforms":{"macos":"202612010000","windows":"202612010000"}}`)

	dir := t.TempDir()
	write(t, dir, "Yapper_1.9.1_x64-setup.exe", "exe")
	write(t, dir, "Yapper_1.9.1_x64-setup.exe.sig", "dGF1cmk=")
	write(t, dir, "Yapper_1.9.1_x64_en-US.msi", "msi")
	code, _, errOut := runWith(t, store, credEnv, "--channel", "stable", "--version", "1.9.1", "--build", "202612311200", "--commit", "abc", dir)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	latest, err := releases.ParseLatest(store.objects[key])
	if err != nil {
		t.Fatal(err)
	}
	if latest.Platforms["windows"] != "202612311200" || latest.Platforms["macos"] != "202612010000" {
		t.Fatalf("unexpected stable builds: %+v", latest.Platforms)
	}
}

func TestPublishMergesLatestForThisRunsPlatformsOnly(t *testing.T) {
	store := newMemStore()
	R := "prod/releases/dev"
	store.objects[R+"/latest.json"] = []byte(`{"schema":1,"channel":"dev","updated_at":"2026-12-01T00:00:00Z","platforms":{"macos":"202612010000","windows":"202612010000"}}`)

	dir := t.TempDir()
	write(t, dir, "Yapper-1.3.0-202612061200-arm64.dmg", "dmg")
	write(t, dir, "Yapper-1.3.0-202612061200-arm64.dmg.sparkle-sig", "sig")
	code, _, errOut := runWith(t, store, credEnv, "--channel", "dev", "--version", "1.3.0", "--build", "202612061200", "--commit", "abc", dir)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	latest, _ := releases.ParseLatest(store.objects[R+"/latest.json"])
	if latest.Platforms["macos"] != "202612061200" || latest.Platforms["windows"] != "202612010000" {
		t.Fatalf("merge: %+v", latest.Platforms)
	}
	if latest.UpdatedAt.Before(time.Now().Add(-time.Minute)) {
		t.Errorf("updated_at not refreshed: %v", latest.UpdatedAt)
	}

	// An older build must not move the pointer back; nothing is uploaded.
	before := len(store.writes())
	write(t, dir, "Yapper-1.3.0-202612061200-arm64.dmg", "dmg")
	code, _, errOut = runWith(t, store, credEnv, "--channel", "dev", "--version", "1.2.9", "--build", "202612051200", "--commit", "abc", dir)
	if code == 0 || !strings.Contains(errOut, "newer build 202612061200") {
		t.Fatalf("older build: exit %d: %s", code, errOut)
	}
	if len(store.writes()) != before {
		t.Fatalf("older build uploaded something: %v", store.writes()[before:])
	}
}

func TestPublishMultipart(t *testing.T) {
	store := newMemStore()
	dir := t.TempDir()
	content := strings.Repeat("0123456789", 10) // 100 bytes → 7 parts of 16
	write(t, dir, "Yapper-1.3.0-202612061200-universal.dmg", content)
	write(t, dir, "Yapper-1.3.0-202612061200-universal.dmg.sparkle-sig", "sig")
	files, err := scanDir(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	rel := &releases.Release{Schema: 1, Channel: "stable", Version: "1.3.0", Build: "202612061200", Artifacts: []releases.Artifact{files[0].Artifact}}
	var out, log bytes.Buffer
	p := newPublisher(store, "r", &out, &log)
	p.multipartThreshold, p.partSize = 50, 16
	if err := p.run(context.Background(), rel, files, false); err != nil {
		t.Fatal(err)
	}
	key := "r/stable/builds/202612061200/Yapper-1.3.0-202612061200-universal.dmg"
	if string(store.objects[key]) != content {
		t.Fatalf("reassembled object differs: %q", store.objects[key])
	}
	got := store.writes()
	if got[0] != "init "+key || got[1] != "complete "+key+" (7 parts)" || !strings.HasSuffix(got[2], "release.json") || !strings.HasSuffix(got[3], "latest.json") {
		t.Fatalf("writes: %v", got)
	}
}

func TestPublishFailureLeavesLatestUntouched(t *testing.T) {
	store := newMemStore()
	store.failPut = "release.json"
	var out, log bytes.Buffer
	dir := releaseDir(t)
	files, _ := scanDir(dir, nil)
	rel := &releases.Release{Schema: 1, Channel: "stable", Version: "1.3.0", Build: "202612061200"}
	for _, f := range files {
		rel.Artifacts = append(rel.Artifacts, f.Artifact)
	}
	p := newPublisher(store, "r", &out, &log)
	p.sleep = func(time.Duration) {}
	if err := p.run(context.Background(), rel, files, false); err == nil {
		t.Fatal("expected failure")
	}
	if _, ok := store.objects["r/stable/latest.json"]; ok {
		t.Fatal("latest.json written after a failed release.json")
	}
	fails := 0
	for _, op := range store.writes() {
		if strings.HasPrefix(op, "put-fail") {
			fails++
		}
	}
	if fails != 3 {
		t.Errorf("expected 3 attempts, got %d", fails)
	}
}

func TestDryRun(t *testing.T) {
	store := newMemStore()
	code, out, errOut := runWith(t, store, credEnv, "--dry-run", "--channel", "stable", "--version", "1.3.0", "--build", "202612061200", "--commit", "abc", releaseDir(t))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if w := store.writes(); len(w) != 0 {
		t.Fatalf("dry run wrote: %v", w)
	}
	for _, s := range []string{`"artifacts"`, `"sparkle_signature": "c3BhcmtsZQ=="`, `"platforms"`, "prod/releases/stable/latest.json", "would upload Yapper_1.3.0_x64-setup.exe"} {
		if !strings.Contains(out, s) {
			t.Errorf("dry run output lacks %s:\n%s", s, out)
		}
	}

	// Without any credentials a dry run still works.
	code, out, errOut = runWith(t, nil, map[string]string{}, "--dry-run", "--channel", "dev", "--version", "1.3.0", "--build", "202612061200", "--commit", "abc", releaseDir(t))
	if code != 0 || !strings.Contains(out, `"windows": "202612061200"`) {
		t.Fatalf("dry run without creds: %d %s %s", code, out, errOut)
	}
}

func TestFlagAndEnvErrors(t *testing.T) {
	dir := releaseDir(t)
	base := []string{"--channel", "stable", "--version", "1.3.0", "--build", "202612061200", "--commit", "abc", dir}
	noPrefix := map[string]string{}
	for k, v := range credEnv {
		if k != "RELEASES_OSS_PREFIX" {
			noPrefix[k] = v
		}
	}
	cases := []struct {
		name  string
		store *memStore
		env   map[string]string
		args  []string
		want  string
	}{
		{"bad channel", newMemStore(), credEnv, replace(base, "stable", "beta"), "--channel"},
		{"bad build", newMemStore(), credEnv, replace(base, "202612061200", "2026120612"), "--build"},
		{"bad version", newMemStore(), credEnv, replace(base, "1.3.0", "v1"), "semver"},
		{"no commit", newMemStore(), credEnv, replace(base, "abc", " "), "--commit"},
		{"no creds", nil, map[string]string{"RELEASES_OSS_PREFIX": "p"}, base, "RELEASES_OSS_ENDPOINT"},
		{"no prefix", newMemStore(), noPrefix, base, "RELEASES_OSS_PREFIX"},
		{"no dir", newMemStore(), credEnv, base[:len(base)-1], "usage"},
	}
	for _, c := range cases {
		code, _, errOut := runWith(t, c.store, c.env, c.args...)
		if code == 0 || !strings.Contains(errOut, c.want) {
			t.Errorf("%s: exit %d, stderr %q (want %q)", c.name, code, errOut, c.want)
		}
	}
}

func TestNewOSSStorePartialCredentials(t *testing.T) {
	if s, err := newOSSStore(env(map[string]string{})); s != nil || err != nil {
		t.Fatalf("no creds: %v %v", s, err)
	}
	_, err := newOSSStore(env(map[string]string{"RELEASES_OSS_BUCKET": "b", "RELEASES_OSS_ACCESS_KEY_SECRET": "super-secret-sk"}))
	if err == nil || strings.Contains(err.Error(), "super-secret-sk") || !strings.Contains(err.Error(), "RELEASES_OSS_ENDPOINT") {
		t.Fatalf("partial creds: %v", err)
	}
	s, err := newOSSStore(env(credEnv))
	if err != nil || s == nil {
		t.Fatalf("full creds: %v", err)
	}
}

func replace(args []string, old, new string) []string {
	out := append([]string(nil), args...)
	for i, a := range out {
		if a == old {
			out[i] = new
		}
	}
	return out
}

