// Package leads — visitors to dynolabs.io/c/<slug> who fill the
// "request callback" form. Owner sees them in the Inbox tab.
//
// Endpoints:
//
//	POST /v1/leads               PUBLIC — visitor submits form
//	GET  /v1/leads               AUTH   — list leads for my cards
//	DELETE /v1/leads/{id}        AUTH   — delete a lead for one of my cards
package leads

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
	"unicode/utf8"

	"github.com/dynolabs-io/api/services/vcard-api/cards"
	"github.com/dynolabs-io/api/services/vcard-api/offensive"
	"github.com/dynolabs-io/api/services/vcard-api/pgerr"
)

var ErrNotFound = errors.New("card not found")

// Anyone can post a lead, so its size is bounded.
const (
	maxField   = 200
	maxMessage = 2000
)

type Lead struct {
	ID         string    `json:"id"`
	TargetSlug string    `json:"targetSlug"`
	FromName   string    `json:"fromName,omitempty"`
	FromEmail  string    `json:"fromEmail,omitempty"`
	FromPhone  string    `json:"fromPhone,omitempty"`
	Message    string    `json:"message,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
	Offensive  bool      `json:"offensive,omitempty"` // only in the owner's list; the app then covers the lead
}

type Repo struct{ db *sql.DB }

func NewRepo(db *sql.DB) *Repo { return &Repo{db: db} }

// Create stores a lead for an existing card: ErrNotFound otherwise.
func (r *Repo) Create(ctx context.Context, l *Lead) error {
	// Postgres writes the row before it looks for the card, and keeps the
	// space of a refused one: a stranger could fill the disk with long slugs.
	if len(l.TargetSlug) > cards.MaxSlug {
		return ErrNotFound
	}
	const q = `
		INSERT INTO leads (target_slug, from_name, from_email, from_phone, message)
		VALUES ($1, NULLIF($2, ''), NULLIF($3, ''), NULLIF($4, ''), NULLIF($5, ''))
		RETURNING id, created_at`
	err := r.db.QueryRowContext(ctx, q, l.TargetSlug, l.FromName, l.FromEmail, l.FromPhone, l.Message).
		Scan(&l.ID, &l.CreatedAt)
	if pgerr.NoParent(err) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("create lead: %w", err)
	}
	return nil
}

// ListForUser returns leads on cards owned by the user.
func (r *Repo) ListForUser(ctx context.Context, userID string) ([]Lead, error) {
	const q = `
		SELECT l.id, l.target_slug,
		       COALESCE(l.from_name, ''), COALESCE(l.from_email, ''),
		       COALESCE(l.from_phone, ''), COALESCE(l.message, ''),
		       l.created_at
		FROM leads l
		JOIN cards c ON c.slug = l.target_slug
		WHERE c.user_id = $1
		ORDER BY l.created_at DESC`
	rows, err := r.db.QueryContext(ctx, q, userID)
	if err != nil {
		return nil, fmt.Errorf("list leads: %w", err)
	}
	defer rows.Close()
	var out []Lead
	for rows.Next() {
		var l Lead
		if err := rows.Scan(&l.ID, &l.TargetSlug, &l.FromName, &l.FromEmail, &l.FromPhone, &l.Message, &l.CreatedAt); err != nil {
			return nil, err
		}
		l.Offensive = offensive.In(l.FromName, l.FromEmail, l.FromPhone, l.Message)
		out = append(out, l)
	}
	return out, rows.Err()
}

// Delete removes a lead on a card owned by the user: ErrNotFound otherwise.
func (r *Repo) Delete(ctx context.Context, userID, id string) error {
	res, err := r.db.ExecContext(ctx, `
		DELETE FROM leads l USING cards c
		WHERE l.id = $1 AND c.slug = l.target_slug AND c.user_id = $2`, id, userID)
	if pgerr.BadID(err) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("delete lead: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

type Handlers struct {
	Repo       *Repo
	AuthVerify func(r *http.Request) string
}

func (h *Handlers) Mount(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/leads", h.create)
	mux.HandleFunc("GET /v1/leads", h.list)
	mux.HandleFunc("DELETE /v1/leads/{id}", h.delete)
}

func (h *Handlers) create(w http.ResponseWriter, r *http.Request) {
	var l Lead
	if err := json.NewDecoder(r.Body).Decode(&l); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if strings.TrimSpace(l.TargetSlug) == "" {
		writeErr(w, http.StatusBadRequest, "targetSlug required")
		return
	}
	// At least one contact path needed.
	if l.FromEmail == "" && l.FromPhone == "" {
		writeErr(w, http.StatusBadRequest, "fromEmail or fromPhone required")
		return
	}
	for _, f := range []string{l.FromName, l.FromEmail, l.FromPhone} {
		if utf8.RuneCountInString(f) > maxField {
			writeErr(w, http.StatusBadRequest, "name, email or phone too long")
			return
		}
	}
	if utf8.RuneCountInString(l.Message) > maxMessage {
		writeErr(w, http.StatusBadRequest, "message too long")
		return
	}
	l.Offensive = false // the sender does not decide it, and does not hear of it
	if err := h.Repo.Create(r.Context(), &l); err != nil {
		if errors.Is(err, ErrNotFound) {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		internalErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, l)
}

func (h *Handlers) userID(r *http.Request) string {
	if h.AuthVerify == nil {
		return ""
	}
	return h.AuthVerify(r)
}

func (h *Handlers) delete(w http.ResponseWriter, r *http.Request) {
	uid := h.userID(r)
	if uid == "" {
		writeErr(w, http.StatusUnauthorized, "auth required")
		return
	}
	err := h.Repo.Delete(r.Context(), uid, r.PathValue("id"))
	if errors.Is(err, ErrNotFound) {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		internalErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handlers) list(w http.ResponseWriter, r *http.Request) {
	uid := h.userID(r)
	if uid == "" {
		writeErr(w, http.StatusUnauthorized, "auth required")
		return
	}
	out, err := h.Repo.ListForUser(r.Context(), uid)
	if err != nil {
		internalErr(w, err)
		return
	}
	if out == nil {
		out = []Lead{}
	}
	writeJSON(w, http.StatusOK, out)
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// internalErr logs what went wrong and tells the caller only that it did.
func internalErr(w http.ResponseWriter, err error) {
	slog.Error("leads request failed", "err", err)
	writeErr(w, http.StatusInternalServerError, "internal error")
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
