package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

var png = []byte("\x89PNG\r\n\x1a\n0000")

type memStore struct {
	m   map[string][]byte
	err error
}

func (s memStore) Put(_ context.Context, k, _ string, b []byte) error { s.m[k] = b; return s.err }
func (s memStore) Delete(_ context.Context, k string) error           { delete(s.m, k); return s.err }
func (s memStore) Get(_ context.Context, k string) (io.ReadCloser, string, int64, error) {
	if s.err != nil {
		return nil, "", 0, s.err
	}
	b, ok := s.m[k]
	if !ok {
		return nil, "", 0, errNoPhoto
	}
	return io.NopCloser(bytes.NewReader(b)), "image/png", int64(len(b)), nil
}

// fakeAPI answers the access check the way vcard-api does.
func fakeAPI(t *testing.T) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/c/{slug}/access", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.PathValue("slug") == "broken22":
			w.WriteHeader(http.StatusInternalServerError)
		case r.PathValue("slug") == "gone2345" && r.Header.Get("Authorization") == "Bearer cleanup":
			w.WriteHeader(http.StatusNoContent) // vcard-api knows its own signature
		case r.PathValue("slug") != "abcd2345":
			w.WriteHeader(http.StatusNotFound)
		case r.Header.Get("X-Device-Id") == "mine" || r.Header.Get("Authorization") == "Bearer mine":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func TestPhotoWritesNeedTheOwner(t *testing.T) {
	photos := memStore{m: map[string][]byte{"abcd2345.jpg": png, "abcd2345-brand.jpg": png}}
	mux := newMux(photos, ownerCheck(fakeAPI(t).URL), "https://cdn.example")
	do := func(method, path, header, value string, body []byte) int {
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		if header != "" {
			r.Header.Set(header, value)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec.Code
	}
	for _, c := range []struct {
		name, method, path, header, value string
		body                              []byte
		want                              int
	}{
		{"anonymous upload", "POST", "/p/abcd2345", "", "", png, 403},
		{"stranger upload", "POST", "/p/abcd2345", "X-Device-Id", "theirs", png, 403},
		{"stranger logo", "POST", "/p/abcd2345-brand", "X-Device-Id", "theirs", png, 403},
		{"stranger delete", "DELETE", "/p/abcd2345", "Authorization", "Bearer theirs", nil, 403},
		{"no such card", "POST", "/p/zzzz2345", "X-Device-Id", "mine", png, 404},
		{"check unavailable", "POST", "/p/broken22", "X-Device-Id", "mine", png, 502},
		{"owner upload by device", "POST", "/p/abcd2345", "X-Device-Id", "mine", png, 201},
		{"owner logo by session", "POST", "/p/abcd2345-brand", "Authorization", "Bearer mine", png, 201},
		{"owner uploads a non-image", "POST", "/p/abcd2345", "X-Device-Id", "mine", []byte("<html>"), 400},
		{"public read", "GET", "/p/abcd2345", "", "", nil, 200},
		{"clean-up by a stranger", "DELETE", "/p/gone2345", "X-Device-Id", "mine", nil, 404},
		{"clean-up by vcard-api", "DELETE", "/p/gone2345", "Authorization", "Bearer cleanup", nil, 204},
		{"delete names the card", "DELETE", "/p/abcd2345-brand", "X-Device-Id", "mine", nil, 400},
	} {
		if got := do(c.method, c.path, c.header, c.value, c.body); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
	if len(photos.m) != 2 {
		t.Fatalf("store: %d objects, want 2", len(photos.m))
	}
	if got := do("DELETE", "/p/abcd2345", "X-Device-Id", "mine", nil); got != 204 || len(photos.m) != 0 {
		t.Fatalf("owner delete: %d, %d objects left", got, len(photos.m))
	}
}

func TestStorageFailureIsNotNotFound(t *testing.T) {
	for want, err := range map[int]error{404: nil, 502: errors.New("access denied")} {
		rec := httptest.NewRecorder()
		newMux(memStore{m: map[string][]byte{}, err: err}, nil, "").ServeHTTP(rec, httptest.NewRequest("GET", "/p/abcd2345", nil))
		if rec.Code != want {
			t.Errorf("store error %v: got %d, want %d", err, rec.Code, want)
		}
	}
}

// The card is deleted while its photo is being uploaded: the clean-up of the
// images has already run when this one is stored.
func TestUploadOutlivedByTheCard(t *testing.T) {
	for name, hangsUp := range map[string]bool{"caller waits": false, "caller hangs up": true} {
		photos := memStore{m: map[string][]byte{}}
		ctx, hangUp := context.WithCancel(context.Background())
		defer hangUp()
		var asked int
		owner := func(r *http.Request, slug string) int {
			asked++
			if slug != "abcd2345" || r.Header.Get("X-Device-Id") != "mine" {
				t.Errorf("%s: asked for %q", name, slug)
			}
			if asked == 1 {
				return http.StatusNoContent
			}
			if hangsUp {
				hangUp()
			}
			if r.Context().Err() != nil {
				t.Errorf("%s: asked on a dead context", name)
			}
			return http.StatusNotFound
		}
		r := httptest.NewRequest("POST", "/p/abcd2345-brand", bytes.NewReader(png)).WithContext(ctx)
		r.Header.Set("X-Device-Id", "mine")
		rec := httptest.NewRecorder()
		newMux(photos, owner, "").ServeHTTP(rec, r)
		if rec.Code != 404 || len(photos.m) != 0 {
			t.Errorf("%s: %d, %d photos left", name, rec.Code, len(photos.m))
		}
	}
}

func TestPublicAddressIsASetting(t *testing.T) {
	yes := func(*http.Request, string) int { return http.StatusNoContent }
	for base, want := range map[string]string{
		"https://cdn.example":    `{"url":"https://cdn.example/p/abcd2345"}`,
		"https://img.example/v/": `{"url":"https://img.example/v/p/abcd2345"}`,
	} {
		rec := httptest.NewRecorder()
		newMux(memStore{m: map[string][]byte{}}, yes, base).ServeHTTP(rec, httptest.NewRequest("POST", "/p/abcd2345", bytes.NewReader(png)))
		if got := strings.TrimSpace(rec.Body.String()); rec.Code != 201 || got != want {
			t.Errorf("%s: %d %s", base, rec.Code, got)
		}
	}
}
