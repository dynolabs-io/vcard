package main

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/dynolabs-io/api/services/vcard-api/cards"
	"github.com/dynolabs-io/api/shared/assertion"
)

// later lets time pass for every image that waits for its removal.
func (e *env) later(d time.Duration) {
	e.t.Helper()
	if _, err := e.db.Exec(`UPDATE photo_deletions SET next_try_at = next_try_at - make_interval(secs => $1)`, d.Seconds()); err != nil {
		e.t.Fatal(err)
	}
	e.cleanPhotos()
}

// removed counts the removals of the photo, the logo, and everything at once.
func (e *env) removed(slug string) [3]int {
	return [3]int{e.photos.deletions(slug + "-photo"), e.photos.deletions(slug + "-brand"), e.photos.deletions(slug)}
}

type pictureCard struct {
	*env
	owner       who
	slug, path  string
	photo, logo string // where the app says they are after an upload
}

func newPictureCard(t *testing.T) *pictureCard {
	e := setup(t)
	owner := who{device: t.Name()}
	c := e.card(e.want(201, owner, "POST", "/v1/cards", `{"name":"Ada","deviceId":"`+t.Name()+`"}`))
	p := &pictureCard{e, owner, c.Slug, "/v1/cards/" + c.ID,
		"https://cdn.example/p/" + c.Slug + "?v=1", "https://cdn.example/p/" + c.Slug + "-brand?v=1"}
	p.upload("")
	p.upload("-brand")
	p.save("photoUrl", p.photo)
	p.save("brandLogoUrl", p.logo)
	return p
}

// upload is what photo-cdn asks before it stores an image.
func (p *pictureCard) upload(suffix string) {
	p.t.Helper()
	p.want(204, p.owner, "POST", "/v1/c/"+p.slug+suffix+"/access", ``)
}

// save sends one field like the app does; nil is null. It returns the new photo
// and logo of the card.
func (p *pictureCard) save(field string, value any) (string, string) {
	p.t.Helper()
	body, _ := json.Marshal(map[string]any{field: value})
	c := p.card(p.want(200, p.owner, "PATCH", p.path, string(body)))
	return c.PhotoURL, c.BrandLogoURL
}

// claim signs the owner in and gives the card to the account.
func (p *pictureCard) claim() {
	p.t.Helper()
	p.owner.token = p.signIn("owner").token
	p.want(200, p.owner, "POST", "/v1/cards/claim", `{"deviceId":"`+p.owner.device+`"}`)
}

// owned counts the cards of the account.
func (p *pictureCard) owned() int {
	p.t.Helper()
	var all []cards.Card
	if err := json.Unmarshal(p.want(200, p.owner, "GET", "/v1/cards", ``), &all); err != nil {
		p.t.Fatal(err)
	}
	return len(all)
}

func TestRemovedPictureLeavesStorage(t *testing.T) {
	for _, c := range []struct {
		name, field string
		to          any
		want        [3]int
	}{
		{"photo removed", "photoUrl", nil, [3]int{1, 0, 0}},
		{"logo removed", "brandLogoUrl", nil, [3]int{0, 1, 0}},
		{"photo emptied", "photoUrl", "", [3]int{1, 0, 0}},
		{"photo elsewhere", "photoUrl", "https://media.example/p/me.jpg", [3]int{1, 0, 0}},
		{"logo elsewhere", "brandLogoUrl", "https://media.example/logo.png", [3]int{0, 1, 0}},
		// An app of May 2026 leaves out what it removed; that changes nothing.
		{"another field", "name", "Ada L", [3]int{}},
		{"same photo", "photoUrl", "same", [3]int{}},
		{"logo again", "brandLogoUrl", "same", [3]int{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newPictureCard(t)
			if c.to == "same" {
				c.to = map[string]string{"photoUrl": p.photo, "brandLogoUrl": p.logo}[c.field] + "2"
			}
			p.save(c.field, c.to)
			p.later(0)
			if got := p.removed(p.slug); got != [3]int{} {
				t.Errorf("removed at once: %v; an upload may still be on its way", got)
			}
			p.later(2 * time.Minute)
			if got := p.removed(p.slug); got != c.want {
				t.Errorf("removed %v, want %v", got, c.want)
			}
			p.later(2 * time.Hour) // the look after the uploads
			if got := p.removed(p.slug); got != c.want {
				t.Errorf("two hours later: removed %v, want %v", got, c.want)
			}
			// Once is enough, also when the app sends the whole card again.
			p.save(c.field, c.to)
			p.later(2 * time.Hour)
			if got := p.removed(p.slug); got != c.want {
				t.Errorf("saved again: removed %v, want %v", got, c.want)
			}
		})
	}
}

