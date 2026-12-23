package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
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
	if _, err := fetchThumbnail(context.Background(), srv.URL); err == nil || !strings.Contains(err.Error(), "non-public") {
		t.Errorf("loopback over https: %v", err)
	}
	if _, err := fetchThumbnail(context.Background(), "http://vcard-api.dynolabs.svc/"); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Errorf("plain http: %v", err)
	}
	if hit {
		t.Error("the internal server was reached")
	}

	// With PHOTO_CDN_URL no host is exempt, also not the empty one of
	// "https://:443/", which leads to ourselves. Plain http here, so that only
	// the dialer can refuse and not the certificate.
	plain := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer plain.Close()
	_, port, _ := strings.Cut(strings.TrimPrefix(plain.URL, "http://"), ":")
	if _, err := newImageClient("").Get("http://:" + port + "/"); err == nil || hit {
		t.Errorf("an address without a host was reached: %v", err)
	}
}
