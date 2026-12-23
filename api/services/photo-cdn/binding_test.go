package main

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// bind writes the files of an object-storage binding, some of them changed.
func bind(t *testing.T, endpoint string, more map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	content := map[string]string{
		"endpoint": endpoint, "bucket": "photos-of-one", "region": "somewhere-1", "path-style": "true",
		"access-key-id": "id", "secret-access-key": "p@ss/word+=", "ca.crt": "", "type": "s3", "provider": "test",
	}
	for name, v := range more {
		content[name] = v
	}
	for name, v := range content {
		if v == "absent" {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// calls records what a store is asked and answers that all is there.
type calls struct {
	mu   sync.Mutex
	seen []string
	auth string
}

func (c *calls) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen = append(c.seen, r.Method+" "+r.Host+r.URL.RequestURI())
	c.auth = r.Header.Get("Authorization")
}

func TestStoreFromFiles(t *testing.T) {
	c := &calls{}
	plain := httptest.NewServer(c)
	defer plain.Close()
	secure := httptest.NewTLSServer(c)
	defer secure.Close()
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: secure.Certificate().Raw}))
	host := func(s *httptest.Server) string { _, h, _ := strings.Cut(s.URL, "://"); return h }

	for _, x := range []struct {
		name, endpoint, ca string
		asks               string // "" when the store must not be reached
	}{
		{"http", plain.URL, "", "HEAD " + host(plain) + "/photos-of-one/"},
		{"a slash and a line break", plain.URL + "/\n", "\n", "HEAD " + host(plain) + "/photos-of-one/"},
		{"https with its authority", secure.URL, ca, "HEAD " + host(secure) + "/photos-of-one/"},
		{"https without it", secure.URL, "", ""},
		{"no file for it", secure.URL, "absent", ""},
	} {
		c.seen, c.auth = nil, ""
		t.Setenv("STORE_BINDING_DIR", bind(t, x.endpoint, map[string]string{"ca.crt": x.ca}))
		s, _, ours, err := openStore()
		if err != nil || ours || s.bucket != "photos-of-one" {
			t.Fatalf("%s: bucket %q, make it ourselves: %v, %v", x.name, s.bucket, ours, err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		if err := s.Ready(ctx); (err == nil) != (x.asks != "") {
			t.Errorf("%s: %v", x.name, err)
		}
		cancel()
		if got := strings.Join(c.seen, ", "); got != x.asks {
			t.Errorf("%s: the store was asked %q, want %q", x.name, got, x.asks)
		}
		if x.asks != "" && !strings.Contains(c.auth, "Credential=id/") || strings.Contains(c.auth, "Credential") && !strings.Contains(c.auth, "/somewhere-1/s3/") {
			t.Errorf("%s: signed as %q", x.name, c.auth)
		}
	}
}

func TestPathStyleIsAText(t *testing.T) {
	for style, want := range map[string]string{
		"true": "http://store.example/photos-of-one/", "false": "http://photos-of-one.store.example/", "false\n": "http://photos-of-one.store.example/",
	} {
		s, _, err := boundStore(bind(t, "http://store.example", map[string]string{"path-style": style}))
		if err != nil {
			t.Fatal(err)
		}
		u, err := s.mc.PresignedGetObject(t.Context(), "photos-of-one", "x", time.Second, nil)
		if err != nil || !strings.HasPrefix(u.String(), want+"x?") {
			t.Errorf("%q: %v, %v", style, u, err)
		}
	}
}

func TestWrongFilesAreNamed(t *testing.T) {
	const content = "secret-content"
	for name, values := range map[string][]string{
		"endpoint":          {"absent", "", "store.example:9000", "ftp://store.example", "https://", "https://store.example/" + content, "https://" + content + " x"},
		"bucket":            {"absent", "\n"},
		"region":            {"absent"},
		"access-key-id":     {"absent"},
		"secret-access-key": {"absent", ""},
		"path-style":        {"absent", content},
		"ca.crt":            {content},
	} {
		for _, v := range values {
			dir := bind(t, "https://store.example", map[string]string{name: v})
			t.Setenv("STORE_BINDING_DIR", dir)
			_, _, _, err := openStore()
			if err == nil || !strings.Contains(err.Error(), filepath.Join(dir, name)) || strings.Contains(err.Error(), content) {
				t.Errorf("%s %q: %v", name, v, err)
			}
		}
	}
}

func TestStrictNeedsTheFolder(t *testing.T) {
	t.Setenv("S3_ENDPOINT", "http://store.example")
	if s, endpoint, ours, err := openStore(); err != nil || !ours || endpoint != "store.example" || s.bucket != "vcard-photos" {
		t.Errorf("today's variables: %q, bucket %q, ours %v, %v", endpoint, s.bucket, ours, err)
	}
	t.Setenv("VCARD_STRICT", "1")
	if _, _, _, err := openStore(); err == nil || !strings.Contains(err.Error(), "STORE_BINDING_DIR") {
		t.Errorf("strict without a folder: %v", err)
	}
}
