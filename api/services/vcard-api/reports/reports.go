// Package reports keeps what card owners report from their Inbox: a call-back
// request (lead), or somebody who has revealed themselves (connection). How the
// operator reads and closes reports: docs/RUNBOOKS.md.
//
// Endpoint:
//
//	POST /v1/reports   AUTH — {"kind": "lead" | "connection", "id": "..."}
package reports

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/dynolabs-io/api/services/vcard-api/pgerr"
)

var ErrNotFound = errors.New("nothing to report")

// keepFor is how long a report stays if nobody closes it. docs/SECURITY.md and
// the privacy page name the same time.
const keepFor = `90 days`

// found is, for each kind, the SQL of the entry $2 in the Inbox of the user $1:
// its id, the account behind it and a copy of what the Inbox shows. No row if it
// is not theirs.
var found = map[string]string{
	// The entry leaves the Inbox with the report. The user is locked first, as
	// users.Delete does: in another order the two could wait for each other.
	"lead": `me AS (SELECT id FROM users WHERE id = $1 FOR KEY SHARE),
		found AS (
			DELETE FROM leads l USING cards c, me
			WHERE l.id = $2 AND c.slug = l.target_slug AND c.user_id = me.id
			RETURNING l.id, NULL::uuid AS person, jsonb_build_object(
				'name', l.from_name, 'email', l.from_email, 'phone', l.from_phone,
				'message', l.message, 'at', l.created_at) AS content)`,
	"connection": `found AS (
			SELECT s.id, u.id AS person, jsonb_build_object(
				'name', u.name, 'email', u.email, 'place', s.place_name,
				'event', s.event_name, 'at', s.scanned_at) AS content
			FROM scans s
			JOIN cards c ON c.slug = s.target_slug
			JOIN users u ON u.id = s.scanner_user_id
			WHERE s.id = $2 AND s.reveal AND c.user_id = $1)`,
}

type Repo struct{ db *sql.DB }

func NewRepo(db *sql.DB) *Repo { return &Repo{db: db} }

// Create stores a report and returns its id, "" if the user has reported the
// same entry before. ErrNotFound if it is not in their Inbox.
func (r *Repo) Create(ctx context.Context, userID, kind, id string) (string, error) {
	q := `WITH ` + found[kind] + `, added AS (
			INSERT INTO reports (kind, source_id, reporter_user_id, reported_user_id, content)
			SELECT $3, id, $1, person, jsonb_strip_nulls(content) FROM found
			ON CONFLICT (reporter_user_id, source_id) DO NOTHING
			RETURNING id)
		SELECT EXISTS (SELECT 1 FROM found), COALESCE((SELECT id::text FROM added), '')`
	var there bool
	var report string
	err := r.db.QueryRowContext(ctx, q, userID, id, kind).Scan(&there, &report)
	// No parent: one of the two accounts is being deleted at this moment.
	if pgerr.BadID(err) || pgerr.NoParent(err) || (err == nil && !there) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("create report: %w", err)
	}
	return report, nil
}

// RemoveOld deletes the reports that have been kept long enough.
func (r *Repo) RemoveOld(ctx context.Context) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM reports WHERE created_at < now() - interval '`+keepFor+`'`)
	return err
}

// Run removes old reports every hour until ctx ends. Any number of replicas may
// run it.
func (r *Repo) Run(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if err := r.RemoveOld(ctx); err != nil && ctx.Err() == nil {
			slog.Error("removing old reports failed; will retry in an hour", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

type Handlers struct {
	Repo       *Repo
	AuthVerify func(r *http.Request) string
}

func (h *Handlers) Mount(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/reports", h.create)
}

func (h *Handlers) create(w http.ResponseWriter, r *http.Request) {
	uid := ""
	if h.AuthVerify != nil {
		uid = h.AuthVerify(r)
	}
	if uid == "" {
		writeErr(w, http.StatusUnauthorized, "auth required")
		return
	}
	var body struct{ Kind, ID string }
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if found[body.Kind] == "" {
		writeErr(w, http.StatusBadRequest, "kind must be lead or connection")
		return
	}
	report, err := h.Repo.Create(r.Context(), uid, body.Kind, body.ID)
	if errors.Is(err, ErrNotFound) {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		slog.Error("reports request failed", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if report != "" {
		slog.Info("inbox entry reported", "report", report, "kind", body.Kind)
	}
	w.WriteHeader(http.StatusNoContent)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
