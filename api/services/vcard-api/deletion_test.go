package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dynolabs-io/api/shared/assertion"
)

// uid is the account behind a session.
func (e *env) uid(w who) (id string) {
	e.t.Helper()
	claims, err := e.v.VerifySession(w.token)
	if err != nil {
		e.t.Fatal(err)
	}
	return claims.UserID
}

func (e *env) register(serial string) {
	e.t.Helper()
	if _, err := e.db.Exec(`INSERT INTO wallet_registrations (pass_type_id, serial_number, device_id, push_token)
		VALUES ('pass', $1, 'phone', 'push')`, serial); err != nil {
		e.t.Fatal(err)
	}
}

// traces counts what is stored about a card outside the card row itself.
func (e *env) traces(slug string) string {
	return fmt.Sprintf("leads=%d reach=%d wallet=%d",
		e.count(`SELECT count(*) FROM leads WHERE target_slug = $1`, slug),
		e.count(`SELECT count(*) FROM scan_events WHERE target_slug = $1`, slug),
		e.count(`SELECT count(*) FROM wallet_registrations WHERE serial_number LIKE $1`, slug+"-%"))
}

func TestCardTakesItsTracesAlong(t *testing.T) {
	e := setup(t)
	owner := e.signIn("owner")
	gone := e.card(e.want(201, owner, "POST", "/v1/cards", `{"name":"Gone"}`))
	kept := e.card(e.want(201, owner, "POST", "/v1/cards", `{"name":"Kept"}`))
	for _, s := range []string{gone.Slug, kept.Slug} {
		e.want(201, who{}, "POST", "/v1/leads", `{"targetSlug":"`+s+`","fromEmail":"a@example.com"}`)
		e.want(204, who{}, "POST", "/v1/internal/scan-events", `{"targetSlug":"`+s+`","kind":"vcf"}`)
		e.register(s + "-online")
	}
	e.want(204, owner, "DELETE", "/v1/cards/"+gone.ID, ``)
	if got := e.traces(gone.Slug); got != "leads=0 reach=0 wallet=0" {
		t.Errorf("left of the deleted card: %s", got)
	}
	if got := e.traces(kept.Slug); got != "leads=1 reach=1 wallet=1" {
		t.Errorf("left of the other card: %s", got)
	}

	// Nothing may be stored for a card that is gone or never was.
	for _, s := range []string{gone.Slug, "nosuchcard"} {
		e.want(404, who{}, "POST", "/v1/leads", `{"targetSlug":"`+s+`","fromEmail":"late@example.com"}`)
		e.want(204, who{}, "POST", "/v1/internal/scan-events", `{"targetSlug":"`+s+`","kind":"vcf"}`)
		if got := e.traces(s); got != "leads=0 reach=0 wallet=0" {
			t.Errorf("stored for %q: %s", s, got)
		}
	}
}

