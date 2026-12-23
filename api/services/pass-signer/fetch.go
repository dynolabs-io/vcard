package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// imageClient fetches card images. Card owners pick those URLs, so without
// limits this service would request any in-cluster address on their behalf.
// It connects to public addresses only, checked after DNS so a hostname
// cannot hide a private target, and follows redirects over https only.
var imageClient = newImageClient(getenv("PHOTO_CDN_HOST", "cdn.dynolabs.io"))

// newImageClient exempts trustedHost, our own CDN, which cluster DNS may
// resolve to an internal address.
func newImageClient(trustedHost string) *http.Client {
	plain := &net.Dialer{Timeout: 5 * time.Second}
	guarded := &net.Dialer{Timeout: 5 * time.Second, Control: publicOnly}
	return &http.Client{
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				if host, _, err := net.SplitHostPort(addr); err == nil && host == trustedHost {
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
