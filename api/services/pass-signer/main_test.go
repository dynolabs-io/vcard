package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dynolabs-io/api/services/pass-signer/pkpass"
	"github.com/dynolabs-io/api/shared/assertion"
)

// throwawaySigner signs with a certificate made for this one test, which also
// starts without answers of the test before.
func throwawaySigner(t *testing.T) *pkpass.Signer {
	kept.mu.Lock()
	kept.all = nil
	kept.mu.Unlock()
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

// Each pass and contact file that went out is counted, also when many go out at
// the same moment, but not one for a caller who is asked to come back.
func TestScansAreReported(t *testing.T) {
	var arrived atomic.Int32
	kinds, hang := make(chan string, 10), make(chan struct{})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/internal/scan-events" {
			_, _ = w.Write([]byte(`{"slug":"abcd2345","name":"Ada"}`))
			return
		}
		var report struct{ TargetSlug, Kind, UAFamily string }
		_ = json.NewDecoder(r.Body).Decode(&report)
		if arrived.Add(1) <= 3 {
			kinds <- report.TargetSlug + " " + report.Kind
			return
		}
		<-hang
	}))
	defer api.Close()
	p := inWorkFor(t, newPlaces(1, 1, 64, 50*time.Millisecond))
	mux := (&server{signer: throwawaySigner(t), apiBase: api.URL}).mux()

	done := <-ask(t, p, "other")
	for _, path := range []string{"/pass/apple?slug=abcd2345", "/v/abcd2345"} {
		if rec := get(mux, path); rec.Code != 503 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
	}
	done()
	get(mux, "/pass/apple?cardId=x") // has no name to count for
	for path, want := range map[string]string{
		"/pass/apple?slug=abcd2345":              "abcd2345 pkpass",
		"/pass/apple?slug=abcd2345&mode=offline": "abcd2345 pkpass",
		"/v/abcd2345":                            "abcd2345 vcf",
	} {
		if rec := get(mux, path); rec.Code != 200 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
		if got := <-kinds; got != want { // the refused ones would come first
			t.Errorf("%s: reported %q", path, got)
		}
	}

	for range 40 {
		if rec := get(mux, "/v/abcd2345"); rec.Code != 200 {
			t.Error(rec.Code)
		}
	}
	eventually(t, "sixteen are under way", func() bool { return arrived.Load() >= 3+16 })
	close(hang)
	eventually(t, "all arrived", func() bool { return arrived.Load() == 3+40 && len(reporting) == 0 && len(reports) == 0 })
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

// Passes and contact files together: when eight are worked on, the next caller
// waits for a moment and is then asked to come back.
func TestRequestsInWorkAreBounded(t *testing.T) {
	p := inWorkFor(t, newPlaces(8, 2, 64, 200*time.Millisecond))
	s := withCardAndPictures(t)
	photo := s.photo
	s.photo = func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		free := p.free
		p.mu.Unlock()
		if free != 7 {
			t.Errorf("%d places free while one is worked on", free)
		}
		photo(w, r)
	}
	var working []func()
	for i := range 8 {
		working = append(working, <-ask(t, p, fmt.Sprint("other", i)))
	}
	paths := []string{"/pass/apple?slug=abcd2345", "/v/abcd2345"}
	for _, path := range paths {
		if rec := get(s, path); rec.Code != 503 || rec.Header().Get("Retry-After") == "" || !strings.Contains(rec.Body.String(), "busy") {
			t.Errorf("%s: %d %s, Retry-After %q", path, rec.Code, rec.Body, rec.Header().Get("Retry-After"))
		}
	}
	if rec := get(s, "/readyz"); rec.Code != 200 {
		t.Errorf("busy is not unready: %d", rec.Code)
	}
	for _, done := range working {
		done()
	}
	for i := range 4 { // more than a card has places: they are given back
		s.set(strings.Replace(adasCard, "Ada", fmt.Sprint("Ada", i), 1))
		for _, path := range paths {
			if code := get(s, path).Code; code != 200 {
				t.Errorf("%s afterwards: %d", path, code)
			}
		}
	}
}

// One at a time works on pictures, a pass or a contact file, and it is not the
// one with the most patience who comes next: see places.
func TestPicturesAreDrawnInTurn(t *testing.T) {
	inWorkFor(t, newPlaces(8, 2, 64, time.Minute))
	s := withCardAndPictures(t)
	drawn := <-ask(t, drawing, "other")
	codes := make(chan int, 2)
	for _, path := range []string{"/pass/apple?slug=abcd2345", "/v/abcd2345"} {
		go func() { codes <- get(s, path).Code }()
	}
	eventually(t, "both wait for their turn", func() bool { return drawing.waiting() == 2 })
	drawing.mu.Lock()
	if drawing.cards["abcd2345 online"] == nil || drawing.cards["abcd2345 contact file"] == nil {
		t.Errorf("not by card and kind: %v", drawing.cards)
	}
	drawing.mu.Unlock()
	drawn()
	for range 2 {
		if code := <-codes; code != 200 {
			t.Error(code)
		}
	}
	if drawing.free != 1 {
		t.Error("the turn is not given back")
	}
}

// The calls to vcard-api come first, and they are bounded as well.
func TestCallsToTheCardServiceAreBounded(t *testing.T) {
	s := withCardAndPictures(t)
	for range cap(asking) {
		asking <- struct{}{}
	}
	for _, path := range []string{"/pass/apple?slug=abcd2345", "/v/abcd2345"} {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest("GET", path, nil).WithContext(ctx))
		cancel()
		if rec.Code != 503 || rec.Header().Get("Retry-After") == "" {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
	for range cap(asking) {
		<-asking
	}
	for range 2 * cap(asking) {
		if rec := get(s, "/v/abcd2345"); rec.Code != 200 {
			t.Fatal(rec.Code)
		}
	}
}

// All of this has to fit into the 128 MiB of the container, whatever the tests
// above bring along.
func TestNumbersInUse(t *testing.T) {
	for what, ok := range map[string]bool{
		"in work": inWork.free == 8 && inWork.perCard == 2 && inWork.queue == 64 && inWork.patience == 5*time.Second,
		"drawing": drawing.free == 1 && drawing.perCard == 1 && drawing.queue >= inWork.free && drawing.patience == time.Minute,
		"asking":  cap(asking) == 16,
		"reports": cap(reporting) == 16 && cap(reports) == 1000,
		"sending": sending.room == 16<<20 && sending.limit == time.Minute,
		"kept":    kept.room == 16<<20 && kept.age == 10*time.Minute,
	} {
		if !ok {
			t.Error(what)
		}
	}
}

// main itself, in a process of its own: a server without our limits would keep
// a caller who never finishes his request.
func TestMainHasTheLimits(t *testing.T) {
	if os.Getenv("LISTEN_ADDR") != "" {
		go func() { _, _ = io.Copy(io.Discard, os.Stdin); os.Exit(0) }() // ends with the test
		main()
		return
	}
	t.Parallel()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestMainHasTheLimits$")
	cmd.Env = append(os.Environ(), "LISTEN_ADDR="+addr, "PASS_SIGNER_STUB=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close(); _ = cmd.Wait() }()
	eventually(t, "it answers", func() bool {
		res, err := http.Get("http://" + addr + "/healthz")
		if err == nil {
			res.Body.Close()
		}
		return err == nil && res.StatusCode == 200
	})
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = c.Write([]byte("GET /healthz HTTP/1.1\r\n"))
	_ = c.SetReadDeadline(time.Now().Add(30 * time.Second))
	if _, err := io.Copy(io.Discard, c); err != nil {
		t.Errorf("half a request is waited for: %v", err)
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
