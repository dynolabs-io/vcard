package cards

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dynolabs-io/api/services/vcard-api/offensive"
	"github.com/dynolabs-io/api/shared/assertion"
	"github.com/dynolabs-io/api/shared/limit"
)

// maxCardBody is far above any real card. Anyone may create one, so it also
// bounds what a stranger can store with a single request.
const maxCardBody = 64 << 10

type Handlers struct {
	Repo *Repo
	// AuthVerify returns the authenticated user_id from the Authorization
	// header (or "" if missing/invalid). Set by main from the auth
	// Verifier. Optional — if nil, all calls are treated as anonymous
	// device-bound (legacy behavior).
	AuthVerify func(r *http.Request) string
	// PhotoKey verifies the requests PhotoCleaner signs.
	PhotoKey []byte
}

func (h *Handlers) userID(r *http.Request) string {
	if h.AuthVerify == nil {
		return ""
	}
	return h.AuthVerify(r)
}

func (h *Handlers) Mount(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/cards", h.create)
	mux.HandleFunc("GET /v1/cards", checkDevice(h.list))
	mux.HandleFunc("GET /v1/cards/{id}", checkDevice(h.get))
	mux.HandleFunc("PATCH /v1/cards/{id}", checkDevice(h.update))
	mux.HandleFunc("DELETE /v1/cards/{id}", checkDevice(h.delete))
	// Public — recipients hitting the web-profile use this via web-profile's
	// in-cluster fetch. Also useful for the direct integration tests.
	mux.HandleFunc("GET /v1/c/{slug}", h.publicBySlug)
	// Ownership check for photo-cdn: 204 if the caller may change this card.
	mux.HandleFunc("GET /v1/c/{slug}/access", checkDevice(h.access))
	// The same before an upload. The slug is the name the image is stored under:
	// "<slug>" for the photo, "<slug>-brand" for the logo.
	mux.HandleFunc("POST /v1/c/{slug}/access", checkDevice(h.access))
	// Mobile crash log sink — writes to slog so we can read in `kubectl logs`.
	mux.HandleFunc("POST /v1/crash", h.crash)
	// Anonymous reach analytics — web-profile + pass-signer fire-and-forget
	// POST here when a recipient hits a public surface. Inserts a row in
	// scan_events. See TBD-V05 (#9). NO PII: callers send the low-cardinality
	// bucket (city/country/uaFamily) NOT the raw IP / User-Agent.
	mux.HandleFunc("POST /v1/internal/scan-events", h.recordScanEvent)
	// Inbox reach analytics — card-owner-only aggregation over scan_events.
	// See TBD-V08 (#15). Returns totals + per-day + UA-family breakdown.
	mux.HandleFunc("GET /v1/inbox/reach", h.inboxReach)
}

// inboxReach aggregates scan_events for the authed user's own card.
// Returns 401 if unauthenticated, 400 if slug missing, 403 if the slug
// belongs to a different user, 200 + ReachStats JSON otherwise.
//
// Owner-scope is the privacy boundary — without it, any signed-in user
// could enumerate reach numbers for arbitrary public slugs.
func (h *Handlers) inboxReach(w http.ResponseWriter, r *http.Request) {
	uid := h.userID(r)
	if uid == "" {
		writeErr(w, http.StatusUnauthorized, "auth required")
		return
	}
	slug := strings.TrimSpace(r.URL.Query().Get("slug"))
	if slug == "" {
		writeErr(w, http.StatusBadRequest, "slug required")
		return
	}
	// Optional ?days= window (default 30, clamped 1..90 in repo)
	days := 0
	if d := r.URL.Query().Get("days"); d != "" {
		days, _ = strconv.Atoi(d)
	}
	// Owner-scope: look up the card and confirm ownership.
	card, err := h.Repo.GetBySlug(r.Context(), slug)
	if err != nil {
		respondErr(w, err)
		return
	}
	if card.UserID == "" || card.UserID != uid {
		writeErr(w, http.StatusForbidden, "card not owned by caller")
		return
	}
	stats, err := h.Repo.ReachStatsBySlug(r.Context(), slug, days)
	if err != nil {
		respondErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"slug":     slug,
		"totals":   stats.Totals,
		"byDay":    stats.ByDay,
		"uaFamily": stats.UAFamily,
	})
}

