// linkedin-oauth: handles the OAuth 2.0 Authorization Code flow for LinkedIn.
//
// Flow:
//   1. POST /oauth/linkedin/authorize?state=&redirect= → returns LinkedIn auth URL
//   2. App opens that URL via ASWebAuthenticationSession with the app's
//      private redirect scheme as the close-detector.
//   3. User auths → LinkedIn → /oauth/linkedin/callback?code= → we exchange
//      for a token, fetch /v2/userinfo, stash the profile keyed by state,
//      then redirect the browser to a tiny https URL that just renders
//      "you can close this".
//   4. ASWebAuthenticationSession detects the redirect scheme and closes.
//      App calls /oauth/linkedin/result?state=&code= → returns the profile
//      JSON plus a signed assertion that vcard-api accepts for sign-in.
//
// The code is minted at the callback and travels only in the redirect to the
// app. Whoever started the flow knows the state, so state alone would let
// them send someone else the LinkedIn link and collect that person's sign-in.
//
// We do NOT shove a base64-encoded profile into the redirect URL anymore —
// that triggered LinkedIn's anti-abuse "check your LinkedIn app" interstitial
// because the URL was unusually long.
//
// State store is in-process (single replica). 10-minute TTL. State is ALSO
// the result key, but we delete it after first read so a leak doesn't replay.

package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dynolabs-io/api/shared/assertion"
	"github.com/dynolabs-io/api/shared/files"
	"github.com/dynolabs-io/api/shared/health"
)

var version = "dev"

// Where LinkedIn is. Variables only for the walk (api/testing/walk), which
// builds this program with other addresses. Nothing can change them later.
var (
	linkedInWeb = "https://www.linkedin.com"
	linkedInAPI = "https://api.linkedin.com"
)

// appRedirect is the only place a finished sign-in may be sent.
const appRedirect = "dynolabs-vcard://oauth/linkedin"

type stateEntry struct {
	redirect string // app's deep-link, always appRedirect
	code     string // one-time proof that the caller received the redirect
	profile  *linkedInProfile
	expires  time.Time
}

// Anyone can start a sign-in, so what is kept for one is bounded: all of them
// together stay below 20 MB.
const (
	maxState = 128 // the app sends 32 characters
	maxOpen  = 50_000
	stateTTL = 10 * time.Minute
)

type stateStore struct {
	mu sync.Mutex
	m  map[string]*stateEntry
}

func newStateStore() *stateStore { return &stateStore{m: map[string]*stateEntry{}} }

// put opens a sign-in. It refuses when too many are open already.
func (s *stateStore) put(state, redirect string, ttl time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, known := s.m[state]; !known && len(s.m) >= maxOpen {
		return false
	}
	// Cloned: a value cut out of the request would keep all of its address,
	// up to a megabyte, in memory for as long as the entry lives.
	s.m[strings.Clone(state)] = &stateEntry{redirect: strings.Clone(redirect), expires: time.Now().Add(ttl)}
	return true
}

// clean removes what has expired, every minute until ctx ends.
func (s *stateStore) clean(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.sweep(time.Now())
		}
	}
}

func (s *stateStore) sweep(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range s.m {
		if now.After(v.expires) {
			delete(s.m, k)
		}
	}
}

func (s *stateStore) get(state string) (*stateEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[state]
	if !ok || time.Now().After(v.expires) {
		delete(s.m, state)
		return nil, false
	}
	return v, true
}

func (s *stateStore) setProfile(state, code string, p *linkedInProfile) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[state]
	if !ok {
		return false
	}
	v.profile = p
	v.code = code
	return true
}

func (s *stateStore) takeProfile(state, code string) (*linkedInProfile, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[state]
	if !ok || v.profile == nil || time.Now().After(v.expires) {
		return nil, false
	}
	if subtle.ConstantTimeCompare([]byte(code), []byte(v.code)) != 1 {
		return nil, false
	}
	delete(s.m, state)
	return v.profile, true
}

