package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/dynolabs-io/api/shared/assertion"
)

func configured() (string, string) { return "client", "value" }

func TestSignInFlow(t *testing.T) {
	key := assertion.DeriveKey([]byte("0123456789abcdef0123456789abcdef"))
	mux := newMux(newStateStore(), configured, "https://api.example/cb", key,
		func(context.Context, string) (*linkedInProfile, error) {
			return &linkedInProfile{Sub: "victim", Name: "Ada"}, nil
		})
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		return rec
	}

	if rec := get("/oauth/linkedin/authorize?state=s1&redirect=" + url.QueryEscape("https://evil.example/")); rec.Code != 400 {
		t.Fatalf("foreign redirect accepted: %d", rec.Code)
	}
	if rec := get("/oauth/linkedin/authorize?state=s1&redirect=" + url.QueryEscape(appRedirect)); rec.Code != 200 {
		t.Fatalf("authorize: %d %s", rec.Code, rec.Body)
	}
	if rec := get("/oauth/linkedin/result?state=s1&code="); rec.Code != 404 {
		t.Fatalf("result before sign-in: %d", rec.Code)
	}
	rec := get("/oauth/linkedin/callback?state=s1&code=from-linkedin")
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || rec.Code != http.StatusFound || loc.Query().Get("state") != "s1" {
		t.Fatalf("callback: %d %q", rec.Code, loc)
	}
	code := loc.Query().Get("code")
	if len(code) != 32 {
		t.Fatalf("redirect code %q", code)
	}

	// Someone who started the flow knows the state but never sees the code.
	for _, q := range []string{"state=s1", "state=s1&code=guess"} {
		if rec := get("/oauth/linkedin/result?" + q); rec.Code != 404 {
			t.Fatalf("result with %q: %d", q, rec.Code)
		}
	}
	rec = get("/oauth/linkedin/result?state=s1&code=" + code)
	var p linkedInProfile
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || rec.Code != 200 {
		t.Fatalf("result: %d %s", rec.Code, rec.Body)
	}
	if id, err := assertion.Verify(key, p.Assertion, time.Now()); err != nil || id.Sub != "victim" {
		t.Fatalf("assertion: %+v %v", id, err)
	}
	if rec := get("/oauth/linkedin/result?state=s1&code=" + code); rec.Code != 404 {
		t.Fatalf("result served twice: %d", rec.Code)
	}
}
