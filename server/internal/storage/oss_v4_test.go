package storage

import (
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

	getURL, err := c.PresignGet("users/u1/screenshots/2026/12/test.png", 5*time.Minute)
	if err != nil {
		t.Fatalf("PresignGet failed: %v", err)
	}
	if !strings.Contains(getURL, "x-oss-expires=300") {
		t.Fatalf("expected 300s expiry in %s", getURL)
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
