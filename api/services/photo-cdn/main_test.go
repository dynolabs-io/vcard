package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

var png = []byte("\x89PNG\r\n\x1a\n0000")

type memStore struct {
	m   map[string][]byte
	err error
}

func (s memStore) Put(_ context.Context, k, _ string, b []byte) error { s.m[k] = b; return s.err }
func (s memStore) Delete(_ context.Context, k string) error           { delete(s.m, k); return s.err }
func (s memStore) Ready(context.Context) error                        { return s.err }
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
	mux.HandleFunc("/v1/c/{slug}/access", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost { // before an upload, with the name of the image
			r.SetPathValue("slug", strings.TrimSuffix(r.PathValue("slug"), "-brand"))
		}
		switch {
		case r.PathValue("slug") == "broken22":
			w.WriteHeader(http.StatusInternalServerError)
		case r.PathValue("slug") == "busy2345": // the old picture is being removed right now
			w.WriteHeader(http.StatusServiceUnavailable)
		case len(r.Header.Get("X-Device-Id")) > 200:
			w.WriteHeader(http.StatusBadRequest)
		case slices.Contains([]string{"gone2345", "abcd2345-photo", "abcd2345-brand"}, r.PathValue("slug")) && r.Header.Get("Authorization") == "Bearer cleanup":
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
	mux := newMux(photos, ownerCheck(fakeAPI(t).URL), "https://cdn.example", nil)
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
		{"impossible device", "POST", "/p/abcd2345", "X-Device-Id", strings.Repeat("a", 201), png, 400},
		{"impossible device deletes", "DELETE", "/p/abcd2345", "X-Device-Id", strings.Repeat("a", 201), nil, 400},
		{"no such card", "POST", "/p/zzzz2345", "X-Device-Id", "mine", png, 404},
		{"check unavailable", "POST", "/p/broken22", "X-Device-Id", "mine", png, 502},
		{"try again", "POST", "/p/busy2345", "X-Device-Id", "mine", png, 503},
		{"owner upload by device", "POST", "/p/abcd2345", "X-Device-Id", "mine", png, 201},
		{"owner logo by session", "POST", "/p/abcd2345-brand", "Authorization", "Bearer mine", png, 201},
		{"owner uploads a non-image", "POST", "/p/abcd2345", "X-Device-Id", "mine", []byte("<html>"), 400},
		{"public read", "GET", "/p/abcd2345", "", "", nil, 200},
		{"clean-up by a stranger", "DELETE", "/p/gone2345", "X-Device-Id", "mine", nil, 404},
		{"clean-up by vcard-api", "DELETE", "/p/gone2345", "Authorization", "Bearer cleanup", nil, 204},
		{"owner deletes one image", "DELETE", "/p/abcd2345-brand", "X-Device-Id", "mine", nil, 404},
		{"unknown image", "DELETE", "/p/abcd2345-other", "Authorization", "Bearer cleanup", nil, 400},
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

// vcard-api removes the photo or the logo alone when the owner took it off.
func TestOneImageIsRemoved(t *testing.T) {
	api := fakeAPI(t)
	for name, left := range map[string]string{"abcd2345-photo": "abcd2345-brand.jpg", "abcd2345-brand": "abcd2345.jpg"} {
		photos := memStore{m: map[string][]byte{"abcd2345.jpg": png, "abcd2345-brand.jpg": png}}
		r := httptest.NewRequest("DELETE", "/p/"+name, nil)
		r.Header.Set("Authorization", "Bearer cleanup")
		rec := httptest.NewRecorder()
		newMux(photos, ownerCheck(api.URL), "", nil).ServeHTTP(rec, r)
		if _, ok := photos.m[left]; rec.Code != 204 || len(photos.m) != 1 || !ok {
			t.Errorf("%s: %d, %d images left", name, rec.Code, len(photos.m))
		}
	}
}

// vcard-api must hear of an upload before the image is stored, and under its
// name: a removal it has queued would take the new image.
func TestUploadIsAnnounced(t *testing.T) {
	for _, name := range []string{"abcd2345", "abcd2345-brand"} {
		photos := memStore{m: map[string][]byte{}}
		var asked []string
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			asked = append(asked, fmt.Sprintf("%s %s, %d stored", r.Method, r.URL.Path, len(photos.m)))
			w.WriteHeader(http.StatusNoContent)
		}))
		defer api.Close()
		rec := httptest.NewRecorder()
		newMux(photos, ownerCheck(api.URL), "", nil).ServeHTTP(rec, httptest.NewRequest("POST", "/p/"+name, bytes.NewReader(png)))
		if want := "POST /v1/c/" + name + "/access, 0 stored"; rec.Code != 201 || len(asked) == 0 || asked[0] != want {
			t.Errorf("%d, asked %q, want %q first", rec.Code, asked, want)
		}
	}
}