type linkedInProfile struct {
	Sub        string `json:"sub"`
	Email      string `json:"email"`
	Name       string `json:"name"`
	Picture    string `json:"picture,omitempty"`
	GivenName  string `json:"given_name,omitempty"`
	FamilyName string `json:"family_name,omitempty"`
	// Vanity is the LinkedIn URL slug ("satyanadella" from
	// linkedin.com/in/satyanadella). Best-effort: we try the `vanityName`
	// claim if LinkedIn returns it, else parse `/in/<slug>` from the
	// `profile` URL claim. Empty when LinkedIn ships neither — the
	// downstream iogrid LinkedIn-vanity enrichment then no-ops gracefully.
	Vanity string `json:"vanity,omitempty"`
	// Assertion is the signed form of this identity; see shared/assertion.
	Assertion string `json:"assertion,omitempty"`
}

// userinfoRaw mirrors every claim we care about from LinkedIn's
// /v2/userinfo response. We decode into this and then derive linkedInProfile.
type userinfoRaw struct {
	Sub        string `json:"sub"`
	Email      string `json:"email"`
	Name       string `json:"name"`
	Picture    string `json:"picture,omitempty"`
	GivenName  string `json:"given_name,omitempty"`
	FamilyName string `json:"family_name,omitempty"`
	// LinkedIn-specific extensions present on some apps' OIDC responses:
	VanityName string `json:"vanityName,omitempty"` // direct slug, when present
	Profile    string `json:"profile,omitempty"`    // public URL form, e.g. https://www.linkedin.com/in/<slug>
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	app, err := linkedInApp()
	if err != nil {
		slog.Error("linkedin-oauth does not start", "err", err)
		os.Exit(1)
	}
	callbackURL := getenv("LINKEDIN_CALLBACK_URL", "https://api.dynolabs.io/oauth/linkedin/callback")

	// The same secret vcard-api signs sessions with. Without it the profile
	// can still prefill a card, but nobody can sign in with LinkedIn.
	var assertionKey []byte
	if secret, err := files.SigningValue(); err != nil {
		slog.Error("linkedin-oauth does not start", "err", err)
		os.Exit(1)
	} else if secret == nil {
		slog.Error("VCARD_HMAC_SECRET not set — LinkedIn sign-in is disabled")
	} else {
		assertionKey = assertion.DeriveKey(secret)
	}

	store := newStateStore()
	mux := newMux(store, app, callbackURL, assertionKey,
		func(ctx context.Context, code string) (*linkedInProfile, error) {
			clientID, clientSecret := app()
			return exchangeAndFetch(ctx, clientID, clientSecret, callbackURL, code)
		})

	addr := getenv("LISTEN_ADDR", ":8080")
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go store.clean(ctx)
	go func() {
		slog.Info("linkedin-oauth listening", "addr", addr, "version", version, "stub", stub(app), "callback", callbackURL)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("listen failed", "err", err)
			os.Exit(1)
		}
	}()
	<-ctx.Done()
	slog.Info("shutting down")
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
}

// credentials are the client id and secret of our LinkedIn app, empty while
// there are none.
type credentials func() (clientID, clientSecret string)

// linkedInApp takes them from files that are read at every use, or once from
// the older variables.
func linkedInApp() (credentials, error) {
	feature, err := files.NewFeature("LinkedIn sign-in", "LINKEDIN_ENABLED", "linkedin-id", "linkedin-value")
	if err != nil {
		return nil, err
	}
	if feature == nil {
		id, secret := os.Getenv("LINKEDIN_CLIENT_ID"), os.Getenv("LINKEDIN_CLIENT_SECRET")
		return func() (string, string) { return id, secret }, nil
	}
	return func() (string, string) {
		if v := feature.Values(); v != nil {
			return v[0], v[1]
		}
		return "", ""
	}, nil
}

func stub(app credentials) bool {
	clientID, clientSecret := app()
	return clientID == "" || clientSecret == ""
}

