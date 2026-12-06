package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestOSSV4PresignURLs(t *testing.T) {
	c := NewOSSV4Client("cn-hangzhou", "https://oss-cn-hangzhou.aliyuncs.com", "my-team-bucket", "LTAI5tTestKey", "TestSecret123")
	if !c.Configured() {
		t.Fatal("expected OSS client configured")
	}
	putURL, headers, err := c.PresignPut("users/u1/screenshots/2026/12/test.png", "image/png", 10*time.Minute)
	if err != nil {
		t.Fatalf("PresignPut failed: %v", err)
	}
	if headers["Content-Type"] != "image/png" {
		t.Fatalf("unexpected content-type header: %v", headers)
	}
	u, err := url.Parse(putURL)
	if err != nil {
		t.Fatalf("invalid presigned URL: %v", err)
	}
	if u.Host != "my-team-bucket.oss-cn-hangzhou.aliyuncs.com" {
		t.Fatalf("unexpected host: %s", u.Host)
	}
	q := u.Query()
	if q.Get("x-oss-signature-version") != "OSS4-HMAC-SHA256" {
		t.Fatalf("missing signature version: %s", putURL)
	}
	if q.Get("x-oss-additional-headers") != "host" {
		t.Fatalf("missing x-oss-additional-headers=host: %s", putURL)
	}
	if !strings.Contains(q.Get("x-oss-credential"), "LTAI5tTestKey/") || !strings.HasSuffix(q.Get("x-oss-credential"), "/cn-hangzhou/oss/aliyun_v4_request") {
		t.Fatalf("bad credential scope: %s", q.Get("x-oss-credential"))
	}
	if len(q.Get("x-oss-signature")) != 64 {
		t.Fatalf("expected 64-hex signature, got %q", q.Get("x-oss-signature"))
	}

	partURL, err := c.PresignUploadPart("users/u1/recording/big.mp4", "upload-xyz", 2, 10*time.Minute)
	if err != nil {
		t.Fatalf("PresignUploadPart failed: %v", err)
	}
	pu, _ := url.Parse(partURL)
	if pu.Query().Get("partNumber") != "2" || pu.Query().Get("uploadId") != "upload-xyz" {
		t.Fatalf("missing multipart query params: %s", partURL)
	}
	if pu.Query().Get("x-oss-additional-headers") != "host" {
		t.Fatalf("missing x-oss-additional-headers=host on upload part: %s", partURL)
	}

	getURL, err := c.PresignGet("users/u1/screenshots/2026/12/test.png", 5*time.Minute)
	if err != nil {
		t.Fatalf("PresignGet failed: %v", err)
	}
	gu, _ := url.Parse(getURL)
	if gu.Query().Get("x-oss-expires") != "300" {
		t.Fatalf("expected 300s expiry in %s", getURL)
	}
	if gu.Query().Get("x-oss-additional-headers") != "host" {
		t.Fatalf("missing x-oss-additional-headers=host on get: %s", getURL)
	}
}

func TestOSSV4PresignDeterministicAndContentTypeBinding(t *testing.T) {
	c := NewOSSV4Client("cn-beijing", "https://oss-cn-beijing.aliyuncs.com", "blurt-team-assets", "LTAI5tTestKey", "TestSecret123")
	fixed := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	putPNG, err := c.presign("PUT", "prod/users/u1/screenshot/test.png", "image/png", nil, 10*time.Minute, fixed)
	if err != nil {
		t.Fatalf("presign PUT png failed: %v", err)
	}
	putJPEG, err := c.presign("PUT", "prod/users/u1/screenshot/test.png", "image/jpeg", nil, 10*time.Minute, fixed)
	if err != nil {
		t.Fatalf("presign PUT jpeg failed: %v", err)
	}
	putEmpty, err := c.presign("PUT", "prod/users/u1/screenshot/test.png", "", nil, 10*time.Minute, fixed)
	if err != nil {
		t.Fatalf("presign PUT empty failed: %v", err)
	}
	if putPNG == putJPEG || putPNG == putEmpty {
		t.Fatalf("expected Content-Type to be bound into OSS V4 canonical headers")
	}

	uPNG, _ := url.Parse(putPNG)
	if uPNG.Query().Get("x-oss-additional-headers") != "host" {
		t.Fatalf("expected x-oss-additional-headers=host, got %q", uPNG.Query().Get("x-oss-additional-headers"))
	}

	// Verify exact OSS V4 CanonicalRequest calculation with content-type + host
	params := map[string]string{
		"x-oss-additional-headers":  "host",
		"x-oss-credential":          "LTAI5tTestKey/20261203/cn-beijing/oss/aliyun_v4_request",
		"x-oss-date":                "20261203T120000Z",
		"x-oss-expires":             "600",
		"x-oss-signature-version":   "OSS4-HMAC-SHA256",
	}
	canonQuery := buildCanonicalQuery(params)
	canonHeaders := "content-type:image/png\nhost:blurt-team-assets.oss-cn-beijing.aliyuncs.com\n"
	canonReq := strings.Join([]string{
		"PUT",
		"/blurt-team-assets/prod/users/u1/screenshot/test.png",
		canonQuery,
		canonHeaders,
		"host",
		"UNSIGNED-PAYLOAD",
	}, "\n")
	sts := strings.Join([]string{
		"OSS4-HMAC-SHA256",
		"20261203T120000Z",
		"20261203/cn-beijing/oss/aliyun_v4_request",
		sha256Hex([]byte(canonReq)),
	}, "\n")
	expectedSig := strings.ToLower(uPNG.Query().Get("x-oss-signature"))
	computedSig := hexEncode(hmacSHA256(c.signingKey("20261203"), sts))
	if expectedSig != computedSig {
		t.Fatalf("signature mismatch: got %s want %s", expectedSig, computedSig)
	}
}