func TestStorageFailureIsNotNotFound(t *testing.T) {
	for want, err := range map[int]error{404: nil, 502: errors.New("access denied")} {
		rec := httptest.NewRecorder()
		newMux(memStore{m: map[string][]byte{}, err: err}, nil, "", nil).ServeHTTP(rec, httptest.NewRequest("GET", "/p/abcd2345", nil))
		if rec.Code != want {
			t.Errorf("store error %v: got %d, want %d", err, rec.Code, want)
		}
	}
}

// The card is deleted while its photo is being uploaded: the clean-up of the
// images has already run when this one is stored. Storage may keep the photo
// and still report an error, when only its answer gets lost.
func TestUploadOutlivedByTheCard(t *testing.T) {
	lost := errors.New("connection cut")
	for name, c := range map[string]struct {
		hangsUp bool
		store   error
	}{
		"caller waits": {}, "caller hangs up": {hangsUp: true},
		"storage reports an error": {store: lost}, "both": {hangsUp: true, store: lost},
	} {
		photos := memStore{m: map[string][]byte{}, err: c.store}
		ctx, hangUp := context.WithCancel(context.Background())
		defer hangUp()
		var asked int
		owner := func(r *http.Request, slug string) (int, bool) {
			asked++
			if slug != "abcd2345-brand" || r.Header.Get("X-Device-Id") != "mine" {
				t.Errorf("%s: asked for %q", name, slug)
			}
			if asked == 1 {
				return http.StatusNoContent, false
			}
			if c.hangsUp {
				hangUp()
			}
			if r.Context().Err() != nil {
				t.Errorf("%s: asked on a dead context", name)
			}
			return http.StatusNotFound, false
		}
		r := httptest.NewRequest("POST", "/p/abcd2345-brand", bytes.NewReader(png)).WithContext(ctx)
		r.Header.Set("X-Device-Id", "mine")
		rec := httptest.NewRecorder()
		newMux(photos, owner, "", nil).ServeHTTP(rec, r)
		if rec.Code != 404 || len(photos.m) != 0 {
			t.Errorf("%s: %d, %d photos left", name, rec.Code, len(photos.m))
		}
	}
}

// A store that fails for a card that lives is a failure, and nothing is taken
// away: the photo there may be the one the reader sees.
func TestFailedUploadIsReported(t *testing.T) {
	for _, second := range []int{http.StatusNoContent, http.StatusForbidden, http.StatusBadGateway} {
		photos := memStore{m: map[string][]byte{}, err: errors.New("disk full")}
		answers := []int{http.StatusNoContent, second}
		owner := func(*http.Request, string) (int, bool) { a := answers[0]; answers = answers[1:]; return a, false }
		rec := httptest.NewRecorder()
		newMux(photos, owner, "", nil).ServeHTTP(rec, httptest.NewRequest("POST", "/p/abcd2345", bytes.NewReader(png)))
		if rec.Code != 502 || len(photos.m) != 1 {
			t.Errorf("second answer %d: %d, %d photos", second, rec.Code, len(photos.m))
		}
	}
}

