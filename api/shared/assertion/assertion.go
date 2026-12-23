// Package assertion carries a LinkedIn identity from linkedin-oauth to
// vcard-api by way of the mobile app.
//
// linkedin-oauth runs the OAuth code exchange, so it is the only service
// that knows which LinkedIn account signed in. The app in the middle is not
// trusted: linkedin-oauth signs what it learned and vcard-api verifies that
// signature before it issues a session.
package assertion

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// TTL is how long the app has to trade an assertion for a session.
const TTL = 5 * time.Minute

type LinkedIn struct {
	Sub     string `json:"sub"`
	Name    string `json:"name,omitempty"`
	Email   string `json:"email,omitempty"`
	Picture string `json:"picture,omitempty"`
	Vanity  string `json:"vanity,omitempty"`
	Exp     int64  `json:"exp"`
}

// DeriveKey turns the shared session secret into a key used only for
// LinkedIn assertions, so neither token type can pass as the other.
func DeriveKey(secret []byte) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("dynolabs/linkedin-assertion/v1"))
	return m.Sum(nil)
}

// Sign returns "<payload>.<mac>", both base64url. Exp is set from now.
func Sign(key []byte, c LinkedIn, now time.Time) (string, error) {
	if len(key) == 0 {
		return "", errors.New("assertion: empty key")
	}
	if c.Sub == "" {
		return "", errors.New("assertion: empty sub")
	}
	c.Exp = now.Add(TTL).Unix()
	b, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(b)
	return payload + "." + mac(key, payload), nil
}

// Verify checks the signature and expiry and returns the signed identity.
func Verify(key []byte, tok string, now time.Time) (*LinkedIn, error) {
	if len(key) == 0 {
		return nil, errors.New("assertion: empty key")
	}
	payload, sig, ok := strings.Cut(tok, ".")
	if !ok {
		return nil, errors.New("assertion: malformed")
	}
	if !hmac.Equal([]byte(sig), []byte(mac(key, payload))) {
		return nil, errors.New("assertion: bad signature")
	}
	b, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return nil, err
	}
	var c LinkedIn
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	if now.Unix() >= c.Exp {
		return nil, errors.New("assertion: expired")
	}
	if c.Sub == "" {
		return nil, errors.New("assertion: empty sub")
	}
	return &c, nil
}

func mac(key []byte, payload string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}
