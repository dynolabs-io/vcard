package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestIsPublic(t *testing.T) {
	for ip, want := range map[string]bool{
		"8.8.8.8": true, "2606:4700::1111": true,
		"10.43.0.1": false, "172.16.3.4": false, "192.168.1.1": false, "100.64.0.1": false,
		"127.0.0.1": false, "::1": false, "0.0.0.0": false, "169.254.169.254": false,
		"fe80::1": false, "fd00::1": false, "::ffff:10.0.0.1": false,
		// Neighbours of the special ranges stay reachable.
		"1.0.0.1": true, "192.0.1.1": true, "198.17.255.255": true, "198.20.0.1": true,
		"203.0.114.1": true, "223.255.255.255": true, "2001:4860:4860::8888": true, "2a00:1450::1": true,
		// Special purpose, or a way to an IPv4 address inside.
		"0.1.2.3": false, "192.0.0.192": false, "192.0.2.1": false, "192.88.99.1": false,
		"198.18.0.1": false, "198.19.255.255": false, "198.51.100.1": false, "203.0.113.1": false,
		"224.0.0.1": false, "240.0.0.1": false, "255.255.255.255": false, "::ffff:198.18.0.1": false,
		"64:ff9b::a9fe:a9fe": false, "64:ff9b:1::a00:1": false, "::a00:1": false, "100::1": false,
		"2001::1": false, "2001:db8::1": false, "2002:a00:1::1": false, "3fff::1": false,
		"5f00::1": false, "fec0::1": false, "ff02::1": false,
	} {
		if got := isPublic(netip.MustParseAddr(ip)); got != want {
			t.Errorf("isPublic(%s) = %v", ip, got)
		}
	}
}

func TestImageFetchStaysOutside(t *testing.T) {
	hit := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "https://")
	useClient(t, newImageClient("cdn.example", host))
	if _, err := fetchPicture(context.Background(), srv.URL); err == nil || !strings.Contains(err.Error(), "non-public") {
		t.Errorf("a known name that leads inside: %v", err)
	}
	if _, err := fetchPicture(context.Background(), "http://"+host); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Errorf("plain http: %v", err)
	}
	if hit {
		t.Error("the internal server was reached")
	}

	// With PHOTO_CDN_URL no host is exempt, also not the empty one of
	// "https://:443/", which leads to ourselves.
	inside := newImageClient("", outsideHosts)
	for _, address := range []string{"https://:443/", "https:///x", "https://cdn.example/p/abcd2345"} {
		if _, err := inside.Get(address); err == nil || !strings.Contains(err.Error(), "refusing pictures") {
			t.Errorf("%s without a CDN of its own: %v", address, err)
		}
	}
}

// Our own CDN is the one server that may be inside: where the name service of
// the cluster knows it, the way does not lead over the internet.
func TestOwnCDNMayBeInside(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch at := r.URL.Path; {
		case at == "/large":
			_, _ = w.Write(make([]byte, 600<<10))
		case at == "/gone":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("a page that says so"))
		case len(at) > len("/x"): // /xxx leads to /xx and that to /x
			http.Redirect(w, r, at[:len(at)-1], http.StatusFound)
		default:
			_, _ = w.Write([]byte("picture"))
		}
	}))
	defer srv.Close()
	client := newImageClient(strings.TrimPrefix(srv.URL, "https://"), "")
	client.Transport.(onlyFrom).next.(*http.Transport).TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	useClient(t, client)
	for path, want := range map[string]int{"/x": 7, "/xxx": 7, "/xxxx": 0, "/gone": 0, "/large": 500 << 10} {
		if b, err := fetchPicture(context.Background(), srv.URL+path); len(b) != want || (err == nil) != (want > 0) {
			t.Errorf("%s: %d bytes, %v", path, len(b), err)
		}
	}
}

func useClient(t *testing.T, c *http.Client) {
	before := imageClient
	imageClient = c
	t.Cleanup(func() { imageClient = before })
}

// outside is an internet where every name leads to one server. The addresses
// that were asked are in the result; "cdn.example" is our own CDN.
func outside(t *testing.T, hosts string, h http.HandlerFunc) (asked func() string) {
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	client := newImageClient("cdn.example", hosts)
	transport := client.Transport.(onlyFrom).next.(*http.Transport)
	transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	transport.DisableKeepAlives = true
	var mu sync.Mutex
	var names []string
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		mu.Lock()
		names = append(names, addr)
		mu.Unlock()
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	useClient(t, client)
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		all := strings.Join(names, " ")
		names = nil
		return all
	}
}

