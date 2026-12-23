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
}
