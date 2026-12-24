package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dynolabs-io/api/services/vcard-api/users"
)

func TestStrangersAreLimited(t *testing.T) {
	quiet(t)
	e := setup(t)
	owner := who{device: "device-limit"}
	c := e.card(e.want(201, owner, "POST", "/v1/cards", `{"name":"Ada","deviceId":"device-limit"}`))
	user := e.signIn("member")
	limited := func(perMinute int) {
		e.h = e.v.Sessions(users.NewRepo(e.db), limitStrangers(e.mux, perMinute))
	}
	routes := []struct {
		path, body string
		status     int
	}{
		{"/v1/cards", `{"name":"Ada","deviceId":"device-limit"}`, 201},
		{"/v1/leads", `{"targetSlug":"` + c.Slug + `","fromEmail":"a@example.com"}`, 201},
		{"/v1/internal/scan-events", `{"targetSlug":"` + c.Slug + `","kind":"profile"}`, 204},
	}

	limited(0)
	for range 5 {
		for _, r := range routes {
			e.want(r.status, owner, "POST", r.path, r.body)
		}
	}
	limited(2)
	outside := httptest.NewRequest("POST", "/v1/internal/scan-events", strings.NewReader(routes[2].body))
	outside.Header.Set("X-Forwarded-For", "192.0.2.1")
	for range 5 { // uses up nothing: it is refused anyway
		rec := httptest.NewRecorder()
		if e.h.ServeHTTP(rec, outside); rec.Code != 404 {
			t.Errorf("a scan event from outside: %d", rec.Code)
		}
	}
	for _, r := range routes { // each route has a total of its own
		e.want(r.status, owner, "POST", r.path, r.body)
		e.want(r.status, who{device: "another"}, "POST", r.path, r.body)
		e.want(429, who{device: "a-third"}, "POST", r.path, r.body)
		e.want(429, who{token: "made-up"}, "POST", r.path, r.body)
		e.want(r.status, user, "POST", r.path, r.body)
	}
	e.want(200, owner, "PATCH", "/v1/cards/"+c.ID, `{"title":"Countess"}`)
	e.want(200, owner, "GET", "/v1/cards", ``)
	e.want(204, owner, "DELETE", "/v1/cards/"+c.ID, ``)
}

// photo-cdn learns here whose upload counts as a stranger's.
func TestAccessTellsWhoIsSignedIn(t *testing.T) {
	e := setup(t)
	c := e.card(e.want(201, who{}, "POST", "/v1/cards", `{"name":"Ada","deviceId":"device-access"}`))
	user := e.signIn("member")
	for name, r := range map[string]struct {
		w      who
		status int
		want   string
	}{
		"the device":              {who{device: "device-access"}, 204, ""},
		"with a made-up session":  {who{device: "device-access", token: "made-up"}, 204, ""},
		"signed in on the device": {who{device: "device-access", token: user.token}, 204, "valid"},
		"signed in, not theirs":   {user, 403, ""},
	} {
		for _, method := range []string{"GET", "POST"} { // POST before an upload
			req := httptest.NewRequest(method, "/v1/c/"+c.Slug+"/access", nil)
			req.Header.Set("X-Device-Id", r.w.device)
			req.Header.Set("Authorization", "Bearer "+r.w.token)
			rec := httptest.NewRecorder()
			e.h.ServeHTTP(rec, req)
			if got := rec.Header().Get("X-Vcard-Session"); rec.Code != r.status || got != r.want {
				t.Errorf("%s, %s: %d, session %q", name, method, rec.Code, got)
			}
		}
	}
}
