package main

import (
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func newRSAKey(t *testing.T, bits int) *rsa.PrivateKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// jwk is a key the way Apple publishes it.
func jwk(kid string, k *rsa.PublicKey) string {
	return fmt.Sprintf(`{"kty":"RSA","kid":%q,"use":"sig","alg":"RS256","n":%q,"e":%q}`,
		kid, b64(k.N.Bytes()), b64(big.NewInt(int64(k.E)).Bytes()))
}

func rs256(t *testing.T, k *rsa.PrivateKey) func(string) []byte {
	return func(in string) []byte {
		h := sha256.Sum256([]byte(in))
		sig, err := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, h[:])
		if err != nil {
			t.Fatal(err)
		}
		return sig
	}
}

// Tokens and keys in the form Apple uses: RSA keys only, signed with RS256.
func TestSignInWithApple(t *testing.T) {
	e := setup(t)
	apple, stranger, weak := newRSAKey(t, 2048), newRSAKey(t, 2048), newRSAKey(t, 1024)
	keys := `{"keys":[` + strings.Join([]string{
		jwk("other", &newRSAKey(t, 2048).PublicKey), jwk("apple", &apple.PublicKey), jwk("weak", &weak.PublicKey),
		`{"kty":"EC","kid":"ec","crv":"P-256","alg":"ES256","x":"AA","y":"AA"}`,
	}, ",") + `]}`
	var fetched string
	e.v.HTTPClient = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		fetched = r.URL.String()
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(keys))}, nil
	})}

	now := time.Now().Unix()
	sub := fmt.Sprint(t.Name(), time.Now().UnixNano())
	good := map[string]any{
		"iss": "https://appleid.apple.com", "aud": "io.dynolabs.vcard", "sub": sub,
		"email": "real@example.com", "email_verified": true, "iat": now, "exp": now + 600,
	}
	token := func(header string, claims map[string]any, sign func(string) []byte) string {
		b, err := json.Marshal(claims)
		if err != nil {
			t.Fatal(err)
		}
		in := b64([]byte(header)) + "." + b64(b)
		return in + "." + b64(sign(in))
	}
	with := func(k string, v any) map[string]any {
		c := maps.Clone(good)
		if v == nil {
			delete(c, k)
		} else {
			c[k] = v
		}
		return c
	}
	signIn := func(tok, more string) (int, []byte) {
		return e.do(who{}, "POST", "/v1/auth/apple", `{"identityToken":"`+tok+`"`+more+`}`)
	}
	const header = `{"kid":"apple","alg":"RS256"}`
	valid := token(header, good, rs256(t, apple))

	spki, err := x509.MarshalPKIXPublicKey(&apple.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	// Signs with the public key as if it were a shared secret.
	hs256 := func(secret []byte) func(string) []byte {
		return func(in string) []byte { m := hmac.New(sha256.New, secret); m.Write([]byte(in)); return m.Sum(nil) }
	}
	none := func(string) []byte { return nil }
	parts := strings.Split(valid, ".")
	other, _, _ := strings.Cut(strings.TrimPrefix(token(header, with("sub", "victim"), none), parts[0]+"."), ".")
	for name, tok := range map[string]string{
		"signed by a stranger":    token(header, good, rs256(t, stranger)),
		"signed by another key":   token(`{"kid":"other","alg":"RS256"}`, good, rs256(t, apple)),
		"unknown key id":          token(`{"kid":"nobody","alg":"RS256"}`, good, rs256(t, apple)),
		"no key id":               token(`{"alg":"RS256"}`, good, rs256(t, apple)),
		"weak key":                token(`{"kid":"weak","alg":"RS256"}`, good, rs256(t, weak)),
		"wrong audience":          token(header, with("aud", "com.example.other"), rs256(t, apple)),
		"wrong issuer":            token(header, with("iss", "https://evil.example"), rs256(t, apple)),
		"expired":                 token(header, with("exp", now-1), rs256(t, apple)),
		"no expiry":               token(header, with("exp", nil), rs256(t, apple)),
		"no subject":              token(header, with("sub", nil), rs256(t, apple)),
		"alg none":                token(`{"kid":"apple","alg":"none"}`, good, none),
		"alg none, signed":        token(`{"kid":"apple","alg":"none"}`, good, rs256(t, apple)),
		"alg HS256, PEM key":      token(`{"kid":"apple","alg":"HS256"}`, good, hs256(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: spki}))),
		"alg HS256, modulus":      token(`{"kid":"apple","alg":"HS256"}`, good, hs256(apple.N.Bytes())),
		"alg ES256":               token(`{"kid":"ec","alg":"ES256"}`, good, func(string) []byte { return make([]byte, 64) }),
		"alg RS384":               token(`{"kid":"apple","alg":"RS384"}`, good, rs256(t, apple)),
		"no alg":                  token(`{"kid":"apple"}`, good, rs256(t, apple)),
		"payload swapped":         parts[0] + "." + other + "." + parts[2],
		"signature missing":       parts[0] + "." + parts[1] + ".",
		"signature part cut off":  parts[0] + "." + parts[1],
		"our own session, signed": e.signIn("u").token,
	} {
		if code, b := signIn(tok, ``); code != 401 {
			t.Errorf("%s: %d %s", name, code, b)
		}
	}
	if n := e.count(`SELECT count(*) FROM users WHERE apple_sub = $1`, sub); n != 0 {
		t.Fatalf("a refused token created %d users", n)
	}

	code, b := signIn(valid, `,"name":"Ada","email":"someone.else@example.com"`)
	if code != 200 {
		t.Fatalf("Apple's own form refused: %d %s", code, b)
	}
	if fetched != "https://appleid.apple.com/auth/keys" {
		t.Errorf("keys fetched from %q", fetched)
	}
	if !strings.Contains(string(b), "real@example.com") || strings.Contains(string(b), "someone.else") {
		t.Errorf("the e-mail must be the one Apple vouches for: %s", b)
	}
	var out struct{ Token string }
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	e.want(200, who{token: out.Token}, "GET", "/v1/users/me", ``)

	// Apple leaves the e-mail out after the first sign-in; the app may know it.
	c := with("email", nil)
	c["sub"] = sub + "/2"
	if code, b := signIn(token(header, c, rs256(t, apple)), `,"email":"kept@example.com"`); code != 200 || !strings.Contains(string(b), "kept@example.com") {
		t.Errorf("e-mail from the app: %d %s", code, b)
	}
}
