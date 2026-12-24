package main

import (
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A sign-in works from the moment both files are there, with what they hold.
func TestLinkedInAppFromFiles(t *testing.T) {
	dir := t.TempDir()
	put := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("LINKEDIN_CLIENT_ID", "from-a-variable")
	t.Setenv("LINKEDIN_CLIENT_SECRET", "v")
	t.Setenv("VCARD_FILES_DIR", dir)
	authorize := func(app credentials) (int, string) {
		rec := httptest.NewRecorder()
		newMux(newStateStore(), app, "https://api.example/cb", nil, nil).ServeHTTP(rec, httptest.NewRequest("GET",
			"/oauth/linkedin/authorize?state=s&redirect="+url.QueryEscape(appRedirect), nil))
		return rec.Code, rec.Body.String()
	}

	app, err := linkedInApp()
	if err != nil {
		t.Fatal(err)
	}
	if code, body := authorize(app); code != 200 || !strings.Contains(body, "client_id=from-a-variable") {
		t.Errorf("today's variables: %d %s", code, body)
	}

	t.Setenv("LINKEDIN_ENABLED", "true")
	if app, err = linkedInApp(); err != nil {
		t.Fatal(err)
	}
	put("linkedin-id", "from-a-file\n")
	if code, _ := authorize(app); code != 503 || !stub(app) {
		t.Errorf("without linkedin-value: %d", code)
	}
	put("linkedin-value", "p@ss/word\n")
	if code, body := authorize(app); code != 200 || !strings.Contains(body, "client_id=from-a-file&") && !strings.Contains(body, `client_id=from-a-file\u0026`) {
		t.Errorf("with both: %d %s", code, body)
	}
	if id, value := app(); id != "from-a-file" || value != "p@ss/word" {
		t.Errorf("%q %q", id, value)
	}
	put("linkedin-value", "renewed")
	if _, value := app(); value != "renewed" {
		t.Errorf("a renewed value is not used: %q", value)
	}

	t.Setenv("LINKEDIN_ENABLED", "false")
	if app, err = linkedInApp(); err != nil || !stub(app) {
		t.Errorf("switched off: %v", err)
	}
}