func hexEncode(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, len(b)*2)
	for i, v := range b {
		out[i*2] = digits[v>>4]
		out[i*2+1] = digits[v&0x0f]
	}
	return string(out)
}

func TestOSSV4SignRequestUsesUnsignedPayload(t *testing.T) {
	c := NewOSSV4Client("cn-beijing", "https://oss-cn-beijing.aliyuncs.com", "blurt-team-assets", "LTAI5tTestKey", "TestSecret123")
	fixed := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	payload := []byte("# Handoff Note\n")
	req, err := http.NewRequest(http.MethodPut, "https://blurt-team-assets.oss-cn-beijing.aliyuncs.com/prod/handoff/test.md", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Host = "blurt-team-assets.oss-cn-beijing.aliyuncs.com"
	req.Header.Set("Content-Type", "text/markdown; charset=utf-8")

	c.signRequest(req, "/blurt-team-assets/prod/handoff/test.md", nil, payload, fixed)

	if got := req.Header.Get("x-oss-content-sha256"); got != "UNSIGNED-PAYLOAD" {
		t.Fatalf("expected x-oss-content-sha256=UNSIGNED-PAYLOAD, got %q", got)
	}
	if got := req.Header.Get("x-oss-date"); got != "20261203T120000Z" {
		t.Fatalf("unexpected x-oss-date: %q", got)
	}
	auth := req.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "OSS4-HMAC-SHA256 Credential=LTAI5tTestKey/20261203/cn-beijing/oss/aliyun_v4_request,AdditionalHeaders=host,Signature=") {
		t.Fatalf("unexpected Authorization header: %q", auth)
	}
}

func TestUserPrefixIsolation(t *testing.T) {
	svc := NewService(nil, nil, "team-prefix", 10*time.Minute)
	uid := uuid.MustParse("11111111-2222-3333-4444-555555555555")
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

	key := svc.BuildUserObjectKey(uid, "screenshot", "../../etc/passwd.png", "01ABC", now)
	want := "team-prefix/users/11111111-2222-3333-4444-555555555555/screenshot/2026/12/01ABC.png"
	if key != want {
		t.Fatalf("expected %q, got %q", want, key)
	}
	// Suspicious extension is dropped
	key2 := svc.BuildUserObjectKey(uid, "voice_memo", "clip.wav;rm", "01DEF", now)
	if strings.Contains(key2, ";") || !strings.HasSuffix(key2, "/01DEF") {
		t.Fatalf("expected sanitized extension, got %q", key2)
	}
}

