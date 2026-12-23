package main

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dynolabs-io/api/services/pass-signer/pkpass"
	"github.com/dynolabs-io/api/shared/assertion"
)

// throwawaySigner signs with a certificate made for this one test.
func throwawaySigner(t *testing.T) *pkpass.Signer {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "throwaway"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	crt := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	s, err := pkpass.LoadSigner(crt, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), crt)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func get(h http.Handler, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	return rec
}

// Only vcard-api can say that a card does not exist, and what went wrong
// inside is nobody else's business.
func TestCardThatCannotBeRead(t *testing.T) {
	status := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/internal/scan-events" {
			return // sent in the background, at any time
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte("pq: secret detail"))
	}))
	defer api.Close()
	signer := throwawaySigner(t)
	mux := (&server{signer: signer, apiBase: api.URL}).mux()
	down := (&server{signer: signer, apiBase: "http://127.0.0.1:1"}).mux()
	for _, path := range []string{"/pass/apple?slug=abcd2345", "/pass/apple?cardId=x", "/v/abcd2345"} {
		for upstream, want := range map[int]int{404: 404, 500: 502, 503: 502, 200: 502 /* no JSON */} {
			status = upstream
			rec := get(mux, path)
			if rec.Code != want || strings.Contains(rec.Body.String(), "secret") {
				t.Errorf("%s, vcard-api %d: %d %s", path, upstream, rec.Code, rec.Body)
			}
		}
		if rec := get(down, path); rec.Code != 502 || strings.Contains(rec.Body.String(), "127.0.0.1") {
			t.Errorf("%s, vcard-api down: %d %s", path, rec.Code, rec.Body)
		}
	}
}

// A pass is public, so the token in it must open that pass only.
func TestEveryPassHasItsOwnToken(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"slug":"abcd2345","name":"Ada"}`))
	}))
	defer api.Close()
	mux := (&server{signer: throwawaySigner(t), apiBase: api.URL, walletBase: "https://api.example", walletToken: "shared"}).mux()
	for _, mode := range []string{"online", "offline"} {
		rec := get(mux, "/pass/apple?slug=abcd2345&mode="+mode)
		if rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		z, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
		if err != nil {
			t.Fatal(err)
		}
		f, err := z.Open("pass.json")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(f)
		var pass struct{ SerialNumber, AuthenticationToken string }
		if err := json.Unmarshal(b, &pass); err != nil {
			t.Fatal(err)
		}
		if pass.SerialNumber != "abcd2345-"+mode || pass.AuthenticationToken != assertion.WalletToken("shared", pass.SerialNumber) {
			t.Errorf("%s: serial %q, token %q", mode, pass.SerialNumber, pass.AuthenticationToken)
		}
	}
}

// stuckWriter is a caller who asks for a pass and never reads it.
type stuckWriter struct {
	*httptest.ResponseRecorder
	writing, release chan struct{}
}

func (w stuckWriter) Write(b []byte) (int, error) {
	close(w.writing)
	<-w.release
	return len(b), nil
}

// Pictures are drawn one at a time, and few requests are worked on at once.
// Readers who never read must not hold up the rest.
func TestSlowReaderBlocksNobody(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"slug":"abcd2345","name":"Ada"}`))
	}))
	defer api.Close()
	mux := (&server{signer: throwawaySigner(t), apiBase: api.URL}).mux()
	release := make(chan struct{})
	defer close(release)
	for i := range 20 {
		stuck := stuckWriter{httptest.NewRecorder(), make(chan struct{}), release}
		go mux.ServeHTTP(stuck, httptest.NewRequest("GET", []string{"/pass/apple?slug=abcd2345", "/v/abcd2345"}[i%2], nil))
		select {
		case <-stuck.writing:
		case <-time.After(20 * time.Second):
			t.Fatalf("reader %d waits for the ones before", i)
		}
	}
	done := make(chan int, 1)
	go func() { done <- get(mux, "/pass/apple?slug=abcd2345").Code }()
	select {
	case code := <-done:
		if code != 200 {
			t.Error(code)
		}
	case <-time.After(20 * time.Second):
		t.Error("the second pass waits for the first reader")
	}
}

// Passes and contact files together: eight are worked on, the next caller
// waits for a moment and is then asked to come back.
func TestRequestsInWorkAreBounded(t *testing.T) {
	arrived, release := make(chan struct{}, 100), make(chan struct{})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/internal/scan-events" {
			return
		}
		arrived <- struct{}{}
		<-release
		_, _ = w.Write([]byte(`{"slug":"abcd2345","name":"Ada"}`))
	}))
	defer api.Close()
	letGo := sync.OnceFunc(func() { close(release) })
	defer letGo()
	inWorkFor(t, newPlaces(8, 2, 64, 200*time.Millisecond))
	mux := (&server{signer: throwawaySigner(t), apiBase: api.URL}).mux()
	paths := []string{"/pass/apple?slug=abcd2345", "/v/abcd2345"}
	codes := make(chan int, 8)
	for i := range 8 {
		go func() { codes <- get(mux, fmt.Sprintf("%s%d", paths[i%2], i)).Code }()
	}
	eventually(t, "eight are worked on", func() bool { return len(arrived) == 8 })
	for _, path := range paths {
		one := make(chan *httptest.ResponseRecorder, 1)
		go func() { one <- get(mux, path) }()
		select {
		case rec := <-one:
			if rec.Code != 503 || rec.Header().Get("Retry-After") == "" {
				t.Errorf("%s: %d, Retry-After %q", path, rec.Code, rec.Header().Get("Retry-After"))
			}
		case <-time.After(5 * time.Second):
			t.Errorf("%s: a ninth request is worked on", path)
		}
	}
	if rec := get(mux, "/readyz"); rec.Code != 200 {
		t.Errorf("busy is not unready: %d", rec.Code)
	}
	letGo()
	for range 8 {
		if code := <-codes; code != 200 {
			t.Errorf("one of the eight: %d", code)
		}
	}
	for range 20 { // every place is free again, also after a refusal
		for _, path := range paths {
			if code := get(mux, path).Code; code != 200 {
				t.Errorf("%s afterwards: %d", path, code)
			}
		}
	}
}

// GOMEMLIMIT is the operator's word; the runtime reads it before main starts.
func TestMemoryLimit(t *testing.T) {
	before := debug.SetMemoryLimit(200 << 20)
	defer debug.SetMemoryLimit(before)
	for setting, want := range map[string]int64{"200MiB": 200 << 20, "": 100 << 20} {
		t.Setenv("GOMEMLIMIT", setting)
		debug.SetMemoryLimit(200 << 20)
		limitMemory()
		if got := debug.SetMemoryLimit(-1); got != want {
			t.Errorf("GOMEMLIMIT=%q: %d MiB", setting, got>>20)
		}
	}
}

// The request is read before a place is taken, so it has to be small.
func TestLongPassRequestIsRefused(t *testing.T) {
	mux := (&server{signer: throwawaySigner(t), apiBase: "http://127.0.0.1:1"}).mux()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/pass/apple", strings.NewReader(`{"slug":"`+strings.Repeat("a", 1<<20)+`"}`)))
	if rec.Code != 400 {
		t.Error(rec.Code)
	}
}
