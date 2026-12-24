package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 404 makes a reader throw the link away, so it is said only when vcard-api
// has no such card.
func TestAnswersFollowVcardAPI(t *testing.T) {
	status, body := 0, ""
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/internal/scan-events" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "17")
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer api.Close()
	ask := func(base, method, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader("email=a%40example.com"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		newMux(base).ServeHTTP(rec, r)
		return rec
	}
	const card = `{"slug":"abcd2345","name":"Ada"}`
	for _, c := range []struct {
		method, path string
		status       int
		body         string
		want         int
	}{
		{"GET", "/c/abcd2345", 200, card, 200},
		{"GET", "/c/abcd2345", 404, "secret", 404},
		{"GET", "/c/abcd2345", 500, "secret", 502},
		{"GET", "/c/abcd2345", 200, "no JSON", 502},
		{"GET", "/c/abcd2345/save.vcf", 200, card, 200},
		{"GET", "/c/abcd2345/save.vcf", 404, "secret", 404},
		{"GET", "/c/abcd2345/save.vcf", 503, "secret", 502},
		{"POST", "/c/abcd2345/lead", 201, "{}", 200},
		{"POST", "/c/abcd2345/lead", 400, "secret", 400},
		{"POST", "/c/abcd2345/lead", 404, "secret", 404},
		{"POST", "/c/abcd2345/lead", 429, "secret", 429},
		{"POST", "/c/abcd2345/lead", 500, "secret", 502},
	} {
		status, body = c.status, c.body
		if rec := ask(api.URL, c.method, c.path); rec.Code != c.want || strings.Contains(rec.Body.String(), "secret") {
			t.Errorf("%s %s, vcard-api %d: %d, want %d", c.method, c.path, c.status, rec.Code, c.want)
		} else if rec.Code == 429 && rec.Header().Get("Retry-After") != "17" {
			t.Errorf("Retry-After %q", rec.Header().Get("Retry-After"))
		}
	}
	for _, r := range [][2]string{{"GET", "/c/abcd2345"}, {"GET", "/c/abcd2345/save.vcf"}, {"POST", "/c/abcd2345/lead"}} {
		if rec := ask("http://127.0.0.1:1", r[0], r[1]); rec.Code != 502 || strings.Contains(rec.Body.String(), "127.0.0.1") {
			t.Errorf("%s %s, vcard-api down: %d %s", r[0], r[1], rec.Code, rec.Body)
		}
	}
}

// The page asks strangers for name and address: the notice is linked there, and
// only where the installation has one.
func TestPrivacyLink(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"slug":"abcd2345","name":"Ada"}`))
	}))
	defer api.Close()
	for _, url := range []string{"", "https://example.com/privacy/"} {
		t.Setenv("PRIVACY_URL", url)
		rec := httptest.NewRecorder()
		newMux(api.URL).ServeHTTP(rec, httptest.NewRequest("GET", "/c/abcd2345", nil))
		body := rec.Body.String()
		if rec.Code != 200 || !strings.Contains(body, "<h1>Ada</h1>") {
			t.Fatalf("PRIVACY_URL %q: %d %s", url, rec.Code, body)
		}
		if got := strings.Contains(body, `<a href="https://example.com/privacy/">How these details are used</a>`); got != (url != "") {
			t.Errorf("PRIVACY_URL %q: link on the page: %v", url, got)
		}
		if url == "" && strings.Contains(body, "How these details are used") {
			t.Error("no PRIVACY_URL, and a link that leads nowhere is on the page")
		}
	}
}