func TestOnlyTheOwnerCausesARemoval(t *testing.T) {
	p := newPictureCard(t)
	for _, w := range []who{{}, {device: "other"}, p.signIn("stranger")} {
		p.want(403, w, "PATCH", p.path, `{"photoUrl":null}`)
		p.want(403, w, "POST", "/v1/c/"+p.slug+"/access", ``)
		p.want(403, w, "POST", "/v1/c/"+p.slug+"-brand/access", ``)
	}
	p.want(404, p.owner, "POST", "/v1/c/nosuchcard/access", ``)
	p.want(404, p.owner, "GET", "/v1/c/"+p.slug+"-photo/access", ``) // one image: vcard-api alone
	p.later(2 * time.Hour)
	if n := p.photos.requests(); n != 0 {
		t.Errorf("%d requests to remove images", n)
	}
}

func TestRemovalSparesANewerPicture(t *testing.T) {
	p := newPictureCard(t)
	p.save("photoUrl", nil)
	p.upload("") // the new photo is on its way and not saved yet
	p.later(2 * time.Minute)
	if got := p.removed(p.slug); got != [3]int{} {
		t.Fatalf("removed %v while the new photo was not saved yet", got)
	}
	if got, _ := p.save("photoUrl", p.photo); got != p.photo {
		t.Fatalf("new photo: %q", got)
	}
	p.later(2 * time.Hour)
	if got := p.removed(p.slug); got != [3]int{} {
		t.Errorf("the new photo was removed: %v", got)
	}

	// Two phones: one uploads, the other removes, the first saves.
	p.upload("")
	p.save("photoUrl", nil)
	p.save("photoUrl", p.photo)
	p.later(2 * time.Hour)
	if got := p.removed(p.slug); got != [3]int{} {
		t.Errorf("two phones: removed %v", got)
	}
}

// The removal has permission and has not reached storage yet when a new photo
// arrives. The photo must wait, or the removal would take it.
func TestUploadWaitsForARemovalUnderWay(t *testing.T) {
	p := newPictureCard(t)
	p.save("photoUrl", nil)
	asked, goOn := make(chan bool), make(chan bool)
	p.photos.hold = func() { asked <- true; <-goOn }
	cleaned, stored := make(chan bool), make(chan int, 1)
	go func() { p.later(2 * time.Minute); close(cleaned) }()
	select {
	case <-asked:
	case <-time.After(10 * time.Second):
		t.Fatal("no removal began")
	}
	go func() { code, _ := p.do(p.owner, "POST", "/v1/c/"+p.slug+"/access", ``); stored <- code }()
	select {
	case code := <-stored:
		t.Errorf("upload allowed (%d) while the old photo was being removed", code)
		stored <- code
	case <-time.After(300 * time.Millisecond):
	}
	goOn <- true
	<-cleaned
	if code := <-stored; code != 204 {
		t.Fatalf("upload: %d", code)
	}
	p.photos.hold = nil
	if got, _ := p.save("photoUrl", p.photo); got != p.photo {
		t.Errorf("new photo: %q", got)
	}
	p.later(2 * time.Hour)
	if got := p.removed(p.slug); got != [3]int{1, 0, 0} {
		t.Errorf("removed %v, want the old photo only", got)
	}
}

// An image nobody saved, or that arrived after its removal, does not stay.
func TestUnsavedUploadIsRemoved(t *testing.T) {
	p := newPictureCard(t)
	p.save("brandLogoUrl", nil)
	p.later(2 * time.Minute)
	p.upload("-brand")
	p.later(2 * time.Hour)
	if got := p.removed(p.slug); got != [3]int{0, 2, 0} {
		t.Errorf("removed %v, want the old logo and the new one", got)
	}
}

// A second phone keeps its own copy of the card and sends all of it with every
// edit. It must not bring back an address that leads nowhere.
func TestRemovedPictureStaysOff(t *testing.T) {
	p := newPictureCard(t)
	p.save("photoUrl", nil)
	p.save("brandLogoUrl", nil)
	p.later(2 * time.Minute)
	if got, _ := p.save("photoUrl", p.photo); got != "" {
		t.Errorf("the old photo is back: %q", got)
	}
	if _, got := p.save("brandLogoUrl", p.logo); got != "" {
		t.Errorf("the old logo is back: %q", got)
	}
	const elsewhere = "https://media.example/me.jpg"
	if got, _ := p.save("photoUrl", elsewhere); got != elsewhere {
		t.Errorf("another photo: %q", got)
	}
	p.upload("")
	if got, _ := p.save("photoUrl", p.photo+"9"); got != p.photo+"9" {
		t.Errorf("a new upload: %q", got)
	}
}

