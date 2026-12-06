package server_test

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"
	"time"
)

func TestPortalSessionSurvivesAccessTokenExpiry(t *testing.T) {
	e := newVisibilityEnv(t)
	e.app.Config.AccessTokenTTL = time.Second
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	browser := &http.Client{Jar: jar}
	resp, err := browser.Post(e.ts.URL+"/api/v1/auth/dev-login", "application/json", strings.NewReader(`{"email":"portal@company.test","web_cookie":true}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("login: %d", resp.StatusCode)
	}
	bootstrap := func() *http.Response {
		t.Helper()
		resp, err := browser.Get(e.ts.URL + "/api/v1/bootstrap")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("portal requested sign-in: bootstrap returned %d", resp.StatusCode)
		}
		return resp
	}
	bootstrap()
	time.Sleep(1100 * time.Millisecond)
	bootstrap()

	// Move this isolated session into its renewal window. Both the database
	// expiry and the browser cookie must advance on the next portal request.
	if _, err := e.app.Pool.Exec(context.Background(),
		`UPDATE web_sessions SET expires_at = now() + interval '1 minute'`); err != nil {
		t.Fatal(err)
	}
	renewed := bootstrap().Cookies()
	if len(renewed) != 1 || !renewed[0].HttpOnly || renewed[0].SameSite != http.SameSiteLaxMode || renewed[0].MaxAge != int(e.app.Config.RefreshTokenTTL.Seconds()) {
		t.Fatal("portal request did not renew its HttpOnly cookie")
	}
	var extended bool
	if err := e.app.Pool.QueryRow(context.Background(), `SELECT expires_at > now() + interval '29 days' FROM web_sessions`).Scan(&extended); err != nil || !extended {
		t.Fatalf("server session was not renewed: %v", err)
	}
	resp, err = browser.Post(e.ts.URL+"/api/v1/auth/logout", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("logout: %d", resp.StatusCode)
	}
	// A request from another tab using the same session must now be signed out.
	req, err := http.NewRequest("GET", e.ts.URL+"/api/v1/bootstrap", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(renewed[0])
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("session still active after logout: %d", resp.StatusCode)
	}
}
