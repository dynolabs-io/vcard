// Package assertion holds the small signed statements that reach a service by
// way of a party it does not trust. Each kind has a key of its own, derived
// from a shared secret, so none can pass as another.
//
//   - LinkedIn: linkedin-oauth runs the OAuth code exchange, so it is the only
//     service that knows which LinkedIn account signed in. It signs what it
//     learned, the mobile app carries it, and vcard-api verifies the signature
//     before it issues a session.
//   - Photo deletion: vcard-api asks photo-cdn to remove the images of a card
//     that no longer exists; photo-cdn takes the request back to vcard-api.
//   - Wallet: every Apple Wallet pass carries a token for its web-service calls.
package assertion

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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
	return derive(secret, "dynolabs/linkedin-assertion/v1")
}

// DerivePhotoKey turns the shared session secret into a key used only for
// photo deletion requests.
func DerivePhotoKey(secret []byte) []byte {
	return derive(secret, "dynolabs/photo-delete/v1")
}

func derive(secret []byte, purpose string) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(purpose))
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
	return seal(key, c)
}

// Verify checks the signature and expiry and returns the signed identity.
func Verify(key []byte, tok string, now time.Time) (*LinkedIn, error) {
	var c LinkedIn
	if err := open(key, tok, &c); err != nil {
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

// PhotoDeleteTTL is how long one photo deletion request may be used.
const PhotoDeleteTTL = time.Minute

type photoDelete struct {
	Slug string `json:"slug"`
	Exp  int64  `json:"exp"`
}

// SignPhotoDelete returns a request to delete the images of one card.
func SignPhotoDelete(key []byte, slug string, now time.Time) (string, error) {
	if len(key) == 0 {
		return "", errors.New("assertion: empty key")
	}
	return seal(key, photoDelete{slug, now.Add(PhotoDeleteTTL).Unix()})
}

// VerifyPhotoDelete accepts a request only for the slug it was signed for.
func VerifyPhotoDelete(key []byte, tok, slug string, now time.Time) error {
	var c photoDelete
	if err := open(key, tok, &c); err != nil {
		return err
	}
	if now.Unix() >= c.Exp {
		return errors.New("assertion: expired")
	}
	if slug == "" || c.Slug != slug {
		return errors.New("assertion: signed for another card")
	}
	return nil
}

// WalletToken is the web-service token of one pass. Passes are public, so a
// token must not open more than the pass it is printed in.
func WalletToken(secret, serial string) string {
	m := hmac.New(sha256.New, derive([]byte(secret), "dynolabs/wallet-pass/v1"))
	m.Write([]byte(serial))
	return hex.EncodeToString(m.Sum(nil))
}

func seal(key []byte, claims any) (string, error) {
	b, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(b)
	return payload + "." + mac(key, payload), nil
}

func open(key []byte, tok string, claims any) error {
	if len(key) == 0 {
		return errors.New("assertion: empty key")
	}
	payload, sig, ok := strings.Cut(tok, ".")
	if !ok {
		return errors.New("assertion: malformed")
	}
	if !hmac.Equal([]byte(sig), []byte(mac(key, payload))) {
		return errors.New("assertion: bad signature")
	}
	b, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, claims)
}

func mac(key []byte, payload string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}
