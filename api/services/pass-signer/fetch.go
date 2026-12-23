package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"strings"
	"syscall"
	"time"
)

// imageClient fetches card images. Card owners pick those URLs, so without
// limits this service would request any in-cluster address on their behalf.
// It connects to public addresses only, checked after DNS so a hostname
// cannot hide a private target, and follows redirects over https only.
var imageClient = newImageClient(ownCDN.trusted())

// ownCDN is our photo-cdn. With PHOTO_CDN_URL set its pictures are fetched at
// that address: from inside the namespace the public one may not be reachable.
var ownCDN = cdn{host: getenv("PHOTO_CDN_HOST", "cdn.dynolabs.io"), url: os.Getenv("PHOTO_CDN_URL")}

type cdn struct {
	host string // where readers find it
	url  string // where we do, "" for the same place
}

// trusted is the host imageClient may reach at an internal address. When we
// have an address of our own for photo-cdn there is no need for one.
func (c cdn) trusted() string {
	if c.url != "" {
		return ""
	}
	return c.host
}

// inside translates the public address of a picture of ours. Only its name is
// taken over, whatever path the public address has in front of /p/, so a card
// cannot choose what else we ask for.
func (c cdn) inside(public *url.URL) (inside *url.URL, ours bool, err error) {
	if c.url == "" || !strings.EqualFold(public.Hostname(), c.host) {
		return nil, false, nil
	}
	front, name := path.Split(public.Path)
	if !strings.HasSuffix(front, "/p/") || name == "" {
		return nil, true, errors.New("no picture of photo-cdn")
	}
	inside, err = url.Parse(strings.TrimRight(c.url, "/") + "/p/" + url.PathEscape(name))
	return inside, true, err
}

// insideClient asks photo-cdn, which never sends us elsewhere.
var insideClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// newImageClient exempts trustedHost, our own CDN, which cluster DNS may
// resolve to an internal address. "" exempts nobody, also not an address that
// has no host: that one would lead to ourselves.
func newImageClient(trustedHost string) *http.Client {
	plain := &net.Dialer{Timeout: 5 * time.Second}
	guarded := &net.Dialer{Timeout: 5 * time.Second, Control: publicOnly}
	return &http.Client{
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				if host, _, err := net.SplitHostPort(addr); err == nil && host != "" && host == trustedHost {
					return plain.DialContext(ctx, network, addr)
				}
				return guarded.DialContext(ctx, network, addr)
			},
			TLSHandshakeTimeout: 5 * time.Second,
			MaxIdleConns:        10,
			IdleConnTimeout:     30 * time.Second,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "https" {
				return fmt.Errorf("refusing redirect to %q", req.URL.Scheme)
			}
			return nil
		},
	}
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
