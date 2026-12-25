// walk stands in for the live system while Maestro walks through the signed-in
// app on a simulator (scripts/ios-simulator.sh, .maestro/20-signed-in.yaml).
//
// It starts our own vcard-api, pass-signer and linkedin-oauth, routes to them
// as the live ingress does, plays LinkedIn's part of the sign-in, and does what
// other people and Ada's second phone do meanwhile. It is never part of an image.
//
// What it leaves out: photo-cdn, which needs an object store, so no picture is
// uploaded; web-profile, so no public page; Apple's certificates, so a Wallet
// pass is answered with 503.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"html"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

func main() {
	listen := flag.String("listen", "", "where the app looks for the server, as host:port")
	bin := flag.String("bin", "", "folder with the three services, built as build() in walk_test.go does")
	logs := flag.String("logs", "", "folder for what they write")
	phone := flag.String("phone", "", "id of the simulator")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	w := &walk{base: "http://" + *listen, storage: func() (string, error) { return storage(*phone) }}
	handler, wait, err := w.start(ctx, stop, *bin, *logs, os.Getenv("DATABASE_URL"))
	if err == nil {
		srv := &http.Server{Addr: *listen, Handler: handler, ReadHeaderTimeout: 10 * time.Second}
		context.AfterFunc(ctx, func() { _ = srv.Close() })
		log.Printf("listening on %s", *listen)
		err = srv.ListenAndServe()
	}
	stop()
	wait()
	if err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

type walk struct {
	base    string                 // the address of the gateway, as the app knows it
	storage func() (string, error) // the folder where the app on the phone keeps its cards
}

// start runs the services and returns the gateway. They end with ctx, and wait
// returns when they have. One that ends before calls stop.
func (w *walk) start(ctx context.Context, stop func(), bin, logs, database string) (gateway http.Handler, wait func(), err error) {
	var running sync.WaitGroup
	secret := "VCARD_HMAC_SECRET=" + random()
	vcard, pass, oauth := freeAddr(), freeAddr(), freeAddr()
	for name, env := range map[string][]string{
		"vcard-api": {"LISTEN_ADDR=" + vcard, "DATABASE_URL=" + database, secret,
			"PASS_SIGNER_URL=http://" + pass, "PHOTO_CDN_URL=http://127.0.0.1:9"}, // nothing listens there
		"pass-signer": {"LISTEN_ADDR=" + pass, "PASS_SIGNER_STUB=1",
			"VCARD_API_URL=http://" + vcard, "VCARD_URL_BASE=" + w.base},
		"linkedin-oauth": {"LISTEN_ADDR=" + oauth, secret, "LINKEDIN_CLIENT_ID=" + random(),
			"LINKEDIN_CLIENT_SECRET=" + random(), "LINKEDIN_CALLBACK_URL=" + w.base + "/oauth/linkedin/callback"},
	} {
		out, err := os.Create(filepath.Join(logs, name+".log"))
		if err != nil {
			return nil, running.Wait, err
		}
		cmd := exec.CommandContext(ctx, filepath.Join(bin, name))
		cmd.Env, cmd.Stdout, cmd.Stderr = env, out, out
		if err := cmd.Start(); err != nil {
			return nil, running.Wait, err
		}
		running.Go(func() {
			log.Printf("%s ended: %v", name, cmd.Wait())
			stop()
		})
	}
	for _, addr := range []string{vcard, pass, oauth} {
		if err := ready(ctx, "http://"+addr+"/readyz"); err != nil {
			return nil, running.Wait, err
		}
	}

	mux := http.NewServeMux()
	mux.Handle("/v1/", to(vcard))
	mux.Handle("/v1/internal/", http.NotFoundHandler())
	mux.Handle("/pass/", to(pass))
	mux.Handle("/v/", to(pass))
	mux.Handle("/oauth/linkedin/", to(oauth))
	w.playLinkedIn(mux)
	mux.HandleFunc("GET /walk/ready", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("POST /walk/others", step(w.others))
	mux.HandleFunc("POST /walk/second-phone", step(w.secondPhone))
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		a := &answer{rw, http.StatusOK}
		// Without the query, which holds the codes of a sign-in. Deferred: an answer that breaks off panics.
		defer func() { log.Printf("%s %s %d", r.Method, r.URL.Path, a.status) }()
		mux.ServeHTTP(a, r)
	}), running.Wait, nil
}

// answer remembers the status for the log.
type answer struct {
	http.ResponseWriter
	status int
}

func (a *answer) WriteHeader(status int) {
	a.status = status
	a.ResponseWriter.WriteHeader(status)
}

func to(addr string) http.Handler {
	return &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(&url.URL{Scheme: "http", Host: addr})
		r.SetXForwarded()
	}}
}

func step(do func() (any, error)) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		answer, err := do()
		if err != nil {
			log.Printf("%s: %v", r.URL.Path, err)
			http.Error(rw, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(rw).Encode(answer)
	}
}

// playLinkedIn answers what linkedin-oauth and the browser ask LinkedIn. Its
// code and its token are simply who the person is.
func (w *walk) playLinkedIn(mux *http.ServeMux) {
	mux.HandleFunc("GET /oauth/v2/authorization", func(rw http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		link := func(who string) string {
			return html.EscapeString(q.Get("redirect_uri") + "?" + url.Values{"code": {who}, "state": {q.Get("state")}}.Encode())
		}
		rw.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(rw, `<!doctype html><meta name="viewport" content="width=device-width"><title>Test sign-in</title>
<h1>Test sign-in</h1><p>This page stands in for LinkedIn. Invented people only.</p>`)
		for _, who := range slices.Sorted(maps.Keys(people)) {
			fmt.Fprintf(rw, `<p><a href="%s">Continue as %s</a></p>`, link(who), people[who].Name)
		}
	})
	mux.HandleFunc("POST /oauth/v2/accessToken", func(rw http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(rw).Encode(map[string]string{"access_token": r.FormValue("code")})
	})
	mux.HandleFunc("GET /v2/userinfo", func(rw http.ResponseWriter, r *http.Request) {
		who := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		_ = json.NewEncoder(rw).Encode(map[string]string{"sub": who, "name": people[who].Name, "email": people[who].Email})
	})
}

func ready(ctx context.Context, address string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for {
		req, _ := http.NewRequestWithContext(ctx, "GET", address, nil)
		if res, err := http.DefaultClient.Do(req); err == nil {
			res.Body.Close()
			if res.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s does not get ready", address)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func freeAddr() string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func random() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