// lockedLog can be read while something in the background still writes.
type lockedLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedLog) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(b)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func logOf(t *testing.T) *lockedLog {
	log := &lockedLog{}
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(log, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	return log
}

func TestOnlyKnownServersAreAsked(t *testing.T) {
	asked := outside(t, outsideHosts+", .many.example", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("picture")) })
	for address, want := range map[string]string{
		"https://cdn.example/p/abcd2345?v=1":          "cdn.example:443",
		"https://media.licdn.com/dms/image/x?e=1&t=2": "media.licdn.com:443",
		"https://MEDIA.licdn.com:443/dms/image/x":     "MEDIA.licdn.com:443",
		"https://logo.clearbit.com/example.com":       "",
		"https://a.many.example/x":                    "a.many.example:443",
		"https://many.example/x":                      "",
		"https://notmany.example/x":                   "",
		"https://slow.example/x":                      "",
		"https://media.licdn.com.slow.example/x":      "",
		"https://media.licdn.com@slow.example/x":      "",
		"https://xmedia.licdn.com/x":                  "",
		"https://media.l\u0130cdn.com/x":              "", // the name service is asked for another name
		"https://media.licdn.com:8443/x":              "",
		"https://cdn.example:81/x":                    "",
		"http://cdn.example/x":                        "",
		"file:///private/photo.jpg":                   "",
		"https:///x":                                  "",
	} {
		b, err := fetchPicture(context.Background(), address)
		if got := asked(); got != want || (err == nil) != (want != "") || (b != nil) != (want != "") {
			t.Errorf("%s: asked %q, %v", address, got, err)
		}
	}
}

func TestRedirectToAForeignServer(t *testing.T) {
	to := ""
	asked := outside(t, outsideHosts, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, to, http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("picture"))
	})
	for target, want := range map[string]string{
		"https://media.licdn.com/x": "cdn.example:443 media.licdn.com:443",
		"https://slow.example/x":    "cdn.example:443",
		"http://cdn.example/x":      "cdn.example:443",
	} {
		to = target
		_, err := fetchPicture(context.Background(), "https://cdn.example/start")
		if got := asked(); got != want || (err == nil) != strings.Contains(want, "licdn") {
			t.Errorf("redirect to %s: asked %q, %v", target, got, err)
		}
	}
}

// A card with a picture we do not fetch still gives a pass and a contact file,
// and the log does not keep whose picture it was.
func TestPictureFromAForeignServerIsLeftOut(t *testing.T) {
	asked := outside(t, outsideHosts, func(http.ResponseWriter, *http.Request) {})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"slug":"abcd2345","name":"Ada","photoUrl":"https://slow.example/ada-lovelace?token=1","brandLogoUrl":"https://cdn.example/broken"}`))
	}))
	defer api.Close()
	mux := (&server{signer: throwawaySigner(t), apiBase: api.URL}).mux()
	for path, want := range map[string]string{"/pass/apple?slug=abcd2345": "cdn.example:443", "/v/abcd2345": ""} {
		log := logOf(t)
		if rec := get(mux, path); rec.Code != 200 || rec.Body.Len() == 0 {
			t.Errorf("%s: %d", path, rec.Code)
		}
		if got := asked(); got != want {
			t.Errorf("%s: asked %q", path, got)
		}
		if strings.Count(log.String(), "picture left out") != 1 || !strings.Contains(log.String(), "slow.example") || strings.Contains(log.String(), "lovelace") {
			t.Errorf("%s: %s", path, log)
		}
	}
}

func TestPicturesShareOneTimeLimit(t *testing.T) {
	arrived := make(chan struct{}, 2)
	both := func(w http.ResponseWriter, r *http.Request) { // answers when it has been asked for both
		arrived <- struct{}{}
		for len(arrived) < 2 && r.Context().Err() == nil {
			time.Sleep(time.Millisecond)
		}
		_, _ = w.Write([]byte(r.URL.Path))
	}
	outside(t, outsideHosts, both)
	if got, whole := fetchPictures(context.Background(), "https://cdn.example/photo", "https://media.licdn.com/logo"); string(got[0]) != "/photo" || string(got[1]) != "/logo" || !whole {
		t.Errorf("one after the other: %q", got)
	}

	outside(t, outsideHosts, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"slug":"abcd2345","name":"Ada","photoUrl":"https://cdn.example/a","brandLogoUrl":"https://media.licdn.com/b"}`)
	}))
	defer api.Close()
	start := time.Now()
	rec := get((&server{signer: throwawaySigner(t), apiBase: api.URL}).mux(), "/pass/apple?slug=abcd2345")
	if took := time.Since(start); rec.Code != 200 || took < pictureTime || took > pictureTime+2*time.Second {
		t.Errorf("two silent servers: %d after %v", rec.Code, took)
	}
}
