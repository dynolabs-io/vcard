package main

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dynolabs-io/api/services/vcard-api/leads"
	"github.com/dynolabs-io/api/services/vcard-api/scans"
	"github.com/dynolabs-io/api/shared/assertion"
)

// A session outlives its account by up to a year. It must be worth nothing.
func TestSessionOfADeletedAccount(t *testing.T) {
	e := setup(t)
	u := e.signIn("u")
	e.want(204, u, "DELETE", "/v1/users/me", ``)
	withDevice := who{token: u.token, device: "ghost"}
	for _, w := range []who{u, withDevice} {
		for _, r := range [][3]string{
			{"POST", "/v1/cards", `{"name":"Ghost","deviceId":"ghost"}`},
			{"POST", "/v1/cards", `{"name":"Ghost"}`},
			{"POST", "/v1/cards/claim", `{"deviceId":"ghost"}`},
			{"POST", "/v1/cards/claim", `{"conflicts":[{"slug":"x","winner":"both","local":{"name":"Ghost"}}]}`},
			{"GET", "/v1/users/me", ``}, {"DELETE", "/v1/users/me", ``},
			{"GET", "/v1/inbox/reach?slug=x", ``}, {"GET", "/v1/leads", ``}, {"DELETE", "/v1/leads/x", ``},
			{"POST", "/v1/reports", `{"kind":"lead","id":"x"}`},
			{"POST", "/v1/scans", `{"targetSlug":"abcd"}`}, {"GET", "/v1/scans", ``},
			{"PATCH", "/v1/scans/x", `{}`}, {"DELETE", "/v1/scans/x", ``},
			{"GET", "/v1/scans/inbox", ``}, {"GET", "/v1/scans/connections", ``},
			{"GET", "/v1/blocks", ``}, {"POST", "/v1/blocks", `{"userId":"x"}`}, {"DELETE", "/v1/blocks/x", ``},
			{"POST", "/v1/enrich/linkedin", `{"vanity":"x"}`},
		} {
			if code, b := e.do(w, r[0], r[1], r[2]); code != 401 {
				t.Errorf("%s %s with device %q: %d %s", r[0], r[1], w.device, code, b)
			}
		}
	}
	if n := e.count(`SELECT count(*) FROM cards WHERE name = 'Ghost'`); n != 0 {
		t.Errorf("%d cards were created", n)
	}
	e.want(401, u, "GET", "/v1/cards", ``)
	// The device keeps its own unclaimed cards: they need no account.
	c := e.card(e.want(201, who{device: "ghost"}, "POST", "/v1/cards", `{"name":"Device","deviceId":"ghost"}`))
	if b := e.want(200, withDevice, "GET", "/v1/cards", ``); !strings.Contains(string(b), c.ID) {
		t.Errorf("device cards: %s", b)
	}
	e.want(200, withDevice, "PATCH", "/v1/cards/"+c.ID, `{"title":"T"}`)
	// "Not yours" is for a caller we know: this one has to sign in again.
	e.want(401, u, "PATCH", "/v1/cards/"+c.ID, `{"title":"X"}`)
	e.want(401, u, "DELETE", "/v1/cards/"+c.ID, ``)
	e.want(403, who{device: "other"}, "DELETE", "/v1/cards/"+c.ID, ``)
	e.want(403, e.signIn("v"), "DELETE", "/v1/cards/"+c.ID, ``)
}

// A database failure is not a deleted account: the app would sign out.
func TestDatabaseFailureIsNotASignOut(t *testing.T) {
	e := setup(t)
	u := e.signIn("u")
	e.db.Close()
	for _, r := range [][3]string{
		{"GET", "/v1/users/me", ``}, {"GET", "/v1/cards", ``}, {"POST", "/v1/cards", `{"name":"A"}`}, {"GET", "/v1/scans", ``},
	} {
		if code, b := e.do(u, r[0], r[1], r[2]); code != 500 || !strings.Contains(string(b), "internal error") {
			t.Errorf("%s %s: %d %s", r[0], r[1], code, b)
		}
	}
}

func TestDeviceIDComesFromTheHeaderOnly(t *testing.T) {
	e := setup(t)
	owner := who{device: "header-only"}
	c := e.card(e.want(201, owner, "POST", "/v1/cards", `{"name":"Ada","deviceId":"header-only"}`))
	if b := e.want(200, owner, "GET", "/v1/cards", ``); !strings.Contains(string(b), c.ID) {
		t.Errorf("header: card not listed: %s", b)
	}
	e.want(400, who{}, "GET", "/v1/cards?device_id=header-only", ``)
	u := e.signIn("u")
	if b := e.want(200, u, "GET", "/v1/cards?device_id=header-only", ``); strings.Contains(string(b), c.ID) {
		t.Errorf("address: card listed: %s", b)
	}
	u.device = "header-only"
	if b := e.want(200, u, "GET", "/v1/cards", ``); !strings.Contains(string(b), c.ID) {
		t.Errorf("signed in, header: card not listed: %s", b)
	}
}

