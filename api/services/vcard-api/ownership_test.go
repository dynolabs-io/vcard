package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dynolabs-io/api/services/vcard-api/auth"
	"github.com/dynolabs-io/api/services/vcard-api/cards"
	"github.com/dynolabs-io/api/services/vcard-api/enrich"
	"github.com/dynolabs-io/api/services/vcard-api/leads"
	"github.com/dynolabs-io/api/services/vcard-api/reports"
	"github.com/dynolabs-io/api/services/vcard-api/scans"
	"github.com/dynolabs-io/api/services/vcard-api/users"
	"github.com/dynolabs-io/api/services/vcard-api/wallet"
	"github.com/dynolabs-io/api/shared/assertion"
)

var testSecret = []byte("0123456789abcdef0123456789abcdef")

type env struct {
	t   *testing.T
	db  *sql.DB
	h   http.Handler
	mux *http.ServeMux // behind h, without the sessions
	v   *auth.Verifier

	photos      *photoCDN
	cleanPhotos func() // works off the image deletions that are due
}

// photoCDN stands in for photo-cdn and the storage behind it. Like the real
// service it lets vcard-api decide, on the credentials it was sent.
type photoCDN struct {
	*httptest.Server
	mu      sync.Mutex
	down    bool
	asked   int
	deleted map[string]int // slug -> confirmed deletions
	hold    func()         // runs between the permission and the deletion
}

func newPhotoCDN(t *testing.T, api func() http.Handler) *photoCDN {
	p := &photoCDN{deleted: map[string]int{}}
	mux := http.NewServeMux()
	mux.HandleFunc("DELETE /p/{slug}", func(w http.ResponseWriter, r *http.Request) {
		slug := r.PathValue("slug")
		check := httptest.NewRequest("GET", "/v1/c/"+slug+"/access", nil)
		for _, k := range []string{"Authorization", cards.DeviceHeader} {
			if v := r.Header.Get(k); v != "" {
				check.Header.Set(k, v)
			}
		}
		rec := httptest.NewRecorder()
		api().ServeHTTP(rec, check)
		if p.hold != nil {
			p.hold()
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		p.asked++
		switch {
		case rec.Code != http.StatusNoContent:
			w.WriteHeader(rec.Code)
		case p.down:
			w.WriteHeader(http.StatusBadGateway)
		default:
			p.deleted[slug]++
			w.WriteHeader(http.StatusNoContent)
		}
	})
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	return p
}

func (p *photoCDN) setDown(down bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down = down
}

func (p *photoCDN) deletions(slug string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.deleted[slug]
}

func (p *photoCDN) requests() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.asked
}

func setup(t *testing.T) *env {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("TEST_DATABASE_URL must be set in CI")
		}
		t.Skip("TEST_DATABASE_URL not set")
	}
	db, err := openDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := prepare(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	// The tests share one database: start without images of earlier tests.
	if _, err := db.Exec(`DELETE FROM photo_deletions`); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	e := &env{t: t, db: db, mux: mux, v: auth.New("io.dynolabs.vcard", testSecret)}
	e.photos = newPhotoCDN(t, func() http.Handler { return e.h })
	cleaner := &cards.PhotoCleaner{DB: db, PhotoCDN: e.photos.URL, Key: assertion.DerivePhotoKey(testSecret)}
	e.cleanPhotos = func() { cleaner.CleanDue(context.Background()) }
	repo, accounts := cards.NewRepo(db), users.NewRepo(db)
	e.h = e.v.Sessions(accounts, mux)
	(&cards.Handlers{Repo: repo, AuthVerify: auth.UserID, PhotoKey: cleaner.Key}).Mount(mux)
	(&auth.Handlers{V: e.v, Users: accounts, Cards: repo, LinkedInKey: assertion.DeriveKey(testSecret)}).Mount(mux)
	(&leads.Handlers{Repo: leads.NewRepo(db), AuthVerify: auth.UserID}).Mount(mux)
	(&scans.Handlers{Repo: scans.NewRepo(db), AuthVerify: auth.UserID}).Mount(mux)
	(&reports.Handlers{Repo: reports.NewRepo(db), AuthVerify: auth.UserID}).Mount(mux)
	(&enrich.Handlers{LinkedIn: enrich.NewLinkedInClient("", "", ""), AuthVerify: auth.UserID}).Mount(mux)
	(&wallet.Handlers{Repo: wallet.NewRepo(db), AuthToken: "wallet-token"}).Mount(mux)
	return e
}

// walletToken is what a pass carries for its web-service calls.
func walletToken(serial string) string { return assertion.WalletToken("wallet-token", serial) }

type who struct{ token, device string }

func (e *env) do(w who, method, path, body string) (int, []byte) {
	e.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if w.token != "" {
		r.Header.Set("Authorization", "Bearer "+w.token)
	}
	if w.device != "" {
		r.Header.Set(cards.DeviceHeader, w.device)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, r)
	b, _ := io.ReadAll(rec.Body)
	return rec.Code, b
}