// A card that is being attached while the account goes must go with it.
func TestAccountDeletionWaitsForAttach(t *testing.T) {
	e := setup(t)
	u := e.signIn("u")
	c := e.card(e.want(201, who{device: "race"}, "POST", "/v1/cards", `{"name":"Second","deviceId":"race"}`))
	attach, err := e.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer attach.Rollback()
	if _, err := attach.Exec(`UPDATE cards SET user_id = $1 WHERE id = $2`, e.uid(u), c.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() { code, _ := e.do(u, "DELETE", "/v1/users/me", ``); done <- code }()
	time.Sleep(300 * time.Millisecond)
	if err := attach.Commit(); err != nil {
		t.Fatal(err)
	}
	if code := <-done; code != 204 {
		t.Fatalf("delete account: %d", code)
	}
	if n := e.count(`SELECT count(*) FROM cards WHERE id = $1`, c.ID); n != 0 {
		t.Error("the card outlived the account it was attached to")
	}
	e.cleanPhotos()
	if e.photos.deletions(c.Slug) != 1 {
		t.Error("its photos were not removed")
	}
}

// The same race without holding anything open.
func TestAccountDeletionRacesWithCreate(t *testing.T) {
	e := setup(t)
	for i := range 150 {
		u := e.signIn(fmt.Sprint("n", i))
		var wg sync.WaitGroup
		var created, deleted int
		wg.Add(2)
		go func() { defer wg.Done(); created, _ = e.do(u, "POST", "/v1/cards", `{"name":"R"}`) }()
		go func() {
			defer wg.Done()
			time.Sleep(time.Duration(i%12) * 100 * time.Microsecond)
			deleted, _ = e.do(u, "DELETE", "/v1/users/me", ``)
		}()
		wg.Wait()
		if deleted != 204 || (created != 201 && created != 401) {
			t.Fatalf("round %d: create %d, delete %d", i, created, deleted)
		}
	}
	if n := e.count(`SELECT count(*) FROM cards WHERE name = 'R'`); n != 0 {
		t.Errorf("%d cards outlived their account", n)
	}
}

// Storage trouble delays the removal of images; it never cancels it, and it
// never holds up the person who deletes.
func TestPhotosGoOnceStorageIsBack(t *testing.T) {
	e := setup(t)
	u, device := e.signIn("u"), who{device: "photos"}
	mine := e.card(e.want(201, u, "POST", "/v1/cards", `{"name":"Mine"}`))
	anon := e.card(e.want(201, device, "POST", "/v1/cards", `{"name":"Anon","deviceId":"photos"}`))

	e.photos.setDown(true)
	e.want(204, device, "DELETE", "/v1/cards/"+anon.ID, ``)
	e.want(204, u, "DELETE", "/v1/users/me", ``)
	if n := e.photos.requests(); n != 0 {
		t.Errorf("%d photo requests were made while the caller waited", n)
	}
	e.cleanPhotos()
	for _, c := range []string{mine.Slug, anon.Slug} {
		if e.photos.deletions(c) != 0 {
			t.Fatalf("%s: deleted while storage was down", c)
		}
	}

	e.photos.setDown(false)
	e.makeDue()
	e.cleanPhotos()
	for _, c := range []string{mine.Slug, anon.Slug} {
		if n := e.photos.deletions(c); n != 1 {
			t.Errorf("%s: images deleted %d times after storage came back", c, n)
		}
	}
	// Confirmed means done: no second request.
	before := e.photos.requests()
	e.makeDue()
	e.cleanPhotos()
	if n := e.photos.requests() - before; n != 0 {
		t.Errorf("%d requests after everything was confirmed", n)
	}
}

func TestOnlyVcardAPIMayAskForACleanup(t *testing.T) {
	e := setup(t)
	owner := who{device: "cleanup"}
	c := e.card(e.want(201, owner, "POST", "/v1/cards", `{"name":"Ada","deviceId":"cleanup"}`))
	e.photos.setDown(true)
	e.want(204, owner, "DELETE", "/v1/cards/"+c.ID, ``)
	// The card is gone and its images are not: that opens the door to nobody.
	for name, w := range map[string]who{
		"nobody": {}, "former owner": owner, "signed in": e.signIn("other"), "garbage": {token: "a.b"},
	} {
		if code, _ := e.do(w, "GET", "/v1/c/"+c.Slug+"/access", ``); code != 404 {
			t.Errorf("%s: %d", name, code)
		}
	}
}

// The signature alone opens nothing: a card that lives, and one whose images
// are gone, look like no card at all.
func TestCleanupTokenCountsWhileTheRemovalIsOpen(t *testing.T) {
	e := setup(t)
	owner := who{device: "token"}
	c := e.card(e.want(201, owner, "POST", "/v1/cards", `{"name":"Ada","deviceId":"token"}`))
	tok, err := assertion.SignPhotoDelete(assertion.DerivePhotoKey(testSecret), c.Slug, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cleaner, access := who{token: tok}, "/v1/c/"+c.Slug+"/access"
	e.want(404, cleaner, "GET", access, ``) // the card lives
	e.want(204, owner, "DELETE", "/v1/cards/"+c.ID, ``)
	e.want(204, cleaner, "GET", access, ``) // its images wait for removal
	e.cleanPhotos()
	e.want(404, cleaner, "GET", access, ``) // storage has confirmed
}

func TestLeadLimits(t *testing.T) {
	e := setup(t)
	c := e.card(e.want(201, who{device: "leads"}, "POST", "/v1/cards", `{"name":"Ada","deviceId":"leads"}`))
	lead := func(message, name string) string {
		return `{"targetSlug":"` + c.Slug + `","fromEmail":"a@example.com","fromName":"` + name + `","message":"` + message + `"}`
	}
	e.want(201, who{}, "POST", "/v1/leads", lead(strings.Repeat("ü", 2000), "Ada"))
	e.want(400, who{}, "POST", "/v1/leads", lead(strings.Repeat("x", 2001), "Ada"))
	e.want(400, who{}, "POST", "/v1/leads", lead("hi", strings.Repeat("x", 201)))
}

// Postgres writes a row before it checks the card, and keeps the space of a
// refused one. So a slug no card can have must not get that far.
func TestImpossibleSlugIsNotWritten(t *testing.T) {
	e := setup(t)
	u := e.signIn("u")
	random := make([]byte, 400_000)
	_, _ = rand.Read(random)
	size := func() int {
		return e.count(`SELECT pg_total_relation_size('leads') + pg_total_relation_size('scans')`)
	}
	before := size()
	for _, slug := range []string{strings.Repeat("a", 17), hex.EncodeToString(random)} {
		e.want(404, who{}, "POST", "/v1/leads", `{"targetSlug":"`+slug+`","fromEmail":"a@example.com"}`)
		e.want(404, u, "POST", "/v1/scans", `{"targetSlug":"`+slug+`"}`)
	}
	if grown := size() - before; grown > 100_000 {
		t.Errorf("refused requests left %d bytes behind", grown)
	}
	e.want(201, u, "POST", "/v1/scans", `{"targetSlug":"abcd2345"}`)
}

func TestWalletRegistrationNeedsACard(t *testing.T) {
	e := setup(t)
	c := e.card(e.want(201, who{device: "wallet"}, "POST", "/v1/cards", `{"name":"Ada","deviceId":"wallet"}`))
	call := func(serial string) int {
		r := httptest.NewRequest("POST", "/v1/devices/phone/registrations/pass/"+serial, strings.NewReader(`{"pushToken":"p"}`))
		r.Header.Set("Authorization", "ApplePass "+walletToken(serial))
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, r)
		return rec.Code
	}
	if code := call(c.Slug + "-online"); code != http.StatusCreated {
		t.Errorf("existing card: %d", code)
	}
	if code := call("nosuchcard-online"); code != http.StatusNotFound {
		t.Errorf("unknown card: %d", code)
	}
}

// makeDue ends the waiting time of every image deletion that failed.
func (e *env) makeDue() {
	e.t.Helper()
	if _, err := e.db.Exec(`UPDATE photo_deletions SET next_try_at = now() WHERE next_try_at < 'infinity'`); err != nil {
		e.t.Fatal(err)
	}
}