func newMux(store *stateStore, app credentials, callbackURL string, assertionKey []byte,
	exchange func(ctx context.Context, code string) (*linkedInProfile, error)) *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", health.Handler("linkedin-oauth", version))
	mux.Handle("GET /oauth/healthz", health.Handler("linkedin-oauth", version))
	readyz := func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, `{"ready":true,"stub":%t}`, stub(app))
	}
	mux.HandleFunc("GET /readyz", readyz)
	mux.HandleFunc("GET /oauth/readyz", readyz)

	mux.HandleFunc("GET /oauth/linkedin/authorize", func(w http.ResponseWriter, r *http.Request) {
		clientID, clientSecret := app()
		if clientID == "" || clientSecret == "" {
			http.Error(w, `{"error":"stub-mode: LinkedIn OAuth app not yet configured"}`, http.StatusServiceUnavailable)
			return
		}
		state := r.URL.Query().Get("state")
		redirect := r.URL.Query().Get("redirect")
		if state == "" || redirect == "" {
			http.Error(w, `{"error":"state and redirect required"}`, http.StatusBadRequest)
			return
		}
		if len(state) > maxState {
			http.Error(w, `{"error":"state too long"}`, http.StatusBadRequest)
			return
		}
		if redirect != appRedirect {
			http.Error(w, `{"error":"redirect not allowed"}`, http.StatusBadRequest)
			return
		}
		if !store.put(state, redirect, stateTTL) {
			slog.Error("too many open sign-ins", "limit", maxOpen)
			http.Error(w, `{"error":"too many sign-ins, try again in a few minutes"}`, http.StatusServiceUnavailable)
			return
		}
		params := url.Values{}
		params.Set("response_type", "code")
		params.Set("client_id", clientID)
		params.Set("redirect_uri", callbackURL)
		params.Set("scope", "openid profile email")
		params.Set("state", state)
		authURL := linkedInWeb + "/oauth/v2/authorization?" + params.Encode()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"url": authURL})
	})

	mux.HandleFunc("GET /oauth/linkedin/callback", func(w http.ResponseWriter, r *http.Request) {
		if stub(app) {
			http.Error(w, `{"error":"stub-mode"}`, http.StatusServiceUnavailable)
			return
		}
		q := r.URL.Query()
		state := q.Get("state")
		code := q.Get("code")
		if errCode := q.Get("error"); errCode != "" {
			http.Error(w, `{"error":"linkedin: `+errCode+`"}`, http.StatusBadRequest)
			return
		}
		if state == "" || code == "" {
			http.Error(w, `{"error":"missing state or code"}`, http.StatusBadRequest)
			return
		}
		entry, ok := store.get(state)
		if !ok {
			http.Error(w, `{"error":"unknown or expired state"}`, http.StatusBadRequest)
			return
		}

		profile, err := exchange(r.Context(), code)
		if err != nil {
			slog.Error("linkedin exchange failed", "err", err)
			http.Error(w, `{"error":"linkedin exchange failed"}`, http.StatusBadGateway)
			return
		}
		var nonce [16]byte
		_, _ = rand.Read(nonce[:])
		resultCode := hex.EncodeToString(nonce[:])
		store.setProfile(state, resultCode, profile)

		// Redirect to the app's deep-link with only the state and the
		// one-time code. The app trades both for the profile via
		// /oauth/linkedin/result. URL stays short → no LinkedIn
		// "check your LinkedIn app" interstitial.
		final := entry.redirect + "?state=" + url.QueryEscape(state) + "&code=" + resultCode
		http.Redirect(w, r, final, http.StatusFound)
	})

	// App polls this once after the auth session closes. Returns the
	// profile JSON exactly once per state, then deletes the entry. Needs the
	// code from the redirect as well as the state.
	mux.HandleFunc("GET /oauth/linkedin/result", func(w http.ResponseWriter, r *http.Request) {
		state := r.URL.Query().Get("state")
		if state == "" {
			http.Error(w, `{"error":"state required"}`, http.StatusBadRequest)
			return
		}
		profile, ok := store.takeProfile(state, r.URL.Query().Get("code"))
		if !ok {
			http.Error(w, `{"error":"not ready or already claimed"}`, http.StatusNotFound)
			return
		}
		if len(assertionKey) > 0 {
			tok, err := assertion.Sign(assertionKey, assertion.LinkedIn{
				Sub: profile.Sub, Name: profile.Name, Email: profile.Email,
				Picture: profile.Picture, Vanity: profile.Vanity,
			}, time.Now())
			if err != nil {
				slog.Error("sign assertion failed", "err", err)
			}
			profile.Assertion = tok
		}
		// Field-presence logging just before emission to client.
		slog.Info("linkedin result emitted to client",
			"hasSub", profile.Sub != "",
			"hasName", profile.Name != "",
			"hasEmail", profile.Email != "",
			"hasPicture", profile.Picture != "",
			"hasVanity", profile.Vanity != "",
		)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(profile)
	})

	return mux
}

