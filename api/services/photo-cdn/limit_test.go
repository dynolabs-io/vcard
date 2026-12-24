package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/dynolabs-io/api/shared/limit"
)

func TestStrangersUploadsAreLimited(t *testing.T) {
	signedIn := false
	code := http.StatusNoContent
	owner := func(*http.Request, string) (int, bool) { return code, signedIn }
	photos := memStore{m: map[string][]byte{}}
	mux := newMux(photos, owner, "", limit.New("photo", 2))
	upload := func(want int) {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", "/p/abcd2345", bytes.NewReader(png)))
		if rec.Code != want || (want == 429) != (rec.Header().Get("Retry-After") != "") {
			t.Errorf("%d, Retry-After %q, want %d", rec.Code, rec.Header().Get("Retry-After"), want)
		}
	}
	code = http.StatusForbidden
	for range 5 { // stores nothing, so it uses up nothing
		upload(403)
	}
	code = http.StatusNoContent
	upload(201)
	upload(201)
	upload(429)
	signedIn = true
	upload(201)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/p/abcd2345", nil))
	if b, _ := io.ReadAll(rec.Body); rec.Code != 200 || !bytes.Equal(b, png) {
		t.Errorf("reading is not a write: %d", rec.Code)
	}
}

func TestOwnerCheckLearnsWhoIsSignedIn(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer good" {
			w.Header().Set(limit.SessionHeader, "valid")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer api.Close()
	for token, want := range map[string]bool{"good": true, "made-up": false} {
		r := httptest.NewRequest("POST", "/p/abcd2345", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set(limit.SessionHeader, "valid") // a caller's word counts for nothing
		if code, signedIn := ownerCheck(api.URL)(r, "abcd2345"); code != 204 || signedIn != want {
			t.Errorf("%s: %d, signed in %v", token, code, signedIn)
		}
	}
}
