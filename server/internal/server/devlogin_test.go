package server_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/blurt/team-server/internal/auth"
)

const devLoginEndpoint = "/api/v1/auth/dev-login"

func devLogin(t *testing.T, baseURL, email, displayName string) auth.TokenAuthResponse {
	t.Helper()
	return devLoginWithClient(t, http.DefaultClient, baseURL, auth.DevLoginRequest{
		Email:       email,
		DisplayName: displayName,
	})
}

func devLoginWithClient(t *testing.T, client *http.Client, baseURL string, reqBody auth.DevLoginRequest) auth.TokenAuthResponse {
	t.Helper()
	out, err := postDevLogin(client, baseURL, reqBody)
	if err != nil {
		t.Fatalf("dev-login %s failed: %v", reqBody.Email, err)
	}
	return out
}

func postDevLogin(client *http.Client, baseURL string, reqBody auth.DevLoginRequest) (auth.TokenAuthResponse, error) {
	rawReq, err := json.Marshal(reqBody)
	if err != nil {
		return auth.TokenAuthResponse{}, err
	}
	resp, err := client.Post(baseURL+devLoginEndpoint, "application/json", bytes.NewReader(rawReq))
	if err != nil {
		return auth.TokenAuthResponse{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return auth.TokenAuthResponse{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return auth.TokenAuthResponse{}, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out auth.TokenAuthResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return auth.TokenAuthResponse{}, fmt.Errorf("decode response: %w", err)
	}
	if out.Tokens == nil || out.Tokens.AccessToken == "" {
		return auth.TokenAuthResponse{}, fmt.Errorf("response missing tokens.access_token: %s", strings.TrimSpace(string(body)))
	}
	if out.User == nil || out.User.UserID == uuid.Nil {
		return auth.TokenAuthResponse{}, fmt.Errorf("response missing user.id: %s", strings.TrimSpace(string(body)))
	}
	return out, nil
}

func TestDevLoginHelperDecodesTokenAuthResponse(t *testing.T) {
	wantUserID := uuid.New()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != devLoginEndpoint {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		var req auth.DevLoginRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if req.Email != "alice@example.com" || req.DisplayName != "Alice" {
			t.Fatalf("unexpected request payload: %+v", req)
		}
		_ = json.NewEncoder(w).Encode(auth.TokenAuthResponse{
			OK: true,
			Tokens: &auth.TokenPair{
				AccessToken:  "jwt-access",
				RefreshToken: "jwt-refresh",
				TokenType:    "Bearer",
			},
			User: &auth.Principal{
				UserID:      wantUserID,
				Email:       req.Email,
				DisplayName: req.DisplayName,
				Role:        "admin",
			},
		})
	}))
	defer ts.Close()

	got := devLogin(t, ts.URL, "alice@example.com", "Alice")
	if got.Tokens.AccessToken != "jwt-access" || got.Tokens.RefreshToken != "jwt-refresh" {
		t.Fatalf("unexpected tokens: %+v", got.Tokens)
	}
	if got.User.UserID != wantUserID || got.User.Role != "admin" {
		t.Fatalf("unexpected user: %+v", got.User)
	}
}

func TestDevLoginHelperRejectsFlatTokenShape(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"access_token":"top-level-wrong-shape"}`))
	}))
	defer ts.Close()

	_, err := postDevLogin(http.DefaultClient, ts.URL, auth.DevLoginRequest{Email: "bob@example.com"})
	if err == nil || !strings.Contains(err.Error(), "tokens.access_token") {
		t.Fatalf("expected error naming tokens.access_token, got %v", err)
	}
}

func TestIntegrationTestsUseTypedDevLogin(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read server test dir: %v", err)
	}
	fset := token.NewFileSet()
	var violations []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, "_test.go") || name == "devlogin_test.go" {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(".", name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			val, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			if strings.Contains(val, devLoginEndpoint) {
				pos := fset.Position(lit.Pos())
				violations = append(violations, fmt.Sprintf("%s:%d: use devLogin(t, baseURL, email, displayName) instead of raw %q", name, pos.Line, devLoginEndpoint))
			}
			return true
		})
	}
	if len(violations) > 0 {
		t.Fatalf("untyped dev-login calls found (prevents map[string]any token-extraction panics):\n%s", strings.Join(violations, "\n"))
	}
}
