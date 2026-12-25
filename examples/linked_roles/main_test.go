package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"golang.org/x/oauth2"
)

func TestLinkedRolesPKCE(t *testing.T) {
	original := oauthConfig
	t.Cleanup(func() { oauthConfig = original })
	oauthConfig.ClientID = "app"
	oauthConfig.RedirectURL = "https://example.com/linked-roles-callback"

	start := httptest.NewRecorder()
	startAuthorization(start, httptest.NewRequest("GET", "/linked-roles", nil))
	location, err := start.Result().Location()
	if err != nil {
		t.Fatal(err)
	}
	q := location.Query()
	state, challenge := q.Get("state"), q.Get("code_challenge")
	if state == "" || challenge == "" || q.Get("code_challenge_method") != "S256" || q.Has("code_verifier") {
		t.Fatal("expected state and an S256 challenge on the authorization URL")
	}
	cookies := start.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].SameSite != http.SameSiteLaxMode {
		t.Fatal("expected a secure callback cookie")
	}

	second := httptest.NewRecorder()
	startAuthorization(second, httptest.NewRequest("GET", "/linked-roles", nil))
	next, err := second.Result().Location()
	if err != nil || next.Query().Get("state") == state || next.Query().Get("code_challenge") == challenge {
		t.Fatal("expected fresh state and challenge for each authorization")
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.PostFormValue("client_id") != "app" || r.PostFormValue("code") != "abc" ||
			oauth2.S256ChallengeFromVerifier(r.PostFormValue("code_verifier")) != challenge {
			t.Error("exchange did not match the authorization request")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"access_token":"test","token_type":"Bearer"}`)
	}))
	defer server.Close()
	oauthConfig.Endpoint.TokenURL = server.URL

	for _, query := range []string{"?code=abc&state=wrong", "?code=abc", "?state=" + state} {
		req := httptest.NewRequest("GET", "/linked-roles-callback"+query, nil)
		req.AddCookie(cookies[0])
		if _, err := exchangeCode(httptest.NewRecorder(), req); err == nil {
			t.Fatal("accepted invalid callback")
		}
	}
	req := httptest.NewRequest("GET", "/linked-roles-callback?code=abc&state="+state, nil)
	if _, err := exchangeCode(httptest.NewRecorder(), req); err == nil {
		t.Fatal("accepted callback without cookie")
	}
	req.AddCookie(cookies[0])
	callback := httptest.NewRecorder()
	token, err := exchangeCode(callback, req)
	if err != nil || token.AccessToken != "test" {
		t.Fatalf("exchange failed: %v", err)
	}
	if cleared := callback.Result().Cookies(); len(cleared) != 1 || cleared[0].MaxAge >= 0 || cleared[0].Path != cookies[0].Path {
		t.Fatal("callback did not clear the cookie")
	}
}