func TestRemovalSurvivesAnOutageAndEndsWithTheCard(t *testing.T) {
	p := newPictureCard(t)
	p.photos.setDown(true)
	p.save("photoUrl", nil)
	p.later(2 * time.Minute)
	p.photos.setDown(false)
	p.later(2 * time.Hour)
	if got := p.removed(p.slug); got != [3]int{1, 0, 0} {
		t.Errorf("after the outage: %v", got)
	}
	p.want(204, p.owner, "DELETE", p.path, ``)
	p.later(2 * time.Hour)
	if got := p.removed(p.slug); got[2] != 1 {
		t.Errorf("after the card was deleted: %v", got)
	}
	if n := p.count(`SELECT count(*) FROM photo_deletions WHERE slug LIKE $1`, p.slug+"%"); n != 0 {
		t.Errorf("%d rows about the images of a deleted card", n)
	}
}

// A merge writes the whole card.
func TestMergeRemovesPictures(t *testing.T) {
	p := newPictureCard(t)
	p.claim()
	p.later(2 * time.Hour) // the look after the uploads is over: nothing but the merge asks for a removal
	p.want(200, p.owner, "POST", "/v1/cards/claim", `{"conflicts":[{"slug":"`+p.slug+`","winner":"local",
		"local":{"name":"Ada","label":"Work","template":"mono","brandLogoUrl":"`+p.logo+`"}}]}`)
	p.later(2 * time.Minute)
	if got := p.removed(p.slug); got != [3]int{1, 0, 0} {
		t.Errorf("removed %v, want the photo", got)
	}
}

// "Both" makes a second card. A picture of the first one stays with the first one:
// taken off there, it would be gone here too.
func TestMergeBothLeavesPicturesWithTheirCard(t *testing.T) {
	const elsewhere = "https://media.example/p/ada.png"
	p := newPictureCard(t)
	p.claim()
	for _, c := range []struct{ photo, logo, wantPhoto, wantLogo string }{
		{p.photo, elsewhere, "", elsewhere},
		{elsewhere, p.logo, elsewhere, ""},
	} {
		var out struct{ Resolved []cards.Card }
		b := p.want(200, p.owner, "POST", "/v1/cards/claim", `{"conflicts":[{"slug":"`+p.slug+`","winner":"both",
			"local":{"name":"Ada 2","photoUrl":"`+c.photo+`","brandLogoUrl":"`+c.logo+`"}}]}`)
		if err := json.Unmarshal(b, &out); err != nil || len(out.Resolved) != 1 {
			t.Fatalf("%v: %s", err, b)
		}
		if got := out.Resolved[0]; got.Slug == p.slug || got.PhotoURL != c.wantPhoto || got.BrandLogoURL != c.wantLogo {
			t.Errorf("second card: %q, photo %q, logo %q", got.Slug, got.PhotoURL, got.BrandLogoURL)
		}
	}
	if got := p.card(p.want(200, p.owner, "GET", p.path, ``)); got.PhotoURL != p.photo || got.BrandLogoURL != p.logo {
		t.Errorf("first card: photo %q, logo %q", got.PhotoURL, got.BrandLogoURL)
	}
}

// App builds of May 2026 send the whole card with every edit, with the pictures it
// had when they loaded it. They send their session and no device id.
func TestOldAppKeepsNewerPictures(t *testing.T) {
	p := newPictureCard(t)
	p.claim()
	p.later(2 * time.Hour)
	for _, body := range []string{
		`{"name":"Ada","title":"Director","photoUrl":"https://media.example/ada.jpg","brandLogoUrl":"https://logo.clearbit.com/engines.example"}`,
		`{"name":"Ada","photoUrl":null,"brandLogoUrl":null}`,
		`{"photoUrl":"https://media.example/ada.jpg"}`,
	} {
		c := p.card(p.want(200, who{token: p.owner.token}, "PATCH", p.path, body))
		if c.Title != "Director" || c.PhotoURL != p.photo || c.BrandLogoURL != p.logo {
			t.Errorf("%s: title %q, photo %q, logo %q", body, c.Title, c.PhotoURL, c.BrandLogoURL)
		}
	}
	p.later(2 * time.Hour)
	if got := p.removed(p.slug); got != [3]int{} {
		t.Errorf("removed %v", got)
	}
}