func TestCardImagesAreHTTPS(t *testing.T) {
	e := setup(t)
	u := e.signIn("u")
	u.device = "images" // without it a PATCH changes no picture, see TestOldAppKeepsNewerPictures
	good := "https://cdn.example.com/p/abcd2345?v=1"
	c := e.card(e.want(201, u, "POST", "/v1/cards", `{"name":"Ada","photoUrl":"`+good+`","brandLogoUrl":"`+good+`"}`))
	path := "/v1/cards/" + c.ID
	for _, bad := range []string{"file:///var/mobile/a.jpg", "http://cdn.example.com/a.jpg", "javascript:alert(1)", "https://", "a.jpg", "//cdn.example.com/a", "https://a b/"} {
		for _, field := range []string{"photoUrl", "brandLogoUrl"} {
			body := `{"name":"Ada","label":"Work","template":"mono","` + field + `":"` + bad + `"}`
			e.want(400, u, "POST", "/v1/cards", body)
			e.want(400, u, "PATCH", path, body)
			for _, winner := range []string{"local", "both"} {
				e.want(400, u, "POST", "/v1/cards/claim", `{"conflicts":[{"slug":"`+c.Slug+`","winner":"`+winner+`","local":`+body+`}]}`)
			}
		}
	}
	if got := e.card(e.want(200, u, "GET", path, ``)); got.PhotoURL != good || got.BrandLogoURL != good {
		t.Fatalf("a refused address was stored: %+v", got)
	}
	if got := e.card(e.want(200, u, "PATCH", path, `{"photoUrl":null,"brandLogoUrl":null}`)); got.PhotoURL != "" || got.BrandLogoURL != "" {
		t.Fatalf("images not cleared: %+v", got)
	}
}

// The app keeps updatedAt as a number and sends it along in a merge.
func TestMergeAsTheAppSendsIt(t *testing.T) {
	e := setup(t)
	u := e.signIn("u")
	c := e.card(e.want(201, u, "POST", "/v1/cards", `{"name":"Ada"}`))
	for _, winner := range []string{"remote", "local", "both"} {
		b := e.want(200, u, "POST", "/v1/cards/claim", `{"conflicts":[{"slug":"`+c.Slug+`","winner":"`+winner+`","local":
			{"id":"x","slug":"`+c.Slug+`","label":"Work","name":"Ada `+winner+`","template":"mono","createdAt":"2026-12-23T10:00:00Z","updatedAt":1766480000000}}]}`)
		if want := "Ada " + winner; winner != "remote" && !strings.Contains(string(b), want) {
			t.Errorf("%s: %s", winner, b)
		}
	}
}

// Anyone may create a card, and pass-signer draws its texts.
func TestCardLimits(t *testing.T) {
	e := setup(t)
	u := e.signIn("u")
	// Characters count, not bytes: the longest LinkedIn headline fits.
	fits, tooLong := strings.Repeat("é", 300), strings.Repeat("a", 301)
	c := e.card(e.want(201, u, "POST", "/v1/cards", `{"name":"Ada","title":"`+fits+`"}`))
	e.want(200, u, "PATCH", "/v1/cards/"+c.ID, `{"company":"`+fits+`"}`)
	for _, field := range []string{"label", "name", "title", "company", "template", "customColor", "walletStyle"} {
		body := `{"name":"Ada","` + field + `":"` + tooLong + `"}`
		e.want(400, u, "POST", "/v1/cards", body)
		e.want(400, u, "PATCH", "/v1/cards/"+c.ID, body)
		e.want(400, u, "POST", "/v1/cards/claim", `{"conflicts":[{"slug":"`+c.Slug+`","winner":"both","local":`+body+`}]}`)
	}
	// Lists have no limit of their own; the request has one.
	many := strings.Repeat(`"a@example.com",`, 6000)
	list := `{"name":"Ada","emails":[` + strings.TrimSuffix(many, ",") + `]}`
	e.want(400, u, "POST", "/v1/cards", list)
	e.want(400, u, "PATCH", "/v1/cards/"+c.ID, list)
}