func TestOSSV4DeleteObjectIdempotent(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodDelete {
			t.Errorf("expected DELETE, got %s", r.Method)
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "OSS4-HMAC-SHA256 Credential=LTAI5tTestKey/") {
			t.Errorf("missing OSS4 auth header: %q", r.Header.Get("Authorization"))
		}
		if calls == 1 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	// Point HTTPClient transport to the httptest server regardless of virtual host.
	c := NewOSSV4Client("cn-hangzhou", "http://oss-cn-hangzhou.aliyuncs.com", "my-team-bucket", "LTAI5tTestKey", "TestSecret123")
	srvURL, _ := url.Parse(srv.URL)
	c.HTTPClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			req2 := req.Clone(req.Context())
			req2.URL.Scheme = srvURL.Scheme
			req2.URL.Host = srvURL.Host
			return http.DefaultTransport.RoundTrip(req2)
		}),
	}
	if err := c.DeleteObject(context.Background(), "users/u1/asr-audio/2026/12/04/take-1.wav"); err != nil {
		t.Fatalf("first DeleteObject failed: %v", err)
	}
	if err := c.DeleteObject(context.Background(), "users/u1/asr-audio/2026/12/04/take-1.wav"); err != nil {
		t.Fatalf("404 DeleteObject should be idempotent, got: %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOSSV4PresignGetSignsExtraParams(t *testing.T) {
	c := NewOSSV4Client("cn-beijing", "https://oss-cn-beijing.aliyuncs.com", "blurt-team-assets", "LTAI5tTestKey", "TestSecret123")
	fixed := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	key := "releases/stable/builds/202612061200/Yapper-1.3.0-202612061200-universal.dmg"
	disp := `attachment; filename="Yapper-1.3.0-202612061200-universal.dmg"`

	plain, err := c.presign("GET", key, "", nil, 10*time.Minute, fixed)
	if err != nil {
		t.Fatalf("presign plain: %v", err)
	}
	withDisp, err := c.presign("GET", key, "", map[string]string{
		"response-content-disposition": disp,
		"x-oss-expires":                "1", // must not override the signing params
	}, 10*time.Minute, fixed)
	if err != nil {
		t.Fatalf("presign with params: %v", err)
	}
	if plain == withDisp {
		t.Fatal("expected response-content-disposition to change the signed URL")
	}
	u, _ := url.Parse(withDisp)
	q := u.Query()
	if q.Get("response-content-disposition") != disp {
		t.Fatalf("disposition not carried: %q", q.Get("response-content-disposition"))
	}
	if q.Get("x-oss-expires") != "600" {
		t.Fatalf("x-oss-expires overridden: %q", q.Get("x-oss-expires"))
	}

	params := map[string]string{
		"response-content-disposition": disp,
		"x-oss-additional-headers":     "host",
		"x-oss-credential":             "LTAI5tTestKey/20261206/cn-beijing/oss/aliyun_v4_request",
		"x-oss-date":                   "20261206T120000Z",
		"x-oss-expires":                "600",
		"x-oss-signature-version":      "OSS4-HMAC-SHA256",
	}
	canonReq := strings.Join([]string{
		"GET",
		"/blurt-team-assets/" + key,
		buildCanonicalQuery(params),
		"host:blurt-team-assets.oss-cn-beijing.aliyuncs.com\n",
		"host",
		"UNSIGNED-PAYLOAD",
	}, "\n")
	sts := strings.Join([]string{
		"OSS4-HMAC-SHA256",
		"20261206T120000Z",
		"20261206/cn-beijing/oss/aliyun_v4_request",
		sha256Hex([]byte(canonReq)),
	}, "\n")
	if got, want := q.Get("x-oss-signature"), hexEncode(hmacSHA256(c.signingKey("20261206"), sts)); got != want {
		t.Fatalf("signature mismatch: got %s want %s", got, want)
	}

	// The exported wrapper carries the same parameter.
	live, err := c.PresignGetWithParams(key, 10*time.Minute, map[string]string{"response-content-disposition": disp})
	if err != nil {
		t.Fatalf("PresignGetWithParams: %v", err)
	}
	lu, _ := url.Parse(live)
	if lu.Query().Get("response-content-disposition") != disp {
		t.Fatalf("PresignGetWithParams dropped the disposition: %s", live)
	}
}

func newRedirectedClient(t *testing.T, h http.HandlerFunc) *OSSV4Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := NewOSSV4Client("cn-hangzhou", "http://oss-cn-hangzhou.aliyuncs.com", "my-team-bucket", "LTAI5tTestKey", "TestSecret123")
	srvURL, _ := url.Parse(srv.URL)
	c.HTTPClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			req2 := req.Clone(req.Context())
			req2.URL.Scheme = srvURL.Scheme
			req2.URL.Host = srvURL.Host
			return http.DefaultTransport.RoundTrip(req2)
		}),
	}
	return c
}

func TestOSSV4GetObjectNotFound(t *testing.T) {
	c := newRedirectedClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "NoSuchKey", http.StatusNotFound)
	})
	_, _, err := c.GetObject(context.Background(), "releases/stable/latest.json")
	if !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("expected ErrObjectNotFound, got %v", err)
	}
}

func TestOSSV4UploadPartAndAbort(t *testing.T) {
	var seen []string
	c := newRedirectedClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "OSS4-HMAC-SHA256 Credential=") {
			t.Errorf("missing OSS4 auth header")
		}
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery+" "+string(body))
		if r.Method == http.MethodPut {
			w.Header().Set("ETag", `"abc"`)
		}
		w.WriteHeader(http.StatusOK)
	})
	etag, err := c.UploadPart(context.Background(), "r/a.dmg", "up-1", 2, []byte("chunk"))
	if err != nil || etag != "abc" {
		t.Fatalf("UploadPart = %q, %v", etag, err)
	}
	if err := c.AbortMultipart(context.Background(), "r/a.dmg", "up-1"); err != nil {
		t.Fatalf("AbortMultipart: %v", err)
	}
	want := []string{"PUT /r/a.dmg?partNumber=2&uploadId=up-1 chunk", "DELETE /r/a.dmg?uploadId=up-1 "}
	if strings.Join(seen, "|") != strings.Join(want, "|") {
		t.Fatalf("requests = %q, want %q", seen, want)
	}
}