func (e *env) want(status int, w who, method, path, body string) []byte {
	e.t.Helper()
	got, b := e.do(w, method, path, body)
	if got != status {
		e.t.Fatalf("%s %s: got %d %s, want %d", method, path, got, b, status)
	}
	return b
}

func (e *env) card(b []byte) cards.Card {
	e.t.Helper()
	var c cards.Card
	if err := json.Unmarshal(b, &c); err != nil {
		e.t.Fatal(err)
	}
	return c
}

func (e *env) signIn(sub string) who {
	e.t.Helper()
	sub = e.t.Name() + "/" + sub
	tok, err := assertion.Sign(assertion.DeriveKey(testSecret), assertion.LinkedIn{Sub: sub, Name: sub}, time.Now())
	if err != nil {
		e.t.Fatal(err)
	}
	var out struct{ Token string }
	b := e.want(200, who{}, "POST", "/v1/auth/linkedin", `{"assertion":"`+tok+`"}`)
	if err := json.Unmarshal(b, &out); err != nil || out.Token == "" {
		e.t.Fatalf("no session: %s", b)
	}
	return who{token: out.Token}
}

func (e *env) count(q string, args ...any) (n int) {
	e.t.Helper()
	if err := e.db.QueryRow(q, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestUnclaimedCardBelongsToItsDevice(t *testing.T) {
	e := setup(t)
	owner := who{device: "device-owner"}
	c := e.card(e.want(201, owner, "POST", "/v1/cards", `{"name":"Ada","deviceId":"device-owner","slug":"chosen","userId":"x"}`))
	if c.Slug == "chosen" || c.UserID != "" {
		t.Fatalf("client set server-managed fields: %+v", c)
	}
	path := "/v1/cards/" + c.ID
	access := "/v1/c/" + c.Slug + "/access"

	for name, w := range map[string]who{
		"anonymous":    {},
		"other device": {device: "device-other"},
		"signed in":    e.signIn("stranger"),
	} {
		t.Run(name, func(t *testing.T) {
			e.t = t
			e.want(403, w, "PATCH", path, `{"name":"Mallory"}`)
			e.want(403, w, "PATCH", path, `{"unknown":1}`)
			e.want(403, w, "DELETE", path, ``)
			e.want(403, w, "GET", access, ``)
			for _, p := range []string{path, "/v1/c/" + c.Slug} {
				if b := string(e.want(200, w, "GET", p, ``)); strings.Contains(b, "device-owner") {
					t.Errorf("GET %s leaks the device id: %s", p, b)
				}
			}
		})
	}
	e.t = t
	e.cleanPhotos()
	if e.photos.requests() != 0 {
		t.Fatal("a refused delete reached the photos")
	}

	e.want(204, owner, "GET", access, ``)
	if got := e.card(e.want(200, owner, "PATCH", path, `{"title":"Countess"}`)); got.Title != "Countess" || got.Name != "Ada" {
		t.Fatalf("owner patch: %+v", got)
	}
	e.want(204, owner, "DELETE", path, ``)
	e.want(404, owner, "DELETE", path, ``)
	e.cleanPhotos()
	if n := e.photos.deletions(c.Slug); n != 1 {
		t.Fatalf("photos deleted %d times", n)
	}
}

func TestClaimedCardBelongsToItsUser(t *testing.T) {
	e := setup(t)
	device := who{device: "device-claim"}
	c := e.card(e.want(201, device, "POST", "/v1/cards", `{"name":"Ada","deviceId":"device-claim"}`))
	owner := e.signIn("owner")
	e.want(200, owner, "POST", "/v1/cards/claim", `{"deviceId":"device-claim"}`)
	path := "/v1/cards/" + c.ID

	other := e.signIn("other")
	for _, w := range []who{{}, device, other} {
		e.want(403, w, "PATCH", path, `{"name":"Mallory"}`)
		e.want(403, w, "DELETE", path, ``)
		e.want(403, w, "GET", "/v1/c/"+c.Slug+"/access", ``)
		if b := string(e.want(200, w, "GET", path, ``)); strings.Contains(b, "userId") || strings.Contains(b, "device-claim") {
			t.Errorf("card leaks its owner: %s", b)
		}
	}
	e.cleanPhotos()
	if e.photos.requests() != 0 {
		t.Fatal("a refused delete reached the photos")
	}
	// Any account could once overwrite or read any card through a merge.
	for _, winner := range []string{"local", "remote"} {
		b := e.want(200, other, "POST", "/v1/cards/claim",
			`{"conflicts":[{"slug":"`+c.Slug+`","winner":"`+winner+`","local":{"name":"Mallory","label":"x"}}]}`)
		if strings.Contains(string(b), c.ID) {
			t.Fatalf("merge %q reached someone else's card: %s", winner, b)
		}
	}
	// A merge without the local card must not crash the request.
	e.want(200, owner, "POST", "/v1/cards/claim", `{"conflicts":[{"slug":"`+c.Slug+`","winner":"local"}]}`)
	if got := e.card(e.want(200, owner, "GET", path, ``)); got.Name != "Ada" {
		t.Fatalf("card changed: %+v", got)
	}

	b := e.want(200, owner, "POST", "/v1/cards/claim",
		`{"conflicts":[{"slug":"`+c.Slug+`","winner":"local","local":{"name":"Ada L","label":"Work","template":"mono"}}]}`)
	if !strings.Contains(string(b), "Ada L") {
		t.Fatalf("owner merge had no effect: %s", b)
	}
	e.want(200, owner, "PATCH", path, `{"name":"Ada Lovelace"}`)
	e.want(204, owner, "DELETE", path, ``)
}

func TestCardRequestErrors(t *testing.T) {
	e := setup(t)
	owner := who{device: "device-err"}
	c := e.card(e.want(201, owner, "POST", "/v1/cards", `{"name":"Ada","deviceId":"device-err"}`))
	path := "/v1/cards/" + c.ID
	e.want(400, who{}, "POST", "/v1/cards", `{"name":"Ownerless"}`)
	e.want(404, owner, "PATCH", "/v1/cards/not-a-uuid", `{"name":"x"}`)
	e.want(404, owner, "PATCH", "/v1/cards/00000000-0000-0000-0000-000000000000", `{"name":"x"}`)
	e.want(404, owner, "GET", "/v1/c/nosuchcard/access", ``)
	e.want(400, owner, "PATCH", path, `{"name":null}`)
	e.want(400, owner, "PATCH", path, `{"name":""}`)
	e.want(400, owner, "PATCH", path, `{"title":7}`)
	if got := e.card(e.want(200, owner, "PATCH", path, `{"title":null}`)); got.Title != "" {
		t.Fatalf("title not cleared: %+v", got)
	}
}

func TestLinkedInSignInNeedsASignedAssertion(t *testing.T) {
	e := setup(t)
	forged, _ := assertion.Sign(assertion.DeriveKey([]byte("guess")), assertion.LinkedIn{Sub: "victim"}, time.Now())
	e.want(401, who{}, "POST", "/v1/auth/linkedin", `{"sub":"victim","name":"Mallory"}`)
	e.want(401, who{}, "POST", "/v1/auth/linkedin", `{"sub":"victim","assertion":"`+forged+`"}`)
	if n := e.count(`SELECT count(*) FROM users WHERE linkedin_sub = 'victim'`); n != 0 {
		t.Fatalf("a forged sign-in created %d users", n)
	}
}

func TestDeleteAccountErasesOnlyTheCaller(t *testing.T) {
	e := setup(t)
	leaver, stayer := e.signIn("leaver"), e.signIn("stayer")
	gone := e.card(e.want(201, leaver, "POST", "/v1/cards", `{"name":"Gone"}`))
	kept := e.card(e.want(201, stayer, "POST", "/v1/cards", `{"name":"Kept"}`))
	for _, s := range []string{gone.Slug, kept.Slug} {
		e.want(201, who{}, "POST", "/v1/leads", `{"targetSlug":"`+s+`","fromEmail":"a@example.com"}`)
		e.want(204, who{}, "POST", "/v1/internal/scan-events", `{"targetSlug":"`+s+`","kind":"vcf"}`)
	}

	e.want(401, who{}, "DELETE", "/v1/users/me", ``)
	e.want(204, leaver, "DELETE", "/v1/users/me", ``)

	e.want(404, who{}, "GET", "/v1/c/"+gone.Slug, ``)
	e.want(401, leaver, "GET", "/v1/users/me", ``)
	e.want(200, who{}, "GET", "/v1/c/"+kept.Slug, ``)
	for _, table := range []string{"leads", "scan_events"} {
		q := `SELECT count(*) FROM ` + table + ` WHERE target_slug = $1`
		if g, k := e.count(q, gone.Slug), e.count(q, kept.Slug); g != 0 || k != 1 {
			t.Errorf("%s: %d rows left for the deleted account, %d for the other", table, g, k)
		}
	}
	e.cleanPhotos()
	if g, k := e.photos.deletions(gone.Slug), e.photos.deletions(kept.Slug); g != 1 || k != 0 {
		t.Errorf("photos deleted: %d times for the deleted account, %d for the other", g, k)
	}
}

func TestScanEventsAreInternal(t *testing.T) {
	e := setup(t)
	r := httptest.NewRequest("POST", "/v1/internal/scan-events", strings.NewReader(`{"targetSlug":"outsider","kind":"vcf"}`))
	r.Header.Set("X-Forwarded-For", "203.0.113.9")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, r)
	if rec.Code != 404 || e.count(`SELECT count(*) FROM scan_events WHERE target_slug = 'outsider'`) != 0 {
		t.Fatalf("outside request accepted: %d", rec.Code)
	}
}
