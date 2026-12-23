package main

import (
	"encoding/json"
	"testing"
	"time"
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
	p.owner.token = p.signIn("owner").token
	p.want(200, p.owner, "POST", "/v1/cards/claim", `{"deviceId":"`+t.Name()+`"}`)
	p.want(200, p.owner, "POST", "/v1/cards/claim", `{"conflicts":[{"slug":"`+p.slug+`","winner":"local",
		"local":{"name":"Ada","label":"Work","template":"mono","brandLogoUrl":"`+p.logo+`"}}]}`)
	p.later(2 * time.Hour)
	if got := p.removed(p.slug); got != [3]int{1, 0, 0} {
		t.Errorf("removed %v, want the photo", got)
	}
}
