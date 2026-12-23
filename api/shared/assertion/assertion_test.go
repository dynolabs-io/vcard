package assertion

import (
	"testing"
	"time"
)

func TestSignVerify(t *testing.T) {
	key := DeriveKey([]byte("0123456789abcdef0123456789abcdef"))
	now := time.Unix(1_800_000_000, 0)
	tok, err := Sign(key, LinkedIn{Sub: "abc", Name: "Ada"}, now)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Verify(key, tok, now.Add(time.Minute))
	if err != nil || got.Sub != "abc" || got.Name != "Ada" {
		t.Fatalf("Verify = %+v, %v", got, err)
	}

	forged, _ := Sign(DeriveKey([]byte("another secret")), LinkedIn{Sub: "abc"}, now)
	for name, c := range map[string]struct {
		tok string
		at  time.Time
	}{
		"expired":     {tok, now.Add(TTL)},
		"wrong key":   {forged, now},
		"tampered":    {"x" + tok, now},
		"no mac":      {"eyJzdWIiOiJhYmMifQ", now},
		"empty":       {"", now},
		"session jwt": {"a.b.c", now},
	} {
		if _, err := Verify(key, c.tok, c.at); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := Verify(nil, tok, now); err == nil {
		t.Error("empty key: accepted")
	}
	if _, err := Sign(key, LinkedIn{}, now); err == nil {
		t.Error("empty sub: signed")
	}
}

func TestPhotoDelete(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	key := DerivePhotoKey(secret)
	now := time.Unix(1_800_000_000, 0)
	tok, err := SignPhotoDelete(key, "abcd2345", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyPhotoDelete(key, tok, "abcd2345", now.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	linkedIn, _ := Sign(DeriveKey(secret), LinkedIn{Sub: "abcd2345"}, now)
	sameKey, _ := Sign(key, LinkedIn{Sub: "abcd2345"}, now)
	noSlug, _ := SignPhotoDelete(key, "", now)
	for name, c := range map[string]struct {
		key       []byte
		tok, slug string
		at        time.Time
	}{
		"another card":       {key, tok, "wxyz2345", now},
		"expired":            {key, tok, "abcd2345", now.Add(PhotoDeleteTTL)},
		"linkedin key":       {DeriveKey(secret), tok, "abcd2345", now},
		"bare secret":        {secret, tok, "abcd2345", now},
		"linkedin assertion": {key, linkedIn, "abcd2345", now},
		"other claims":       {key, sameKey, "abcd2345", now},
		"no slug":            {key, noSlug, "", now},
		"no key":             {nil, tok, "abcd2345", now},
		"empty":              {key, "", "abcd2345", now},
	} {
		if err := VerifyPhotoDelete(c.key, c.tok, c.slug, c.at); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := SignPhotoDelete(nil, "abcd2345", now); err == nil {
		t.Error("empty key: signed")
	}
	if _, err := Verify(DeriveKey(secret), tok, now); err == nil {
		t.Error("a photo request passed as a LinkedIn identity")
	}
}

func TestWalletToken(t *testing.T) {
	a, b := WalletToken("secret", "abcd2345-online"), WalletToken("secret", "abcd2345-offline")
	if a == b || a == WalletToken("other", "abcd2345-online") || len(a) != 64 {
		t.Errorf("tokens %q %q", a, b)
	}
	if a != WalletToken("secret", "abcd2345-online") {
		t.Error("not stable")
	}
}