func exchangeAndFetch(ctx context.Context, clientID, clientSecret, callbackURL, code string) (*linkedInProfile, error) {
	tokCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", callbackURL)
	form.Set("client_id", clientID)
	form.Set("client_secret", clientSecret)

	req, _ := http.NewRequestWithContext(tokCtx, "POST", linkedInWeb+"/oauth/v2/accessToken", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("token request: %w", err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("token %d: %s", res.StatusCode, string(body))
	}
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &tok); err != nil {
		return nil, fmt.Errorf("token decode: %w", err)
	}
	if tok.AccessToken == "" {
		return nil, fmt.Errorf("empty access_token")
	}

	pCtx, pcancel := context.WithTimeout(ctx, 8*time.Second)
	defer pcancel()
	preq, _ := http.NewRequestWithContext(pCtx, "GET", linkedInAPI+"/v2/userinfo", nil)
	preq.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	pres, err := http.DefaultClient.Do(preq)
	if err != nil {
		return nil, fmt.Errorf("userinfo request: %w", err)
	}
	defer pres.Body.Close()
	pbody, _ := io.ReadAll(pres.Body)
	if pres.StatusCode != 200 {
		return nil, fmt.Errorf("userinfo %d: %s", pres.StatusCode, string(pbody))
	}
	var ui userinfoRaw
	if err := json.Unmarshal(pbody, &ui); err != nil {
		return nil, fmt.Errorf("userinfo decode: %w", err)
	}
	p := linkedInProfile{
		Sub:        ui.Sub,
		Email:      ui.Email,
		Name:       ui.Name,
		Picture:    ui.Picture,
		GivenName:  ui.GivenName,
		FamilyName: ui.FamilyName,
		Vanity:     deriveVanity(ui.VanityName, ui.Profile),
	}
	// Field-presence logging (no PII) so we can diagnose missing-email
	// reports. Also captures the raw key list LinkedIn returned in case
	// the field name has drifted.
	var raw map[string]json.RawMessage
	_ = json.Unmarshal(pbody, &raw)
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	slog.Info("linkedin userinfo decoded",
		"hasSub", p.Sub != "",
		"hasName", p.Name != "",
		"hasEmail", p.Email != "",
		"hasPicture", p.Picture != "",
		"hasVanity", p.Vanity != "",
		"vanitySource", vanitySource(ui.VanityName, ui.Profile),
		"rawKeys", keys,
	)
	return &p, nil
}

// deriveVanity tries the direct `vanityName` claim first, then parses
// `/in/<slug>` out of the `profile` URL claim. Returns "" when neither
// is usable — downstream iogrid enrichment then no-ops by design.
func deriveVanity(vanityName, profileURL string) string {
	if v := strings.TrimSpace(vanityName); v != "" {
		return v
	}
	u := strings.TrimSpace(profileURL)
	if u == "" {
		return ""
	}
	// We accept either fully-qualified URLs or paths. Strip scheme/host.
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	}
	if i := strings.Index(u, "/"); i >= 0 {
		u = u[i:]
	}
	const marker = "/in/"
	i := strings.Index(u, marker)
	if i < 0 {
		return ""
	}
	rest := u[i+len(marker):]
	// Slug ends at the first '/', '?', '#', or end-of-string.
	end := len(rest)
	for j, c := range rest {
		if c == '/' || c == '?' || c == '#' {
			end = j
			break
		}
	}
	return strings.TrimSpace(rest[:end])
}

// vanitySource is a log-only tag so we can tell whether the slug came
// from a direct claim or from URL parsing without re-shipping the
// underlying values.
func vanitySource(vanityName, profileURL string) string {
	if strings.TrimSpace(vanityName) != "" {
		return "vanityName"
	}
	if strings.TrimSpace(profileURL) != "" {
		return "profileURL"
	}
	return "none"
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
