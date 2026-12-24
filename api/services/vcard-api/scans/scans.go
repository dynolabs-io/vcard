// Package scans — server-side rolodex storage. Each row represents
// one scan event by a signed-in user. Anonymous scanners keep their
// rolodex locally only (mobile AsyncStorage) — nothing is sent.
//
// Endpoints (all require Bearer auth):
//
//	POST   /v1/scans         create a scan record
//	GET    /v1/scans         list the user's scans, newest first
//	PATCH  /v1/scans/{id}    replace notes/tags/etc of a scan; with If-Match: "<updatedAt>" only that version (412)
//	DELETE /v1/scans/{id}    delete a scan
//	GET    /v1/scans/inbox   reach analytics + signed-in scanners of THIS user's cards
package scans

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/dynolabs-io/api/services/vcard-api/cards"
	"github.com/dynolabs-io/api/services/vcard-api/offensive"
	"github.com/dynolabs-io/api/services/vcard-api/pgerr"
)

var (
	ErrNotFound = errors.New("scan not found")
	// ErrChanged means that the scan is no longer the one the caller has seen.
	ErrChanged = errors.New("the scan has changed since")
	// ErrNoAccount means the account was deleted while its session was in use.
	ErrNoAccount = errors.New("account no longer exists")
	errBadUserID = errors.New("userId is not an id")
)

