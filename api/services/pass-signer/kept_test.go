package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// cardAndPictures is a service with one card, whose photo comes from our own
// CDN. How often the photo was asked for says how often an answer was made.
type cardAndPictures struct {
	http.Handler
	mu    sync.Mutex
	card  string // what vcard-api answers; "" is a 404
	photo func(w http.ResponseWriter, r *http.Request)
	made  atomic.Int32
}

func (s *cardAndPictures) set(card string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.card = card
}

const adasCard = `{"slug":"abcd2345","name":"Ada","photoUrl":"https://cdn.example/a?v=1"}`

func withCardAndPictures(t *testing.T) *cardAndPictures {
	s := &cardAndPictures{card: adasCard}
	photo := scannedJPEG(0xC0, 80, 3, 1)
	s.photo = func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(photo) }
	outside(t, outsideHosts, func(w http.ResponseWriter, r *http.Request) {
		s.made.Add(1)
		s.photo(w, r)
	})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.card == "" {
			w.WriteHeader(404)
		}
		_, _ = w.Write([]byte(s.card))
	}))
	t.Cleanup(api.Close)
	s.Handler = (&server{signer: throwawaySigner(t), apiBase: api.URL}).mux()
	return s
}

func hasPhoto(rec *httptest.ResponseRecorder) bool {
	return strings.Contains(rec.Body.String(), "PHOTO;ENCODING")
}

func TestAnswerIsMadeOnce(t *testing.T) {
	p := inWorkFor(t, newPlaces(8, 2, 64, 100*time.Millisecond))
	s := withCardAndPictures(t)
	paths := []string{"/v/abcd2345", "/pass/apple?slug=abcd2345", "/pass/apple?slug=abcd2345&mode=offline"}
	first := map[string][]byte{}
	for i, path := range paths {
		rec := get(s, path)
		if first[path] = rec.Body.Bytes(); rec.Code != 200 || int(s.made.Load()) != i+1 {
			t.Fatalf("%s: %d, %d made", path, rec.Code, s.made.Load())
		}
	}
	// Nobody has to wait for an answer that is there.
	for i := range 8 {
		<-ask(t, p, fmt.Sprint("other", i))
	}
	for _, path := range append(paths, "/pass/apple?cardId=x", "/pass/apple?slug=abcd2345&mode=anything") {
		if rec := get(s, path); rec.Code != 200 || first[path] != nil && !bytes.Equal(rec.Body.Bytes(), first[path]) {
			t.Errorf("%s again: %d, not the same answer", path, rec.Code)
		}
	}
	if s.made.Load() != 3 {
		t.Errorf("%d answers made", s.made.Load())
	}
}

func TestNameOfACardStaysOutOfTheLog(t *testing.T) {
	s, log := withCardAndPictures(t), logOf(t)
	for path, line := range map[string]string{"/v/abcd2345": "vcf served", "/pass/apple?slug=abcd2345": "pass requested"} {
		if rec := get(s, path); rec.Code != 200 || !strings.Contains(log.String(), line) || strings.Contains(log.String(), "Ada") {
			t.Errorf("%s: %d, log: %s", path, rec.Code, log)
		}
	}
}

// What a card shows is what it is now.
func TestChangedCardIsMadeAgain(t *testing.T) {
	s := withCardAndPictures(t)
	get(s, "/v/abcd2345")
	for i, card := range []string{
		strings.Replace(adasCard, "Ada", "Ada Lovelace", 1),
		strings.Replace(adasCard, "v=1", "v=2", 1),
		strings.Replace(adasCard, `"slug"`, `"phones":["+1"],"slug"`, 1),
	} {
		s.set(card)
		if rec := get(s, "/v/abcd2345"); rec.Code != 200 || int(s.made.Load()) != i+2 {
			t.Errorf("%s: %d, %d made", card, rec.Code, s.made.Load())
		}
	}
	s.set("")
	for _, path := range []string{"/v/abcd2345", "/pass/apple?slug=abcd2345"} {
		if rec := get(s, path); rec.Code != 404 {
			t.Errorf("%s of a deleted card: %d", path, rec.Code)
		}
	}
}

// A photo that did not come may come for the next caller. One that we never
// fetch makes no difference.
func TestAnswerWithoutItsPhotoIsNotKept(t *testing.T) {
	s := withCardAndPictures(t)
	good := s.photo
	s.photo = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }
	if rec := get(s, "/v/abcd2345"); rec.Code != 200 || hasPhoto(rec) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	s.photo = good
	if rec := get(s, "/v/abcd2345"); rec.Code != 200 || !hasPhoto(rec) {
		t.Error("the contact file stays without its photo")
	}

	// The same with a logo.
	s.set(`{"slug":"abcd2345","name":"Ada","brandLogoUrl":"https://cdn.example/a-brand?v=1"}`)
	s.photo = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }
	without := get(s, "/pass/apple?slug=abcd2345").Body.Len()
	s.photo = good
	if with := get(s, "/pass/apple?slug=abcd2345").Body.Len(); with == without {
		t.Error("the pass stays without its logo")
	}

	s.set(strings.Replace(adasCard, "Ada", "Bea", 1)[:len(adasCard)-1] + `,"brandLogoUrl":"https://logo.clearbit.com/x"}`)
	s.made.Store(0)
	for range 2 {
		get(s, "/pass/apple?slug=abcd2345")
	}
	if s.made.Load() != 1 {
		t.Errorf("made %d times because of a logo that never comes", s.made.Load())
	}
}

// Everybody in the room scans the same card.
func TestManyAskForOneCard(t *testing.T) {
	s := withCardAndPictures(t)
	for _, callers := range []int{50, 500} { // the first ones wait until it is made
		codes := make(chan int, callers)
		for range callers {
			go func() { codes <- get(s, "/v/abcd2345").Code }()
		}
		for range callers {
			if code := <-codes; code != 200 {
				t.Errorf("one of %d: %d", callers, code)
			}
		}
	}
	if s.made.Load() > 2 {
		t.Errorf("made %d times", s.made.Load())
	}
}

func TestShelf(t *testing.T) {
	s := &shelf{room: 100 << 10, age: time.Minute}
	of := func(i int) [sha256.Size]byte { return sha256.Sum256(fmt.Append(nil, i)) }
	for i := range 9 { // nine of 10 KB have room, and what they cost besides
		s.put(of(i), make([]byte, 10<<10))
	}
	if s.get(of(0)) == nil {
		t.Fatal("the first of nine is gone")
	}
	s.put(of(9), make([]byte, 10<<10))
	if s.get(of(0)) == nil || s.get(of(1)) != nil || s.get(of(2)) == nil || len(s.all) != 9 {
		t.Errorf("not the one that nobody used for longest made room, %d left", len(s.all))
	}
	s.all[len(s.all)-1].made = time.Now().Add(-2 * time.Minute)
	if s.get(of(3)) == nil || len(s.all) != 8 || s.get(of(2)) != nil {
		t.Error("an old answer is still there")
	}
	s.put(of(10), make([]byte, 200<<10))
	if len(s.all) != 0 {
		t.Errorf("%d answers beside one that is larger than the room", len(s.all))
	}
	for i := range 1000 { // small ones count for more than their bytes
		s.put(of(i), []byte("x"))
	}
	if len(s.all) > 100 {
		t.Errorf("%d small answers", len(s.all))
	}
}
