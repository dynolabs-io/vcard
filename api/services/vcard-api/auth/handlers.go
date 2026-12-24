// HTTP handlers for the auth flow:
//
//	POST /v1/auth/apple   — exchange Apple identityToken for our session
//	POST /v1/auth/linkedin — exchange a signed LinkedIn assertion for our session
//	GET  /v1/users/me     — authenticated; returns the user record
//	DELETE /v1/users/me   — authenticated; deletes the account and its data
//	POST /v1/cards/claim  — attach local device's cards to the signed-in
//	                        user and resolve any slug conflicts
package auth

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/dynolabs-io/api/services/vcard-api/cards"
	"github.com/dynolabs-io/api/services/vcard-api/users"
	"github.com/dynolabs-io/api/shared/assertion"
)

type Handlers struct {
	V     *Verifier
	Users *users.Repo
	Cards *cards.Repo
	// LinkedInKey verifies assertions signed by linkedin-oauth.
	LinkedInKey []byte
}

func (h *Handlers) Mount(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/auth/apple", h.appleSignIn)
	mux.HandleFunc("POST /v1/auth/linkedin", h.linkedInSignIn)
	mux.HandleFunc("GET /v1/users/me", h.me)
	mux.HandleFunc("DELETE /v1/users/me", h.deleteMe)
	mux.HandleFunc("POST /v1/cards/claim", h.claim)
}

// LinkedIn flow:
//
//	mobile → ASWebAuthSession → linkedin-oauth service → fetches LinkedIn
//	  /v2/userinfo and stashes profile keyed by state.
//	mobile receives the profile plus a signed assertion via
//	/oauth/linkedin/result, then posts the assertion to /v1/auth/linkedin
//	to be issued a session token (same kind we issue for Apple).
//
// Only the assertion counts. Identity fields sent beside it are ignored:
// the app is not in a position to vouch for who signed in to LinkedIn.
type linkedInSignInReq struct {
	Assertion string `json:"assertion"`
}

func (h *Handlers) linkedInSignIn(w http.ResponseWriter, r *http.Request) {
	var req linkedInSignInReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	id, err := assertion.Verify(h.LinkedInKey, req.Assertion, time.Now())
	if err != nil {
		slog.Warn("linkedin sign-in verify failed", "err", err, "ua", r.UserAgent())
		writeErr(w, http.StatusUnauthorized, "invalid LinkedIn assertion")
		return
	}
	u, err := h.Users.UpsertLinkedIn(r.Context(), id.Sub, id.Name, id.Email, id.Picture, id.Vanity)
	if err != nil {
		internalErr(w, "auth request", err)
		return
	}
	tok, err := h.V.IssueSession(u.ID)
	if err != nil {
		internalErr(w, "auth request", err)
		return
	}
	slog.Info("linkedin sign-in ok", "user_id", u.ID, "hasVanity", id.Vanity != "")
	writeJSON(w, http.StatusOK, appleSignInResp{Token: tok, User: u})
}

type appleSignInReq struct {
	IdentityToken string `json:"identityToken"`
	// Apple ships full name ONLY on the very first sign-in for a user
	// (after that the token has email at most). Mobile passes it through.
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
}

type appleSignInResp struct {
	Token string      `json:"token"`
	User  *users.User `json:"user"`
}

func (h *Handlers) appleSignIn(w http.ResponseWriter, r *http.Request) {
	var req appleSignInReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if req.IdentityToken == "" {
		writeErr(w, http.StatusBadRequest, "identityToken required")
		return
	}
	claims, err := h.V.VerifyAppleIdentityToken(r.Context(), req.IdentityToken)
	if err != nil {
		slog.Warn("apple sign-in verify failed", "err", err, "ua", r.UserAgent())
		writeErr(w, http.StatusUnauthorized, "invalid Apple identity token")
		return
	}
	// Apple vouches for the address in its token. The app's word counts only
	// when there is none, which is normal after the first sign-in.
	email := claims.Email
	if email == "" {
		email = req.Email
	}
	u, err := h.Users.Upsert(r.Context(), claims.Sub, req.Name, email)
	if err != nil {
		internalErr(w, "auth request", err)
		return
	}
	tok, err := h.V.IssueSession(u.ID)
	if err != nil {
		internalErr(w, "auth request", err)
		return
	}
	slog.Info("apple sign-in ok", "user_id", u.ID, "sub", claims.Sub)
	writeJSON(w, http.StatusOK, appleSignInResp{Token: tok, User: u})
}

