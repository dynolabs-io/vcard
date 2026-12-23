package cards

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/dynolabs-io/api/shared/assertion"
)

// queueGonePhotos completes "WITH gone AS (DELETE FROM cards ... RETURNING
// slug)": the card and the order to remove its images are one statement.
const queueGonePhotos = `
	INSERT INTO photo_deletions (slug) SELECT slug FROM gone
	ON CONFLICT (slug) DO UPDATE SET next_try_at = now()`

// PhotoCleaner removes the images of deleted cards from storage.
//
// Pattern: transactional outbox, delivered at least once. photo_deletions gets
// its row in the statement that deletes the card, so neither happens without
// the other, and loses it only when photo-cdn has confirmed. An outage of
// storage, photo-cdn or this process delays the removal and never cancels it.
// Removing images twice is harmless.
//
// Any number of replicas may run it. A row is claimed by moving its next try
// into the future; that is the lease and the backoff in one, so a replica that
// dies leaves nothing to clean up.
type PhotoCleaner struct {
	DB       *sql.DB
	PhotoCDN string // base URL of photo-cdn
	Key      []byte // from assertion.DerivePhotoKey
}

const (
	cleanEvery = 5 * time.Second
	// Shorter than the shortest lease (30 s), so that a slow call is over
	// before another replica may try the same slug.
	photoCallTimeout = 20 * time.Second
)

// Run works until ctx ends.
func (p *PhotoCleaner) Run(ctx context.Context) {
	t := time.NewTicker(cleanEvery)
	defer t.Stop()
	for {
		p.CleanDue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// CleanDue handles every removal that is due now.
func (p *PhotoCleaner) CleanDue(ctx context.Context) {
	for ctx.Err() == nil {
		slug, attempt, err := p.claim(ctx)
		if errors.Is(err, sql.ErrNoRows) {
			return
		}
		if err == nil {
			if err := p.remove(ctx, slug); err != nil {
				slog.Warn("photo cleanup failed; will retry", "slug", slug, "attempt", attempt, "err", err)
				continue
			}
			_, err = p.DB.ExecContext(ctx, `DELETE FROM photo_deletions WHERE slug = $1 AND attempts = $2`, slug, attempt)
		}
		if err != nil {
			slog.Error("photo cleanup: database", "err", err)
			return
		}
	}
}

// claim takes one due row and schedules its next try: after 30 to 60 seconds,
// then twice as long each time, up to an hour. The random part keeps retries
// from arriving together when storage comes back.
func (p *PhotoCleaner) claim(ctx context.Context) (slug string, attempt int, err error) {
	const q = `
		UPDATE photo_deletions SET
			attempts    = attempts + 1,
			next_try_at = now() + (0.5 + random() / 2) *
				LEAST(interval '1 hour', interval '1 minute' * power(2, LEAST(attempts, 6)))
		WHERE slug = (
			SELECT slug FROM photo_deletions WHERE next_try_at <= now()
			ORDER BY next_try_at LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING slug, attempts`
	err = p.DB.QueryRowContext(ctx, q).Scan(&slug, &attempt)
	return slug, attempt, err
}

// remove asks photo-cdn to delete the images of one card. There is no card and
// no owner left to vouch for the request, so vcard-api signs it itself;
// photo-cdn hands the signature back to our access check like any other
// credential, see Handlers.access.
func (p *PhotoCleaner) remove(ctx context.Context, slug string) error {
	tok, err := assertion.SignPhotoDelete(p.Key, slug, time.Now())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, photoCallTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, p.PhotoCDN+"/p/"+url.PathEscape(slug), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		return fmt.Errorf("photo-cdn delete: HTTP %d", res.StatusCode)
	}
	return nil
}

// photosPending reports whether images of a deleted card still wait for removal.
func (r *Repo) photosPending(ctx context.Context, slug string) (pending bool, err error) {
	err = r.db.QueryRowContext(ctx, photosPendingQ, slug).Scan(&pending)
	return pending, err
}

const photosPendingQ = `SELECT EXISTS (SELECT 1 FROM photo_deletions WHERE slug = $1)`
