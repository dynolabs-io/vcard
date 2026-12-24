package selftest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// vcard is all three services in one, with one thing that can be broken.
type vcard struct {
	mu     sync.Mutex
	cards  map[string]string // id -> name
	owner  map[string]string // id -> device
	photo  []byte
	broken string
	unborn int // probes answered with 503 first
	full   int // new cards answered with 429 first
	asked  []string
}

func (v *vcard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	defer v.mu.Unlock()
	route := r.Method + " " + r.URL.Path
	if r.URL.Path != "/readyz" {
		v.asked = append(v.asked, route)
	}
	device := r.Header.Get("X-Device-Id")
	fail := func() { http.Error(w, "broken\non two lines", http.StatusBadGateway) }
	switch {
	case r.URL.Path == "/readyz":
		if v.broken == "ready" || v.unborn > 0 {
			v.unborn--
			http.Error(w, "not yet", http.StatusServiceUnavailable)
		}
	case route == "POST /v1/cards" && (v.broken == "busy" || v.full > 0):
		v.full--
		w.Header().Set("Retry-After", "1")
		http.Error(w, "busy", http.StatusTooManyRequests)
	case route == "POST /v1/cards":
		var c struct{ Name, DeviceID string }
		if json.NewDecoder(r.Body).Decode(&c) != nil || c.DeviceID != device || c.DeviceID == "" {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		v.cards["id-1"], v.owner["id-1"] = c.Name, device
		if v.broken == "answer of create" { // made, but nobody hears of it
			fail()
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"id-1","slug":"abcd2345","name":"x"}`))
	case route == "GET /v1/cards":
		list := []map[string]string{}
		for id, d := range v.owner {
			if d == device {
				list = append(list, map[string]string{"id": id})
			}
		}
		_ = json.NewEncoder(w).Encode(list)
	case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/v1/cards/"):
		id := strings.TrimPrefix(r.URL.Path, "/v1/cards/")
		if v.owner[id] != device {
			http.Error(w, "not yours", http.StatusForbidden)
			return
		}
		if v.broken == "delete" {
			fail()
			return
		}
		if v.broken != "delete does nothing" {
			delete(v.cards, id)
			delete(v.owner, id)
		}
		w.WriteHeader(http.StatusNoContent)
	case route == "GET /v1/c/abcd2345":
		if len(v.cards) == 0 {
			http.NotFound(w, r)
		}
	case route == "POST /p/abcd2345":
		if v.broken == "store" {
			fail()
			return
		}
		v.photo, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusCreated)
	case route == "GET /p/abcd2345":
		if v.broken == "picture" {
			v.photo = v.photo[1:]
		}
		_, _ = w.Write(v.photo)
	case route == "GET /c/abcd2345":
		if v.broken != "page" {
			_, _ = io.WriteString(w, "<h1>"+v.cards["id-1"]+"</h1>")
		}
	default:
		http.Error(w, "unexpected "+route, http.StatusTeapot)
	}
}

func run(t *testing.T, v *vcard) error {
	t.Helper()
	v.cards, v.owner = map[string]string{}, map[string]string{}
	srv := httptest.NewServer(v)
	defer srv.Close()
	s := tester{api: srv.URL, photos: srv.URL + "/", web: srv.URL, readyTimeout: 200 * time.Millisecond, pause: 10 * time.Millisecond}
	return s.run(t.Context())
}

func TestAllIsWell(t *testing.T) {
	v := &vcard{unborn: 3, full: 1}
	if err := run(t, v); err != nil || len(v.cards) != 0 {
		t.Fatalf("%v, %d cards left", err, len(v.cards))
	}
	if n := len(v.asked); n < 7 || v.asked[n-1] != "GET /v1/cards" {
		t.Errorf("does not look for what is left: %q", v.asked)
	}
}

func TestEveryFaultIsFound(t *testing.T) {
	for broken, want := range map[string]struct {
		message string
		left    int
	}{
		"ready":               {"not ready", 0},
		"answer of create":    {"make a card", 0},
		"busy":                {"make a card", 0},
		"store":               {"store a picture", 0},
		"picture":             {"read the picture", 0},
		"page":                {"open the public page", 0},
		"delete":              {"delete the card", 1},
		"delete does nothing": {"look for the deleted card", 1},
	} {
		v := &vcard{broken: broken}
		err := run(t, v)
		if err == nil || !strings.Contains(err.Error(), want.message) {
			t.Errorf("%s: %v", broken, err)
		}
		if len(v.cards) != want.left {
			t.Errorf("%s: %d cards left", broken, len(v.cards))
		}
		if broken == "delete" && !strings.Contains(err.Error(), "clean up") {
			t.Errorf("%s: nobody learns that a card is left: %v", broken, err)
		}
	}
}

// Stopped in the middle: what was made is deleted all the same.
func TestCleansUpWhenStopped(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	v := &vcard{cards: map[string]string{}, owner: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/p/") {
			_, _ = io.Copy(io.Discard, r.Body) // or the server does not see us hang up
			stop()
			<-r.Context().Done()
			return
		}
		v.ServeHTTP(w, r)
	}))
	defer srv.Close()
	s := tester{api: srv.URL, photos: srv.URL, web: srv.URL, readyTimeout: time.Second, pause: time.Millisecond}
	if err := s.run(ctx); err == nil {
		t.Error("passed although it was stopped")
	}
	if len(v.cards) != 0 {
		t.Errorf("%d cards left", len(v.cards))
	}
}

func TestOneLine(t *testing.T) {
	v := &vcard{cards: map[string]string{}, owner: map[string]string{}}
	srv := httptest.NewServer(v)
	defer srv.Close()
	const pass, fail = "FUNCTION-TEST pass bp-vcard ", "FUNCTION-TEST fail bp-vcard "
	all := []string{"--api", srv.URL, "--photos", srv.URL, "--web=" + srv.URL, "--pass-line", pass, "--fail-line", fail}
	for name, c := range map[string]struct {
		broken string
		args   []string
		code   int
		start  string
	}{
		"well":            {"", all, 0, pass},
		"broken":          {"store", all, 1, fail},
		"nothing given":   {"", nil, 1, "self-test fail "},
		"an address less": {"", append([]string{"--fail-line", fail}, all[2:]...), 1, fail},
		"unknown flag":    {"", append([]string{"--fail-line", fail, "--more"}, all...), 1, fail},
	} {
		v.broken = c.broken
		var out bytes.Buffer
		beside, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
		if err != nil {
			t.Fatal(err)
		}
		before := os.Stderr
		os.Stderr = beside
		code := Main(c.args, &out)
		os.Stderr = before
		beside.Close()
		if more, _ := os.ReadFile(beside.Name()); len(more) != 0 { // a pod has one log
			t.Errorf("%s: also printed %q", name, more)
		}
		line, rest, _ := strings.Cut(out.String(), "\n")
		if code != c.code || rest != "" || !strings.HasPrefix(line, c.start) || len(line) <= len(c.start) {
			t.Errorf("%s: exit %d, printed %q", name, code, out.String())
		}
	}
}
