package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dynolabs-io/api/services/pass-signer/pkpass"
	"github.com/dynolabs-io/api/shared/assertion"
	"github.com/dynolabs-io/api/shared/files"
)

func pems(s *pkpass.Signer) (cert, key string) {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.PassCert.Raw})),
		string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(s.PassKey)}))
}

// The certificate runs out once a year, so a new one has to work without a
// restart, and a wrong one must not take away what works.
func TestWalletFromFiles(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"slug":"abcd2345","name":"Ada"}`))
	}))
	defer api.Close()
	dir := t.TempDir()
	put := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("VCARD_FILES_DIR", dir)
	t.Setenv("WALLET_ENABLED", "true")
	feature, err := files.NewFeature("Apple Wallet", "WALLET_ENABLED", walletFiles...)
	if err != nil {
		t.Fatal(err)
	}
	s := &server{apiBase: api.URL, walletBase: "https://api.example", wallet: feature,
		signer: nil, walletToken: "from a variable"}
	mux := s.mux()

	off := func(when string) {
		t.Helper()
		if rec := get(mux, "/pass/apple?slug=abcd2345"); rec.Code != 503 {
			t.Errorf("%s: %d", when, rec.Code)
		}
		if rec := get(mux, "/readyz"); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"stub":true`) {
			t.Errorf("%s: readyz %d %s", when, rec.Code, rec.Body)
		}
		if rec := get(mux, "/v/abcd2345"); rec.Code != 200 {
			t.Errorf("%s: contact file %d", when, rec.Code)
		}
	}
	on := func(when string, signer *pkpass.Signer, secret string) {
		t.Helper()
		rec := get(mux, "/pass/apple?slug=abcd2345")
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", when, rec.Code, rec.Body)
		}
		z, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
		if err != nil {
			t.Fatal(err)
		}
		read := func(name string) []byte {
			f, err := z.Open(name)
			if err != nil {
				t.Fatal(err)
			}
			var b bytes.Buffer
			_, _ = b.ReadFrom(f)
			return b.Bytes()
		}
		var pass struct{ SerialNumber, AuthenticationToken string }
		if err := json.Unmarshal(read("pass.json"), &pass); err != nil {
			t.Fatal(err)
		}
		if pass.AuthenticationToken != assertion.WalletToken(secret, pass.SerialNumber) {
			t.Errorf("%s: the token is made from another secret", when)
		}
		if !bytes.Contains(read("signature"), signer.PassCert.Raw) {
			t.Errorf("%s: signed with another certificate", when)
		}
	}

	off("no files")
	first, second := throwawaySigner(t), throwawaySigner(t)
	cert, key := pems(first)
	put("passcert.pem", cert)
	put("passkey.pem", key)
	// Not one of the two: a signature holds this certificate as well, and we
	// look in it for the one that signed.
	wwdr, _ := pems(throwawaySigner(t))
	put("wwdr.pem", wwdr)
	off("wallet-updates missing")
	put("wallet-updates", "one\n")
	on("all files", first, "one")
	put("wallet-updates", "two")
	on("another secret", first, "two") // and not the pass of a moment ago

	newCert, newKey := pems(second)
	put("passcert.pem", newCert)
	on("the certificate without its key", first, "two")
	put("passkey.pem", newKey)
	on("renewed", second, "two")
	put("wwdr.pem", "no certificate")
	on("a broken file", second, "two")
	put("wwdr.pem", "")
	off("an empty file")

	t.Setenv("WALLET_ENABLED", "false")
	put("wwdr.pem", wwdr)
	if s.wallet, err = files.NewFeature("Apple Wallet", "WALLET_ENABLED", walletFiles...); err != nil {
		t.Fatal(err)
	}
	off("switched off")
}

func TestOwnPicturesComeFromInside(t *testing.T) {
	var asked []string
	photos := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Host+r.URL.RequestURI())
		if r.URL.Path == "/p/moved234" { // to a place that would answer
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("picture"))
	}))
	defer photos.Close()
	defer func(c cdn, i *http.Client) { ownCDN, imageClient = c, i }(ownCDN, imageClient)
	ownCDN = cdn{host: "photos.example", url: photos.URL + "/"}
	imageClient = newImageClient(ownCDN.trusted(), outsideHosts)
	host := strings.TrimPrefix(photos.URL, "http://")

	for address, want := range map[string]string{ // what photo-cdn is asked for
		"https://photos.example/p/abcd2345":              "/p/abcd2345",
		"https://PHOTOS.example:443/p/abcd2345-brand":    "/p/abcd2345-brand",
		"https://photos.example/some/front/p/abcd2345":   "/p/abcd2345",
		"https://photos.example/p/abcd2345?v=2#x":        "/p/abcd2345",
		"https://photos.example/p/..%2F..%2Freadyz":      "",
		"https://photos.example/p/a%3Fb":                 "/p/a%3Fb",
		"https://photos.example/p/..":                    "",
		"https://photos.example/p/%2e":                   "",
		"https://photos.example:81/p/abcd2345":           "",
		"https://photos.example/readyz":                  "",
		"https://photos.example/p/":                      "",
		"http://photos.example/p/abcd2345":               "", // cards hold https only
		"https://photos.example@127.0.0.1/p/abcd2345":    "",
		"https://photos.example.elsewhere.example/p/abc": "",
		"https://127.0.0.1/p/abcd2345":                   "",
	} {
		asked = nil
		b, err := fetchPicture(context.Background(), address)
		if want == "" {
			if err == nil || len(asked) != 0 {
				t.Errorf("%s: %q, photo-cdn was asked for %q", address, b, asked)
			}
			continue
		}
		if err != nil || string(b) != "picture" || len(asked) != 1 || asked[0] != host+want {
			t.Errorf("%s: %q %v, photo-cdn was asked for %q", address, b, err, asked)
		}
	}
	asked = nil
	if b, err := fetchPicture(context.Background(), "https://photos.example/p/moved234"); err == nil || len(asked) != 1 {
		t.Errorf("followed photo-cdn somewhere else: %q, asked for %q", b, asked)
	}
}

// Without an address of its own photo-cdn is asked at its public one, as ever.
func TestPublicAddressStays(t *testing.T) {
	u, _ := url.Parse("https://photos.example/p/abcd2345")
	c := cdn{host: "photos.example"}
	if _, ours, err := c.inside(u); ours || err != nil || c.trusted() != "photos.example" {
		t.Errorf("translated: %v %v, trusted %q", ours, err, c.trusted())
	}
	if c.url = "http://photo-cdn"; c.trusted() != "" {
		t.Error("a redirect may still lead to an internal address of the public host")
	}
}

// A photo-cdn that does not answer costs a card no more time than any server.
func TestOneTimeLimitAlsoInside(t *testing.T) {
	silent := func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	inside := httptest.NewServer(http.HandlerFunc(silent))
	defer inside.Close()
	defer func(c cdn, i *http.Client) { ownCDN, imageClient = c, i }(ownCDN, imageClient)
	outside(t, outsideHosts, silent)
	ownCDN = cdn{host: "photos.example", url: inside.URL}
	start := time.Now()
	got, whole := fetchPictures(context.Background(), "https://photos.example/p/abcd2345", "https://media.licdn.com/b")
	if took := time.Since(start); took > pictureTime+time.Second || got[0] != nil || got[1] != nil || whole {
		t.Errorf("after %v", took)
	}
}
