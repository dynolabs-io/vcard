package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// The outside server whose addresses the app itself writes into cards:
// LinkedIn's for photos. PICTURE_HOSTS replaces it. Older builds also wrote
// logo.clearbit.com, which no longer exists.
const outsideHosts = "media.licdn.com"

// pictureTime is for all pictures of a card together. Whoever waits for them
// holds one of the few places in work.
const pictureTime = 3 * time.Second

// imageClient fetches card images. Anybody can make a card and pick those
// URLs, so without limits this service would request any in-cluster address on
// their behalf, or wait for a server that never answers. It asks our own CDN
// and the known outside servers only, and connects to public addresses only,
// checked after DNS so a hostname cannot hide a private target.
var imageClient = newImageClient(getenv("PHOTO_CDN_HOST", "cdn.dynolabs.io"), getenv("PICTURE_HOSTS", outsideHosts))

// newImageClient takes our own CDN, which cluster DNS may resolve to an
// internal address, and the comma-separated names of the other servers. A name
// with a leading dot stands for all names below it.
func newImageClient(cdn, others string) *http.Client {
	cdn = withPort(cdn)
	allowed := knownHosts{cdn}
	for _, h := range strings.Split(others, ",") {
		if h = strings.TrimSpace(h); h != "" {
			allowed = append(allowed, withPort(h))
		}
	}
	plain := &net.Dialer{Timeout: pictureTime}
	guarded := &net.Dialer{Timeout: pictureTime, Control: publicOnly}
	return &http.Client{
		Transport: onlyFrom{allowed, &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				if addr == cdn {
					return plain.DialContext(ctx, network, addr)
				}
				return guarded.DialContext(ctx, network, addr)
			},
			TLSHandshakeTimeout: pictureTime,
			MaxIdleConns:        10,
			IdleConnTimeout:     30 * time.Second,
		}},
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}
}

var errForeign = errors.New("refusing pictures from")

// onlyFrom lets requests for known servers through, each redirect as well.
type onlyFrom struct {
	knownHosts
	next http.RoundTripper
}

func (o onlyFrom) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" || !o.has(r.URL.Host) {
		return nil, fmt.Errorf("%w %q", errForeign, r.URL.Scheme+"://"+r.URL.Host)
	}
	return o.next.RoundTrip(r)
}

// knownHosts are names with their port: another port of a known server may
// well be one that never answers.
type knownHosts []string

func (l knownHosts) has(host string) bool {
	host = withPort(host)
	for _, h := range l {
		if host == h || h[0] == '.' && strings.HasSuffix(host, h) {
			return true
		}
	}
	return false
}

// withPort adds the port of https to a name that has none.
func withPort(host string) string {
	if _, _, err := net.SplitHostPort(host); err != nil {
		host = net.JoinHostPort(host, "443")
	}
	// Not strings.ToLower: it makes an i of \u0130, and the name service is
	// asked for another name than the one we compared.
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			r += 'a' - 'A'
		}
		return r
	}, host)
}

// fetchPictures downloads pictures of a card at the same time. In place of one
// that is refused, broken or late there is nil: the card goes out without it.
// whole is false when one may come the next time.
func fetchPictures(ctx context.Context, urls ...string) (pictures [][]byte, whole bool) {
	ctx, cancel := context.WithTimeout(ctx, pictureTime)
	defer cancel()
	pictures = make([][]byte, len(urls))
	var missing atomic.Bool
	var wg sync.WaitGroup
	for i, u := range urls {
		if u == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, err := fetchPicture(ctx, u)
			if err != nil {
				slog.Warn("picture left out", "err", withoutAddress(err))
				if !errors.Is(err, errForeign) {
					missing.Store(true)
				}
				return
			}
			pictures[i] = b
		}()
	}
	wg.Wait()
	return pictures, !missing.Load()
}

func fetchPicture(ctx context.Context, address string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return nil, err
	}
	res, err := imageClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("%s answers %d", res.Request.URL.Host, res.StatusCode)
	}
	// Cap at 500KB — Wallet rejects passes over ~640KB total.
	return io.ReadAll(io.LimitReader(res.Body, 500*1024))
}

// withoutAddress keeps the cause of a failed request. The address may be a
// long one, and a LinkedIn photo's leads to a person.
func withoutAddress(err error) error {
	if e := (*url.Error)(nil); errors.As(err, &e) {
		return e.Err
	}
	return err
}

func publicOnly(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	if !isPublic(ap.Addr()) {
		return fmt.Errorf("refusing non-public address %s", ap.Addr())
	}
	return nil
}

// Ranges of the IANA special-purpose registries that no public web server uses
// and that netip does not know. Some lead back inside: 6to4 (2002::/16) carries
// an IPv4 address, and so does Teredo in 2001::/23.
var special = prefixes(
	"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24",
	"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
	"2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20",
)

// Public IPv6 addresses are assigned from here only. That leaves out NAT64
// (64:ff9b::/96), IPv4-compatible (::/96) and site-local (fec0::/10) ones.
var globalIPv6 = netip.MustParsePrefix("2000::/3")

func isPublic(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Is6() && !globalIPv6.Contains(ip) {
		return false
	}
	for _, p := range special {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

func prefixes(list ...string) (out []netip.Prefix) {
	for _, s := range list {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}