// The app sends a UUID, Apple Wallet 32 letters. An id of any length would end
// up in an index, which takes 2,700 bytes.
func TestDeviceIDLimit(t *testing.T) {
	e := setup(t)
	u := e.signIn("u")
	fits, tooLong := strings.Repeat("é", 200), strings.Repeat("a", 201)
	c := e.card(e.want(201, who{}, "POST", "/v1/cards", `{"name":"Ada","deviceId":"`+fits+`"}`))
	e.want(200, who{device: fits}, "PATCH", "/v1/cards/"+c.ID, `{"title":"T"}`)
	e.want(200, u, "POST", "/v1/cards/claim", `{"deviceId":"`+fits+`"}`)

	e.want(400, who{}, "POST", "/v1/cards", `{"name":"Ada","deviceId":"`+tooLong+`"}`)
	e.want(400, u, "POST", "/v1/cards", `{"name":"Ada","deviceId":"`+tooLong+`"}`)
	e.want(400, u, "POST", "/v1/cards/claim", `{"deviceId":"`+tooLong+`"}`)
	for _, w := range []who{{device: tooLong}, {device: tooLong, token: u.token}} {
		e.want(400, w, "GET", "/v1/cards", ``)
		e.want(400, w, "GET", "/v1/cards/"+c.ID, ``)
		e.want(400, w, "PATCH", "/v1/cards/"+c.ID, `{"title":"X"}`)
		e.want(400, w, "DELETE", "/v1/cards/"+c.ID, ``)
		e.want(400, w, "GET", "/v1/c/"+c.Slug+"/access", ``)
	}

	serial := c.Slug + "-online"
	for id, want := range map[string][3]int{strings.Repeat("a", 200): {201, 200, 200}, tooLong: {400, 400, 400}} {
		path := "/v1/devices/" + id + "/registrations/pass"
		for i, r := range [][2]string{{"POST", path + "/" + serial}, {"GET", path}, {"DELETE", path + "/" + serial}} {
			req := httptest.NewRequest(r[0], r[1], strings.NewReader(`{"pushToken":"p"}`))
			req.Header.Set("Authorization", "ApplePass "+walletToken(serial))
			rec := httptest.NewRecorder()
			e.h.ServeHTTP(rec, req)
			if rec.Code != want[i] {
				t.Errorf("wallet %s with %d characters: %d, want %d", r[0], len(id), rec.Code, want[i])
			}
		}
	}
}

func TestTwoFirstSignInsAtOnce(t *testing.T) {
	e := setup(t)
	for i := range 40 {
		tok, err := assertion.Sign(assertion.DeriveKey(testSecret), assertion.LinkedIn{Sub: fmt.Sprint(t.Name(), i, time.Now().UnixNano())}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		var codes [2]int
		var wg sync.WaitGroup
		for k := range codes {
			wg.Add(1)
			go func() {
				defer wg.Done()
				codes[k], _ = e.do(who{}, "POST", "/v1/auth/linkedin", `{"assertion":"`+tok+`"}`)
			}()
		}
		wg.Wait()
		if codes != [2]int{200, 200} {
			t.Fatalf("round %d: %v", i, codes)
		}
	}
}

func TestErrorsKeepTheDatabaseOut(t *testing.T) {
	e := setup(t)
	u := e.signIn("u")
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"PATCH", "/v1/scans/not-a-uuid", `{}`, 404},
		{"DELETE", "/v1/scans/not-a-uuid", ``, 404},
		{"POST", "/v1/blocks", `{"userId":"not-a-uuid"}`, 400},
		{"DELETE", "/v1/blocks/not-a-uuid", ``, 204},
		{"POST", "/v1/blocks", `{"userId":"00000000-0000-0000-0000-000000000000"}`, 404},
	} {
		if code, b := e.do(u, c.method, c.path, c.body); code != c.want || leaks(string(b)) {
			t.Errorf("%s %s: %d %s, want %d", c.method, c.path, code, b, c.want)
		}
	}
	card := e.card(e.want(201, u, "POST", "/v1/cards", `{"name":"Ada"}`))
	if _, b := e.do(who{}, "POST", "/v1/leads", `{"targetSlug":"`+card.Slug+`","fromEmail":"\u0000"}`); leaks(string(b)) {
		t.Errorf("lead: %s", b)
	}

	// Every route of the two packages that used to pass errors on, with the
	// database gone.
	dead, err := sql.Open("pgx", "postgres:///?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	dead.Close()
	mux := http.NewServeMux()
	id := func(*http.Request) string { return "00000000-0000-0000-0000-000000000000" }
	(&scans.Handlers{Repo: scans.NewRepo(dead), AuthVerify: id}).Mount(mux)
	(&leads.Handlers{Repo: leads.NewRepo(dead), AuthVerify: id}).Mount(mux)
	for _, r := range [][3]string{
		{"POST", "/v1/scans", `{"targetSlug":"abcd"}`}, {"GET", "/v1/scans", ``},
		{"PATCH", "/v1/scans/" + id(nil), `{}`}, {"DELETE", "/v1/scans/" + id(nil), ``},
		{"GET", "/v1/scans/inbox", ``}, {"GET", "/v1/scans/connections", ``},
		{"GET", "/v1/blocks", ``}, {"POST", "/v1/blocks", `{"userId":"` + id(nil) + `"}`}, {"DELETE", "/v1/blocks/" + id(nil), ``},
		{"GET", "/v1/leads", ``}, {"POST", "/v1/leads", `{"targetSlug":"abcd","fromEmail":"a@example.com"}`},
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(r[0], r[1], strings.NewReader(r[2])))
		if rec.Code != 500 || strings.TrimSpace(rec.Body.String()) != `{"error":"internal error"}` {
			t.Errorf("%s %s: %d %s", r[0], r[1], rec.Code, rec.Body)
		}
	}
}

func leaks(body string) bool {
	for _, s := range []string{"SQLSTATE", "sql:", "constraint", "syntax", "encoding"} {
		if strings.Contains(body, s) {
			return true
		}
	}
	return false
}