// scanEventReq is the body of POST /v1/internal/scan-events. All bucketed
// fields are optional; only targetSlug + kind are required.
type scanEventReq struct {
	TargetSlug string `json:"targetSlug"`
	Kind       string `json:"kind"`
	City       string `json:"city,omitempty"`
	Country    string `json:"country,omitempty"`
	UAFamily   string `json:"uaFamily,omitempty"`
}

// validKind enumerates the canonical kinds. Migration comment in this
// package lists "vcf"/"profile"/"pkpass" — keep aligned.
var validKind = map[string]bool{"profile": true, "vcf": true, "pkpass": true}

func (h *Handlers) recordScanEvent(w http.ResponseWriter, r *http.Request) {
	// In-cluster callers only. The ingress adds X-Forwarded-For to every
	// request from outside; without this anyone could inflate the numbers.
	if r.Header.Get("X-Forwarded-For") != "" {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	var req scanEventReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if req.TargetSlug == "" || !validKind[req.Kind] {
		writeErr(w, http.StatusBadRequest, "targetSlug + kind ∈ {profile,vcf,pkpass} required")
		return
	}
	// Fire-and-forget at the caller; this handler does the work synchronously
	// but always returns 204. Failure is logged, never surfaced — analytics
	// can't bite the public-profile experience.
	if err := h.Repo.RecordScanEvent(r.Context(), req.TargetSlug, req.Kind, req.City, req.Country, req.UAFamily); err != nil {
		slog.Warn("scan_events insert failed", "slug", req.TargetSlug, "kind", req.Kind, "err", err)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handlers) crash(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 64*1024))
	slog.Error("mobile-crash", "body", string(body), "ua", r.UserAgent())
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handlers) create(w http.ResponseWriter, r *http.Request) {
	uid := h.userID(r)
	if h.badSession(r) {
		// The caller believes to be signed in. A card tied to the device
		// instead of the account is not what they asked for.
		writeErr(w, http.StatusUnauthorized, "session is not valid")
		return
	}
	var c Card
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCardBody)).Decode(&c); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if c.Name == "" {
		writeErr(w, http.StatusBadRequest, "name required")
		return
	}
	if uid == "" && c.DeviceID == "" {
		// Nobody could ever edit or delete such a card.
		writeErr(w, http.StatusBadRequest, "deviceId required")
		return
	}
	if err := c.Check(); err != nil {
		respondErr(w, err)
		return
	}
	// Server-managed fields. A signed-in caller's card belongs to the user
	// and syncs across their devices; an anonymous one stays device-bound.
	c.ID, c.UserID = "", uid
	if err := h.Repo.Create(r.Context(), &c); err != nil {
		respondErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

func (h *Handlers) list(w http.ResponseWriter, r *http.Request) {
	// Signed-in path: union of the user's cards + any device cards on
	// THIS device that don't yet have a user_id (lets us show
	// not-yet-claimed local cards alongside synced ones until the
	// caller hits the claim endpoint).
	caller := h.caller(r)
	if caller.UserID != "" {
		out, err := h.Repo.ListByUser(r.Context(), caller.UserID)
		if err != nil {
			respondErr(w, err)
			return
		}
		if caller.DeviceID != "" {
			dev, err := h.Repo.ListByDeviceUnclaimed(r.Context(), caller.DeviceID)
			if err == nil {
				seen := make(map[string]bool, len(out))
				for _, c := range out {
					seen[c.ID] = true
				}
				for _, c := range dev {
					if !seen[c.ID] {
						out = append(out, c)
					}
				}
			}
		}
		if out == nil {
			out = []Card{}
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	// Anonymous path: device-bound. The id is what proves ownership, so it
	// is read from the header only: addresses end up in logs.
	if caller.DeviceID == "" {
		if h.badSession(r) {
			writeErr(w, http.StatusUnauthorized, "session is not valid")
			return
		}
		writeErr(w, http.StatusBadRequest, DeviceHeader+" required")
		return
	}
	// UNCLAIMED only: anyone holding the device id must not be able to
	// enumerate cards that have been attached to a user account. See
	// TBD-V13 (#23).
	cards, err := h.Repo.ListByDeviceUnclaimed(r.Context(), caller.DeviceID)
	if err != nil {
		respondErr(w, err)
		return
	}
	if cards == nil {
		cards = []Card{}
	}
	writeJSON(w, http.StatusOK, cards)
}

func (h *Handlers) get(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	c, err := h.Repo.GetByID(r.Context(), id)
	if err != nil {
		respondErr(w, err)
		return
	}
	if !h.caller(r).CanEdit(c) {
		writeJSON(w, http.StatusOK, c.Public())
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (h *Handlers) publicBySlug(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	c, err := h.Repo.GetBySlug(r.Context(), slug)
	if err != nil {
		respondErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Card
		Offensive bool `json:"offensive,omitempty"` // the app of whoever scanned it then covers it
	}{c.Public(), offensive.In(c.Name, c.Title, c.Company, strings.Join(c.Emails, " "), strings.Join(c.Phones, " "))})
}

func (h *Handlers) access(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	// PhotoCleaner asks for images that no card shows any more. Its signature
	// counts for that one row, for a minute, while the removal is open.
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if assertion.VerifyPhotoDelete(h.PhotoKey, tok, slug, time.Now()) == nil {
		pending, err := h.Repo.photosPending(r.Context(), slug)
		if err == nil && !pending {
			err = ErrNotFound
		}
		if err != nil {
			respondErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	upload, image := r.Method == http.MethodPost, photo
	if card, logo := strings.CutSuffix(slug, brandLogo.path); upload && logo {
		slug, image = card, brandLogo
	}
	c, err := h.Repo.GetBySlug(r.Context(), slug)
	if err == nil && !h.caller(r).CanEdit(c) {
		err = ErrForbidden
	}
	if err == nil && upload {
		err = h.Repo.expectUpload(r.Context(), slug, image)
	}
	if err != nil {
		respondErr(w, err)
		return
	}
	if h.userID(r) != "" {
		w.Header().Set(limit.SessionHeader, "valid")
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handlers) update(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	// PATCH is partial-update — ONLY fields present in the request body
	// are updated. Fields omitted from the JSON body keep their existing
	// DB value. Pre-2026-05-23 this decoded into a Card{} zero-value
	// struct and the repo wrote every column, so a partial PATCH like
	// {"photoUrl":"…"} silently zeroed name/title/company/emails/phones/
	// socials. See TBD-V06 (#10) for the bug + walk #3 evidence.
	var patch map[string]json.RawMessage
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCardBody)).Decode(&patch); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if len(patch) == 0 {
		writeErr(w, http.StatusBadRequest, "empty patch body")
		return
	}
	// App builds of May 2026 send the whole card with every edit. They cannot upload
	// or import a picture on this server, so what they say about pictures is what
	// they have known since then, and may be older than what the card has. They are
	// the ones that do not send DeviceHeader.
	if r.Header.Get(DeviceHeader) == "" {
		delete(patch, "photoUrl")
		delete(patch, "brandLogoUrl")
	}
	updated, err := h.Repo.Patch(r.Context(), id, h.caller(r), patch)
	if err != nil {
		h.refuseChange(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (h *Handlers) delete(w http.ResponseWriter, r *http.Request) {
	if err := h.Repo.Delete(r.Context(), r.PathValue("id"), h.caller(r)); err != nil {
		h.refuseChange(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// badSession reports a caller who sent a session that is not valid (any more).
func (h *Handlers) badSession(r *http.Request) bool {
	return r.Header.Get("Authorization") != "" && h.userID(r) == ""
}

// refuseChange says "not yours" only to a caller we know. Someone whose
// session has ended may well own the card and has to sign in again.
func (h *Handlers) refuseChange(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, ErrForbidden) && h.badSession(r) {
		writeErr(w, http.StatusUnauthorized, "session is not valid")
		return
	}
	respondErr(w, err)
}

func respondErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		writeErr(w, http.StatusNotFound, "not found")
	case errors.Is(err, ErrForbidden):
		writeErr(w, http.StatusForbidden, ErrForbidden.Error())
	case errors.Is(err, ErrNoAccount):
		writeErr(w, http.StatusUnauthorized, ErrNoAccount.Error())
	case errors.Is(err, ErrInvalidPatch), errors.Is(err, ErrImageAddress), errors.Is(err, ErrTooLong), errors.Is(err, ErrDeviceID):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrBusy):
		writeErr(w, http.StatusServiceUnavailable, ErrBusy.Error())
	default:
		// Database errors name tables and columns; keep them in the log.
		slog.Error("cards request failed", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