type probedStore struct {
	memStore
	asked int
	ready func(context.Context) error
}

func (s *probedStore) Ready(ctx context.Context) error { s.asked++; return s.ready(ctx) }

func TestReadyMeansStorageAnswers(t *testing.T) {
	yes := func(ctx context.Context) error { return ctx.Err() }
	down := func(context.Context) error { return errors.New("dial tcp 192.0.2.1: refused") }
	hangs := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	synctest.Test(t, func(t *testing.T) {
		photos := &probedStore{ready: yes}
		mux := newMux(photos, nil, "", nil)
		probe := func(ctx context.Context, path string, want int) {
			t.Helper()
			rec := httptest.NewRecorder()
			start := time.Now()
			mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil).WithContext(ctx))
			if rec.Code != want || strings.Contains(rec.Body.String(), "192.0.2.1") {
				t.Errorf("%s: %d %s, want %d", path, rec.Code, rec.Body, want)
			}
			if took := time.Since(start); took >= time.Second {
				t.Errorf("%s took %v; a kubelet waits one second", path, took)
			}
		}
		ctx := context.Background()
		gone, hangUp := context.WithCancel(ctx)
		hangUp()
		probe(gone, "/readyz", 200) // a caller who hangs up says nothing about storage
		for range 10 {
			probe(ctx, "/readyz", 200)
		}
		if photos.asked != 1 {
			t.Errorf("storage was asked %d times by 11 probes", photos.asked)
		}
		for _, state := range []struct {
			ready func(context.Context) error
			want  int
		}{{down, 503}, {hangs, 503}, {yes, 200}} {
			photos.ready = state.ready
			time.Sleep(10 * time.Second) // the next probe of a kubelet
			before := photos.asked
			for range 10 {
				probe(ctx, "/readyz", state.want)
			}
			if n := photos.asked - before; n != 1 {
				t.Errorf("storage was asked %d times by 10 probes", n)
			}
			// Restarting the process does not repair storage.
			probe(ctx, "/healthz", 200)
		}
	})
}

// What the client library makes of the answers a store gives.
func TestReadyAsksForTheBucket(t *testing.T) {
	var status atomic.Int32
	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet { // where is the bucket?
			_, _ = w.Write([]byte(`<LocationConstraint xmlns="http://s3.amazonaws.com/doc/2006-03-01/"></LocationConstraint>`))
			return
		}
		w.WriteHeader(int(status.Load()))
	}))
	defer s3.Close()
	mc, err := minio.New(strings.TrimPrefix(s3.URL, "http://"), &minio.Options{Creds: credentials.NewStaticV4("a", "b", "")})
	if err != nil {
		t.Fatal(err)
	}
	photos := minioStore{mc, "vcard-photos"}
	for code, ready := range map[int]bool{200: true, 403: false, 404: false, 503: false} {
		status.Store(int32(code))
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		if err := photos.Ready(ctx); (err == nil) != ready {
			t.Errorf("HTTP %d: %v", code, err)
		}
		cancel()
	}
	s3.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if photos.Ready(ctx) == nil {
		t.Error("ready without a store")
	}
}

func TestPublicAddressIsASetting(t *testing.T) {
	yes := func(*http.Request, string) (int, bool) { return http.StatusNoContent, false }
	for base, want := range map[string]string{
		"https://cdn.example":    `{"url":"https://cdn.example/p/abcd2345"}`,
		"https://img.example/v/": `{"url":"https://img.example/v/p/abcd2345"}`,
	} {
		rec := httptest.NewRecorder()
		newMux(memStore{m: map[string][]byte{}}, yes, base, nil).ServeHTTP(rec, httptest.NewRequest("POST", "/p/abcd2345", bytes.NewReader(png)))
		if got := strings.TrimSpace(rec.Body.String()); rec.Code != 201 || got != want {
			t.Errorf("%s: %d %s", base, rec.Code, got)
		}
	}
}