// logo.clearbit.com no longer exists. A card with such a logo has none, and whoever
// still sends the address does not take a newer logo away.
func TestDeadLogoAddress(t *testing.T) {
	const dead = "https://logo.clearbit.com/engines.example"
	p := newPictureCard(t)
	p.claim()
	p.later(2 * time.Hour)
	if _, got := p.save("brandLogoUrl", dead); got != p.logo {
		t.Errorf("edit: %q", got)
	}
	p.want(200, p.owner, "POST", "/v1/cards/claim", `{"conflicts":[{"slug":"`+p.slug+`","winner":"local",
		"local":{"name":"Ada","label":"Work","template":"mono","photoUrl":"`+p.photo+`","brandLogoUrl":"`+dead+`"}}]}`)
	if got := p.card(p.want(200, p.owner, "GET", p.path, ``)); got.BrandLogoURL != p.logo || got.PhotoURL != p.photo {
		t.Errorf("merge: photo %q, logo %q", got.PhotoURL, got.BrandLogoURL)
	}
	p.later(2 * time.Hour)
	if got := p.removed(p.slug); got != [3]int{} {
		t.Errorf("removed %v", got)
	}

	if _, err := p.db.Exec(`UPDATE cards SET brand_logo_url = $1 WHERE slug = $2`, dead, p.slug); err != nil {
		t.Fatal(err)
	}
	if err := cards.Migrate(context.Background(), p.db); err != nil {
		t.Fatal(err)
	}
	made := p.card(p.want(201, p.owner, "POST", "/v1/cards", `{"name":"Ada","brandLogoUrl":"`+dead+`"}`))
	for what, path := range map[string]string{"stored before": p.path, "new card": "/v1/cards/" + made.ID} {
		if got := p.card(p.want(200, p.owner, "GET", path, ``)).BrandLogoURL; got != "" {
			t.Errorf("%s: %q", what, got)
		}
	}
	if made.BrandLogoURL != "" {
		t.Errorf("answer to the new card: %q", made.BrandLogoURL)
	}
}

// Storage hangs while a photo is being removed. Whoever wants to change that photo
// is told to try again, before the app gives up (6 s), and nobody else waits.
func TestRemovalUnderWayHoldsNobodyUp(t *testing.T) {
	p := newPictureCard(t)
	p.claim()
	before := p.owned()
	p.save("photoUrl", nil)
	asked, goOn := make(chan bool), make(chan bool)
	p.photos.hold = func() { asked <- true; <-goOn }
	cleaned := make(chan bool)
	go func() { p.later(2 * time.Minute); close(cleaned) }()
	select {
	case <-asked:
	case <-time.After(10 * time.Second):
		t.Fatal("no removal began")
	}

	type answer struct {
		what string
		code int
	}
	const n = 15
	answers := make(chan answer, n) // more than there are connections
	var open sync.WaitGroup
	ask := func(what string, w who, method, path, body string) {
		open.Go(func() { code, _ := p.do(w, method, path, body); answers <- answer{what, code} })
	}
	for range 12 {
		ask("upload", p.owner, "POST", "/v1/c/"+p.slug+"/access", ``)
	}
	ask("save", p.owner, "PATCH", p.path, `{"photoUrl":null}`)
	ask("merge", p.owner, "POST", "/v1/cards/claim", `{"conflicts":[
		{"slug":"`+p.slug+`","winner":"both","local":{"name":"Ada 2"}},
		{"slug":"`+p.slug+`","winner":"local","local":{"name":"Ada","label":"Work","template":"mono"}}]}`)
	time.Sleep(200 * time.Millisecond)
	ask("reader", who{}, "GET", "/v1/c/"+p.slug, ``)
	want := map[string]int{"upload": 503, "save": 503, "merge": 503, "reader": 200}
	limit := time.After(5 * time.Second)
	for i := range n {
		select {
		case a := <-answers:
			if a.code != want[a.what] {
				t.Errorf("%s: %d, want %d", a.what, a.code, want[a.what])
			}
			continue
		case <-limit:
			t.Errorf("%d of %d still wait after 5 s", n-i, n)
		}
		break
	}
	close(goOn)
	<-cleaned
	open.Wait()
	p.photos.hold = nil
	if got := p.owned(); got != before {
		t.Errorf("the merge that has to be tried again made a second card: %d cards, %d before", got, before)
	}
	p.upload("") // trying again helps
	if got, _ := p.save("photoUrl", p.photo); got != p.photo {
		t.Errorf("new photo: %q", got)
	}
}

// The signature for one picture counts while its removal is open, and no longer.
func TestSignatureEndsWithTheRemoval(t *testing.T) {
	p := newPictureCard(t)
	tok, err := assertion.SignPhotoDelete(assertion.DerivePhotoKey(testSecret), p.slug+"-photo", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cleaner, access := who{token: tok}, "/v1/c/"+p.slug+"-photo/access"
	p.save("photoUrl", nil)
	p.want(204, cleaner, "GET", access, ``)
	p.later(2 * time.Minute)
	if got := p.removed(p.slug); got != [3]int{1, 0, 0} {
		t.Fatalf("removed %v", got)
	}
	p.want(404, cleaner, "GET", access, ``)
}
