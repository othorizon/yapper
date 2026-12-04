package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/blurt/team-server/internal/storage"
)

func TestMockOSSWithRealOSSV4Client(t *testing.T) {
	srv := httptest.NewServer(newMockOSSServer())
	defer srv.Close()

	// Route virtual-hosted bucket requests (test-bucket.oss-local.test) to httptest.Server.
	srvURL, _ := url.Parse(srv.URL)
	client := storage.NewOSSV4Client("cn-hangzhou", "http://oss-local.test", "test-bucket", "ak-ci", "sk-ci")
	client.HTTPClient = &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, network, srvURL.Host)
			},
		},
	}

	ctx := context.Background()
	etag, err := client.PutObject(ctx, "users/u1/test.txt", "text/plain", []byte("hello oss v4"))
	if err != nil {
		t.Fatalf("PutObject failed: %v", err)
	}
	if etag == "" {
		t.Fatalf("expected non-empty ETag")
	}

	got, ct, err := client.GetObject(ctx, "users/u1/test.txt")
	if err != nil {
		t.Fatalf("GetObject failed: %v", err)
	}
	if string(got) != "hello oss v4" || ct != "text/plain" {
		t.Fatalf("unexpected object: %q (%s)", string(got), ct)
	}

	// Test presigned PUT + multipart flow.
	uploadID, err := client.InitMultipart(ctx, "users/u1/multi.bin", "application/octet-stream")
	if err != nil {
		t.Fatalf("InitMultipart failed: %v", err)
	}
	p1URL, err := client.PresignUploadPart("users/u1/multi.bin", uploadID, 1, 5*time.Minute)
	if err != nil {
		t.Fatalf("PresignUploadPart failed: %v", err)
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPut, p1URL, bytes.NewReader([]byte("part-one-")))
	resp, err := client.HTTPClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("upload part 1 failed: %v / %v", err, resp)
	}
	p1ETag := resp.Header.Get("ETag")
	_ = resp.Body.Close()

	p2URL, _ := client.PresignUploadPart("users/u1/multi.bin", uploadID, 2, 5*time.Minute)
	req2, _ := http.NewRequestWithContext(ctx, http.MethodPut, p2URL, bytes.NewReader([]byte("part-two")))
	resp2, err := client.HTTPClient.Do(req2)
	if err != nil || resp2.StatusCode != http.StatusOK {
		t.Fatalf("upload part 2 failed: %v / %v", err, resp2)
	}
	p2ETag := resp2.Header.Get("ETag")
	_ = resp2.Body.Close()

	finalETag, err := client.CompleteMultipart(ctx, "users/u1/multi.bin", uploadID, []storage.CompletedPart{
		{PartNumber: 1, ETag: p1ETag},
		{PartNumber: 2, ETag: p2ETag},
	})
	if err != nil || finalETag == "" {
		t.Fatalf("CompleteMultipart failed: %v (etag=%q)", err, finalETag)
	}
	merged, _, err := client.GetObject(ctx, "users/u1/multi.bin")
	if err != nil || string(merged) != "part-one-part-two" {
		t.Fatalf("unexpected merged multipart object: %q (err=%v)", string(merged), err)
	}
}

func TestMockOIDCWithCoreOSVerifier(t *testing.T) {
	var srv *httptest.Server
	handler, err := newMockOIDCServer("http://placeholder", oidcUser{
		Sub:   "oidc-sub-1",
		Email: "admin@yapper.local",
		Name:  "CI Admin",
	})
	if err != nil {
		t.Fatalf("newMockOIDCServer: %v", err)
	}
	srv = httptest.NewServer(handler)
	defer srv.Close()
	handler.issuer = srv.URL

	ctx := context.Background()
	provider, err := oidc.NewProvider(ctx, srv.URL)
	if err != nil {
		t.Fatalf("oidc.NewProvider: %v", err)
	}
	verifier := provider.Verifier(&oidc.Config{ClientID: "yapper-ci"})
	oauthCfg := &oauth2.Config{
		ClientID:     "yapper-ci",
		ClientSecret: "ci-secret",
		Endpoint:     provider.Endpoint(),
		RedirectURL:  "http://127.0.0.1:8080/auth/callback",
		Scopes:       []string{oidc.ScopeOpenID, "profile", "email"},
	}

	codeVerifier := "ci-test-pkce-verifier-with-sufficient-entropy-123456"
	sum := sha256.Sum256([]byte(codeVerifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	authURL := oauthCfg.AuthCodeURL(
		"state-123",
		oidc.Nonce("nonce-456"),
		oauth2.SetAuthURLParam("code_challenge", challenge),
		oauth2.SetAuthURLParam("code_challenge_method", "S256"),
	)

	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noRedirect.Get(authURL)
	if err != nil {
		t.Fatalf("GET /authorize: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("expected 302, got %d", resp.StatusCode)
	}
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if loc.Query().Get("state") != "state-123" || loc.Query().Get("code") == "" {
		t.Fatalf("unexpected callback redirect: %s", loc)
	}

	tok, err := oauthCfg.Exchange(ctx, loc.Query().Get("code"), oauth2.SetAuthURLParam("code_verifier", codeVerifier))
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	rawID, _ := tok.Extra("id_token").(string)
	idTok, err := verifier.Verify(ctx, rawID)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if idTok.Nonce != "nonce-456" || idTok.Subject != "oidc-sub-1" {
		t.Fatalf("unexpected idToken: nonce=%q sub=%q", idTok.Nonce, idTok.Subject)
	}
}

func TestMockDashScopeEndpoints(t *testing.T) {
	srv := httptest.NewServer(&mockDashScopeServer{})
	defer srv.Close()

	reqBody := `{"model":"qwen3-asr-flash","messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"AAAA"}}]}]}`
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/compatible-mode/v1/chat/completions", strings.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer sk-ci")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("ASR request failed: %v / %v", err, resp)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	usage, _ := parsed["usage"].(map[string]any)
	if usage["seconds"] == nil {
		t.Fatalf("expected ASR usage.seconds, got %v", usage)
	}
}
