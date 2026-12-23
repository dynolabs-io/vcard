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