type Scan struct {
	ID         string    `json:"id"`
	TargetSlug string    `json:"targetSlug"`
	Notes      string    `json:"notes,omitempty"`
	Tags       []string  `json:"tags"`
	Lat        *float64  `json:"lat,omitempty"`
	Lon        *float64  `json:"lon,omitempty"`
	PlaceName  string    `json:"placeName,omitempty"`
	EventName  string    `json:"eventName,omitempty"`
	Reveal     bool      `json:"reveal,omitempty"`
	ScannedAt  time.Time `json:"scannedAt"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// RevealedScanner — someone who scanned ONE of the user's cards and
// opted to reveal their identity. Shown in Inbox > Connections.
type RevealedScanner struct {
	ID         string    `json:"id"` // of the scan
	UserID     string    `json:"userId"`
	Name       string    `json:"name,omitempty"`
	Email      string    `json:"email,omitempty"`
	TargetSlug string    `json:"targetSlug"`
	PlaceName  string    `json:"placeName,omitempty"`
	EventName  string    `json:"eventName,omitempty"`
	ScannedAt  time.Time `json:"scannedAt"`
	Offensive  bool      `json:"offensive,omitempty"` // the app then covers the entry
}

// Blocked is somebody whom a card owner no longer sees in the Inbox. Name is ""
// unless they reveal themselves to this owner: the owner may block any id.
type Blocked struct {
	UserID    string    `json:"userId"`
	Name      string    `json:"name,omitempty"`
	BlockedAt time.Time `json:"blockedAt"`
	Offensive bool      `json:"offensive,omitempty"` // the name; the app then covers it
}

type Repo struct{ db *sql.DB }

func NewRepo(db *sql.DB) *Repo { return &Repo{db: db} }

// Create stores a scan, also of a card that has been deleted since.
// ErrNotFound means that no card can have this slug.
func (r *Repo) Create(ctx context.Context, userID string, s *Scan) error {
	if len(s.TargetSlug) > cards.MaxSlug {
		return ErrNotFound
	}
	tags, _ := json.Marshal(orEmpty(s.Tags))
	const q = `
		INSERT INTO scans (scanner_user_id, target_slug, notes, tags, lat, lon, place_name, event_name, reveal, scanned_at)
		VALUES ($1, $2, NULLIF($3, ''), $4, $5, $6, NULLIF($7, ''), NULLIF($8, ''), $9, COALESCE($10, now()))
		RETURNING id, scanned_at, created_at, updated_at`
	var scannedAt *time.Time
	if !s.ScannedAt.IsZero() {
		scannedAt = &s.ScannedAt
	}
	err := r.db.QueryRowContext(ctx, q,
		userID, s.TargetSlug, s.Notes, tags, s.Lat, s.Lon, s.PlaceName, s.EventName, s.Reveal, scannedAt,
	).Scan(&s.ID, &s.ScannedAt, &s.CreatedAt, &s.UpdatedAt)
	if pgerr.NoParent(err) {
		return ErrNoAccount
	}
	if err != nil {
		return fmt.Errorf("create scan: %w", err)
	}
	return nil
}

// ConnectionsFor returns the list of scanners (Dynolabs users) who
// scanned one of THIS user's cards AND opted to reveal themselves AND
// aren't blocked. Sorted by most recent scan.
func (r *Repo) ConnectionsFor(ctx context.Context, ownerUserID string) ([]RevealedScanner, error) {
	const q = `
		SELECT s.id, u.id, COALESCE(u.name, ''), COALESCE(u.email, ''),
		       s.target_slug, COALESCE(s.place_name, ''), COALESCE(s.event_name, ''),
		       s.scanned_at
		FROM scans s
		JOIN cards c ON c.slug = s.target_slug
		JOIN users u ON u.id = s.scanner_user_id
		WHERE c.user_id = $1
		  AND s.reveal = TRUE
		  AND NOT EXISTS (
		    SELECT 1 FROM blocks b
		    WHERE b.owner_user_id = $1 AND b.blocked_user_id = s.scanner_user_id
		  )
		ORDER BY s.scanned_at DESC
		LIMIT 200`
	rows, err := r.db.QueryContext(ctx, q, ownerUserID)
	if err != nil {
		return nil, fmt.Errorf("connections: %w", err)
	}
	defer rows.Close()
	var out []RevealedScanner
	for rows.Next() {
		var c RevealedScanner
		if err := rows.Scan(&c.ID, &c.UserID, &c.Name, &c.Email, &c.TargetSlug, &c.PlaceName, &c.EventName, &c.ScannedAt); err != nil {
			return nil, err
		}
		c.Offensive = offensive.In(c.Name, c.Email, c.PlaceName, c.EventName)
		out = append(out, c)
	}
	return out, rows.Err()
}

// Block stores a one-way block: owner hides blocked scanner from Inbox.
func (r *Repo) Block(ctx context.Context, ownerUserID, blockedUserID string) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO blocks (owner_user_id, blocked_user_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
		ownerUserID, blockedUserID,
	)
	switch {
	case pgerr.BadID(err):
		return errBadUserID
	case pgerr.NoParent(err):
		return ErrNotFound
	case err != nil:
		return fmt.Errorf("block: %w", err)
	}
	return nil
}

func (r *Repo) Unblock(ctx context.Context, ownerUserID, blockedUserID string) error {
	_, err := r.db.ExecContext(ctx,
		`DELETE FROM blocks WHERE owner_user_id = $1 AND blocked_user_id = $2`,
		ownerUserID, blockedUserID,
	)
	if err != nil && !pgerr.BadID(err) { // what is no id cannot be blocked
		return fmt.Errorf("unblock: %w", err)
	}
	return nil
}

// ListBlocks returns whom the owner has blocked, the last one first.
func (r *Repo) ListBlocks(ctx context.Context, ownerUserID string) ([]Blocked, error) {
	const q = `
		SELECT b.blocked_user_id, b.created_at, COALESCE((
			SELECT COALESCE(u.name, u.email) FROM users u
			WHERE u.id = b.blocked_user_id AND EXISTS (
				SELECT 1 FROM scans s JOIN cards c ON c.slug = s.target_slug
				WHERE s.scanner_user_id = u.id AND s.reveal AND c.user_id = $1)), '')
		FROM blocks b WHERE b.owner_user_id = $1 ORDER BY b.created_at DESC`
	rows, err := r.db.QueryContext(ctx, q, ownerUserID)
	if err != nil {
		return nil, fmt.Errorf("list blocks: %w", err)
	}
	defer rows.Close()
	out := []Blocked{}
	for rows.Next() {
		var b Blocked
		if err := rows.Scan(&b.UserID, &b.BlockedAt, &b.Name); err != nil {
			return nil, err
		}
		b.Offensive = offensive.In(b.Name)
		out = append(out, b)
	}
	return out, rows.Err()
}

func (r *Repo) ListByUser(ctx context.Context, userID string) ([]Scan, error) {
	const q = `
		SELECT id, target_slug, COALESCE(notes, ''), tags, lat, lon,
		       COALESCE(place_name, ''), COALESCE(event_name, ''),
		       scanned_at, created_at, updated_at
		FROM scans WHERE scanner_user_id = $1 ORDER BY scanned_at DESC`
	rows, err := r.db.QueryContext(ctx, q, userID)
	if err != nil {
		return nil, fmt.Errorf("list scans: %w", err)
	}
	defer rows.Close()
	var out []Scan
	for rows.Next() {
		var s Scan
		var tagsRaw []byte
		var lat, lon sql.NullFloat64
		if err := rows.Scan(&s.ID, &s.TargetSlug, &s.Notes, &tagsRaw, &lat, &lon,
			&s.PlaceName, &s.EventName, &s.ScannedAt, &s.CreatedAt, &s.UpdatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(tagsRaw, &s.Tags)
		if s.Tags == nil {
			s.Tags = []string{}
		}
		if lat.Valid {
			v := lat.Float64
			s.Lat = &v
		}
		if lon.Valid {
			v := lon.Float64
			s.Lon = &v
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// Update replaces what the user can edit. seen is the UpdatedAt of the copy the
// caller has worked with, nil if it does not say: then the last one wins.
func (r *Repo) Update(ctx context.Context, userID string, s *Scan, seen *time.Time) error {
	tags, _ := json.Marshal(orEmpty(s.Tags))
	const q = `
		UPDATE scans SET
			notes      = NULLIF($1, ''),
			tags       = $2,
			place_name = NULLIF($3, ''),
			event_name = NULLIF($4, ''),
			updated_at = now()
		WHERE id = $5 AND scanner_user_id = $6 AND ($7::timestamptz IS NULL OR updated_at = $7)
		RETURNING updated_at`
	err := r.db.QueryRowContext(ctx, q,
		s.Notes, tags, s.PlaceName, s.EventName, s.ID, userID, seen).Scan(&s.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) && seen != nil {
		var there bool
		err = r.db.QueryRowContext(ctx, `SELECT true FROM scans WHERE id = $1 AND scanner_user_id = $2`, s.ID, userID).Scan(&there)
		if there {
			return ErrChanged
		}
	}
	if errors.Is(err, sql.ErrNoRows) || pgerr.BadID(err) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("update scan: %w", err)
	}
	return nil
}

func (r *Repo) Delete(ctx context.Context, userID, id string) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM scans WHERE id = $1 AND scanner_user_id = $2`, id, userID)
	if pgerr.BadID(err) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("delete scan: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// InboxSummary aggregates "people who scanned MY cards" — for Inbox tab.
type InboxSummary struct {
	TotalScans  int `json:"totalScans"`
	Last7Days   int `json:"last7Days"`
	Last30Days  int `json:"last30Days"`
	UniqueUsers int `json:"uniqueUsers"`
}

// InboxFor returns reach analytics for all cards owned by the user.
func (r *Repo) InboxFor(ctx context.Context, userID string) (*InboxSummary, error) {
	const q = `
		WITH my_slugs AS (SELECT slug FROM cards WHERE user_id = $1)
		SELECT
			COUNT(*) AS total,
			COUNT(*) FILTER (WHERE scanned_at > now() - INTERVAL '7 days')  AS d7,
			COUNT(*) FILTER (WHERE scanned_at > now() - INTERVAL '30 days') AS d30,
			COUNT(DISTINCT scanner_user_id) FILTER (WHERE scanner_user_id IS NOT NULL) AS users
		FROM scans WHERE target_slug IN (SELECT slug FROM my_slugs)`
	var s InboxSummary
	if err := r.db.QueryRowContext(ctx, q, userID).Scan(&s.TotalScans, &s.Last7Days, &s.Last30Days, &s.UniqueUsers); err != nil {
		return nil, fmt.Errorf("inbox: %w", err)
	}
	return &s, nil
}

type Handlers struct {
	Repo       *Repo
	AuthVerify func(r *http.Request) string
}

func (h *Handlers) Mount(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/scans", h.create)
	mux.HandleFunc("GET /v1/scans", h.list)
	mux.HandleFunc("PATCH /v1/scans/{id}", h.update)
	mux.HandleFunc("DELETE /v1/scans/{id}", h.delete)
	mux.HandleFunc("GET /v1/scans/inbox", h.inbox)
	mux.HandleFunc("GET /v1/scans/connections", h.connections)
	mux.HandleFunc("GET /v1/blocks", h.listBlocks)
	mux.HandleFunc("POST /v1/blocks", h.block)
	mux.HandleFunc("DELETE /v1/blocks/{userId}", h.unblock)
}

func (h *Handlers) connections(w http.ResponseWriter, r *http.Request) {
	uid := h.userID(r)
	if uid == "" {
		writeErr(w, http.StatusUnauthorized, "auth required")
		return
	}
	out, err := h.Repo.ConnectionsFor(r.Context(), uid)
	if err != nil {
		respondErr(w, err)
		return
	}
	if out == nil {
		out = []RevealedScanner{}
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handlers) listBlocks(w http.ResponseWriter, r *http.Request) {
	uid := h.userID(r)
	if uid == "" {
		writeErr(w, http.StatusUnauthorized, "auth required")
		return
	}
	people, err := h.Repo.ListBlocks(r.Context(), uid)
	if err != nil {
		respondErr(w, err)
		return
	}
	ids := make([]string, len(people))
	for i, b := range people {
		ids[i] = b.UserID
	}
	writeJSON(w, http.StatusOK, map[string]any{"blocked": ids, "people": people})
}

func (h *Handlers) block(w http.ResponseWriter, r *http.Request) {
	uid := h.userID(r)
	if uid == "" {
		writeErr(w, http.StatusUnauthorized, "auth required")
		return
	}
	var body struct {
		UserID string `json:"userId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.UserID == "" {
		writeErr(w, http.StatusBadRequest, "userId required")
		return
	}
	if err := h.Repo.Block(r.Context(), uid, body.UserID); err != nil {
		respondErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handlers) unblock(w http.ResponseWriter, r *http.Request) {
	uid := h.userID(r)
	if uid == "" {
		writeErr(w, http.StatusUnauthorized, "auth required")
		return
	}
	if err := h.Repo.Unblock(r.Context(), uid, r.PathValue("userId")); err != nil {
		respondErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handlers) userID(r *http.Request) string {
	if h.AuthVerify == nil {
		return ""
	}
	return h.AuthVerify(r)
}

func (h *Handlers) create(w http.ResponseWriter, r *http.Request) {
	uid := h.userID(r)
	if uid == "" {
		writeErr(w, http.StatusUnauthorized, "auth required for cross-device sync")
		return
	}
	var s Scan
	if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if strings.TrimSpace(s.TargetSlug) == "" {
		writeErr(w, http.StatusBadRequest, "targetSlug required")
		return
	}
	if err := h.Repo.Create(r.Context(), uid, &s); err != nil {
		respondErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, s)
}

func (h *Handlers) list(w http.ResponseWriter, r *http.Request) {
	uid := h.userID(r)
	if uid == "" {
		writeErr(w, http.StatusUnauthorized, "auth required")
		return
	}
	out, err := h.Repo.ListByUser(r.Context(), uid)
	if err != nil {
		respondErr(w, err)
		return
	}
	if out == nil {
		out = []Scan{}
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handlers) update(w http.ResponseWriter, r *http.Request) {
	uid := h.userID(r)
	if uid == "" {
		writeErr(w, http.StatusUnauthorized, "auth required")
		return
	}
	id := r.PathValue("id")
	var s Scan
	if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	s.ID = id
	var seen *time.Time
	if v := r.Header.Get("If-Match"); v != "" {
		t, err := time.Parse(time.RFC3339Nano, strings.Trim(v, `"`))
		if err != nil {
			writeErr(w, http.StatusBadRequest, "If-Match is not an updatedAt")
			return
		}
		seen = &t
	}
	if err := h.Repo.Update(r.Context(), uid, &s, seen); err != nil {
		respondErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s)
}

func (h *Handlers) delete(w http.ResponseWriter, r *http.Request) {
	uid := h.userID(r)
	if uid == "" {
		writeErr(w, http.StatusUnauthorized, "auth required")
		return
	}
	id := r.PathValue("id")
	if err := h.Repo.Delete(r.Context(), uid, id); err != nil {
		respondErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handlers) inbox(w http.ResponseWriter, r *http.Request) {
	uid := h.userID(r)
	if uid == "" {
		writeErr(w, http.StatusUnauthorized, "auth required")
		return
	}
	out, err := h.Repo.InboxFor(r.Context(), uid)
	if err != nil {
		respondErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// respondErr answers with a fixed text; what the database said is logged.
func respondErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		writeErr(w, http.StatusNotFound, "not found")
	case errors.Is(err, ErrChanged):
		writeErr(w, http.StatusPreconditionFailed, ErrChanged.Error())
	case errors.Is(err, ErrNoAccount):
		writeErr(w, http.StatusUnauthorized, ErrNoAccount.Error())
	case errors.Is(err, errBadUserID):
		writeErr(w, http.StatusBadRequest, errBadUserID.Error())
	default:
		slog.Error("scans request failed", "err", err)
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

func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
