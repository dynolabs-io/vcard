package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// fakeApple publishes one key under each id and counts how often it is asked.
type fakeApple struct {
	mu      sync.Mutex
	modulus string
	ids     []string
	down    bool
	fetches int
}

func (a *fakeApple) RoundTrip(r *http.Request) (*http.Response, error) {
	runtime.Gosched()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.fetches++
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	if a.down {
		return nil, errors.New("connection refused")
	}
	var keys []string
	for _, id := range a.ids {
		keys = append(keys, fmt.Sprintf(`{"kty":"RSA","kid":%q,"n":%q,"e":"AQAB"}`, id, a.modulus))
	}
	body := `{"keys":[` + strings.Join(keys, ",") + `]}`
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (a *fakeApple) set(down bool, ids ...string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.down, a.ids = down, ids
}

func (a *fakeApple) asked() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.fetches
}

// Anyone can send a token with a made-up key id. That must not turn into
// requests to Apple, and must not keep out a key Apple has just introduced.
func TestUnknownAppleKeys(t *testing.T) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	modulus := base64.RawURLEncoding.EncodeToString(k.N.Bytes())
	start := func(ids ...string) (*Verifier, *fakeApple) {
		apple := &fakeApple{modulus: modulus, ids: ids}
		v := New("app", nil)
		v.HTTPClient = &http.Client{Transport: apple, Timeout: 5 * time.Second}
		return v, apple
	}
	ctx := context.Background()
	known := func(t *testing.T, v *Verifier, kid string) {
		t.Helper()
		if _, err := v.appleKey(ctx, kid); err != nil {
			t.Errorf("%s: %v", kid, err)
		}
	}
	unknown := func(t *testing.T, v *Verifier, kid string) {
		t.Helper()
		if _, err := v.appleKey(ctx, kid); err == nil {
			t.Errorf("%s: accepted", kid)
		}
	}

	t.Run("one fetch a minute", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			v, apple := start("old")
			var wg sync.WaitGroup
			for i := range 20 { // the first requests after a start, all at once
				wg.Go(func() { known(t, v, "old") })
				wg.Go(func() { unknown(t, v, fmt.Sprint("made-up", i)) })
			}
			wg.Wait()
			if n := apple.asked(); n != 1 {
				t.Errorf("%d fetches for the first requests", n)
			}
			for minute := range 5 {
				for i := range 60 {
					unknown(t, v, fmt.Sprint("made-up", minute, i))
					known(t, v, "old")
					time.Sleep(time.Second)
				}
			}
			if n := apple.asked(); n > 6 {
				t.Errorf("%d fetches in five minutes", n)
			}
		})
	})

	t.Run("a new key waits a minute at most", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			v, apple := start("old")
			unknown(t, v, "made-up")
			apple.set(false, "old", "new")
			published := time.Now()
			for {
				if _, err := v.appleKey(ctx, "new"); err == nil {
					break
				}
				if time.Since(published) > 61*time.Second {
					t.Fatal("the new key is still refused")
				}
				unknown(t, v, "made-up") // somebody else keeps trying
				time.Sleep(time.Second)
			}
		})
	})

	t.Run("hanging up does not use up the minute", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			v, _ := start("old")
			gone, hangUp := context.WithCancel(ctx)
			hangUp()
			_, _ = v.appleKey(gone, "made-up")
			known(t, v, "old")
		})
	})

	t.Run("while Apple does not answer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			v, apple := start("old")
			apple.set(true)
			for i := range 30 {
				unknown(t, v, fmt.Sprint("made-up", i))
			}
			if n := apple.asked(); n != 1 {
				t.Errorf("%d fetches", n)
			}
			apple.set(false, "old")
			time.Sleep(time.Minute)
			known(t, v, "old")

			// A known key is not held back: a list that is a day old is
			// fetched again with the next sign-in, however often that fails.
			time.Sleep(25 * time.Hour)
			apple.set(true)
			unknown(t, v, "old")
			apple.set(false, "old")
			known(t, v, "old")
		})
	})
}