func (h *Handlers) me(w http.ResponseWriter, r *http.Request) {
	uid := UserID(r)
	if uid == "" {
		writeErr(w, http.StatusUnauthorized, "auth required")
		return
	}
	u, err := h.Users.GetByID(r.Context(), uid)
	if err != nil {
		if errors.Is(err, users.ErrNotFound) {
			writeErr(w, http.StatusUnauthorized, "user not found")
			return
		}
		internalErr(w, "auth request", err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

// deleteMe erases the account: the user, their cards, and the leads and reach
// numbers collected for those cards. The images follow, see cards.PhotoCleaner.
func (h *Handlers) deleteMe(w http.ResponseWriter, r *http.Request) {
	uid := UserID(r)
	if uid == "" {
		writeErr(w, http.StatusUnauthorized, "auth required")
		return
	}
	if err := h.Users.Delete(r.Context(), uid); err != nil && !errors.Is(err, users.ErrNotFound) {
		internalErr(w, "account delete", err)
		return
	}
	slog.Info("account deleted", "user_id", uid)
	w.WriteHeader(http.StatusNoContent)
}

type claimReq struct {
	// device_id we want to migrate from (every card on that device that
	// isn't yet owned by anyone gets user_id set).
	DeviceID string `json:"deviceId"`
	// Per-conflict resolution. Only needed when the same slug already
	// exists on the user's account AND the device has a local copy with
	// different content. winner ∈ "local" | "remote" | "both".
	Conflicts []conflict `json:"conflicts,omitempty"`
}

type conflict struct {
	Slug   string     `json:"slug"`
	Winner string     `json:"winner"`
	Local  *localCard `json:"local,omitempty"`
}

// localCard is the app's own copy of a card. The app keeps timestamps as
// numbers; the server sets its own, so whatever stands there is skipped.
type localCard struct {
	cards.Card
	CreatedAt json.RawMessage `json:"createdAt"`
	UpdatedAt json.RawMessage `json:"updatedAt"`
}

type claimResp struct {
	Claimed   []string      `json:"claimed"`   // card IDs that just got user_id attached
	Resolved  []*cards.Card `json:"resolved"`  // cards after conflict resolution
	UserCards []cards.Card  `json:"userCards"` // ALL cards now owned by the user
}

func (h *Handlers) claim(w http.ResponseWriter, r *http.Request) {
	uid := UserID(r)
	if uid == "" {
		writeErr(w, http.StatusUnauthorized, "auth required")
		return
	}
	var req claimReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if err := cards.CheckDeviceID(req.DeviceID); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	for _, c := range req.Conflicts {
		if c.Local != nil && c.Winner != "remote" {
			if err := c.Local.Check(); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
		}
	}

	var claimed []string
	if req.DeviceID != "" {
		ids, err := h.Cards.AttachToUser(r.Context(), req.DeviceID, uid)
		if errors.Is(err, cards.ErrNoAccount) {
			writeErr(w, http.StatusUnauthorized, err.Error())
			return
		}
		if err != nil {
			internalErr(w, "auth request", err)
			return
		}
		claimed = ids
	}

	// "both" makes a new card every time it is asked. It comes after everything that
	// may have to be tried again, see ErrBusy below.
	rank := func(c conflict) int {
		if c.Winner == "both" {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(req.Conflicts, func(a, b conflict) int { return rank(a) - rank(b) })
	var resolved []*cards.Card
	for _, c := range req.Conflicts {
		if c.Slug == "" || c.Winner == "" {
			continue
		}
		var local *cards.Card
		if c.Local != nil {
			local = &c.Local.Card
		}
		out, err := h.Cards.ResolveConflict(r.Context(), uid, c.Slug, c.Winner, local)
		if errors.Is(err, cards.ErrNoAccount) {
			writeErr(w, http.StatusUnauthorized, err.Error())
			return
		}
		if errors.Is(err, cards.ErrBusy) {
			writeErr(w, http.StatusServiceUnavailable, err.Error())
			return
		}
		if err != nil {
			slog.Warn("claim conflict resolution failed",
				"slug", c.Slug, "winner", c.Winner, "err", err)
			continue
		}
		resolved = append(resolved, out)
	}

	all, err := h.Cards.ListByUser(r.Context(), uid)
	if err != nil {
		internalErr(w, "auth request", err)
		return
	}
	if all == nil {
		all = []cards.Card{}
	}
	if claimed == nil {
		claimed = []string{}
	}
	if resolved == nil {
		resolved = []*cards.Card{}
	}
	writeJSON(w, http.StatusOK, claimResp{
		Claimed:   claimed,
		Resolved:  resolved,
		UserCards: all,
	})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func internalErr(w http.ResponseWriter, what string, err error) {
	slog.Error(what+" failed", "err", err)
	writeErr(w, http.StatusInternalServerError, "internal error")
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

type accountKey struct{}

// Sessions resolves the session of every request before a handler sees it.
// A session token stays valid for up to a year, so the signature alone is not
// enough: the account behind it may be gone, and then the session is worth
// nothing. A database that cannot answer is an error of ours, not a sign-out.
func (v *Verifier) Sessions(accounts *users.Repo, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			if c, err := v.VerifySession(tok); err == nil {
				_, err := accounts.GetByID(r.Context(), c.UserID)
				if err != nil && !errors.Is(err, users.ErrNotFound) {
					internalErr(w, "session check", err)
					return
				}
				if err == nil {
					r = r.WithContext(context.WithValue(r.Context(), accountKey{}, c.UserID))
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// UserID returns the signed-in user, or "" when there is no session, it is
// invalid, or its account no longer exists. Works behind Sessions only.
func UserID(r *http.Request) string {
	uid, _ := r.Context().Value(accountKey{}).(string)
	return uid
}
