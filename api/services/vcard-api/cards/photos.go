package cards

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dynolabs-io/api/services/vcard-api/pgerr"
	"github.com/dynolabs-io/api/shared/assertion"
)

// ErrBusy means that a picture of the card is being removed at this moment.
var ErrBusy = errors.New("a picture of this card is being removed, try again")

// lockWait is how long a request waits for a removal under way. That one ends when
// storage has answered, which may take 20 seconds. The app gives up after 6 and
// photo-cdn after 5, and everybody who waits holds a connection.
const lockWait = `1s`

// A row of photo_deletions orders the removal of images. Its slug is "<slug>" for
// all images of a deleted card, and "<slug>-photo" or "<slug>-brand" for one
// image of a card that lives. Whether that one really goes is decided when its
// time has come: an image the card shows then stays.

// afterRemoval is when an image goes that the owner took off the card. An upload
// that was on its way at that moment is over by then, and goes too.
const afterRemoval = `now() + interval '1 minute'`

// afterUpload is when a new image goes that was never saved to its card. The app
// saves the address right after the upload.
const afterUpload = `now() + interval '1 hour'`

// noImage instead of a time says that the image is gone. The row stays until the
// next upload, so that nobody brings the old address back, see picture.set.
const noImage = `'infinity'::timestamptz`

// picture is one of the two images of a card.
type picture struct {
	column string // its address in cards
	name   string // what its name in photo_deletions adds to the slug
	path   string // what its path on photo-cdn, /p/<slug>, has at the end
}

var (
	photo     = picture{"photo_url", "-photo", ""}
	brandLogo = picture{"brand_logo_url", "-brand", "-brand"}
)

// stored is the SQL condition that address points at the image photo-cdn has for
// the card. The path decides, not the host, which is a setting of photo-cdn: to
// take our own address for a foreign one would cost the owner a picture.
func (p picture) stored(address, slug string) string {
	return fmt.Sprintf(`COALESCE(split_part(%s, '?', 1) LIKE '%%/p/' || %s || '%s', false)`, address, slug, p.path)
}

// of is stored in Go: address points at this image of the card at slug.
func (p picture) of(address, slug string) bool {
	path, _, _ := strings.Cut(address, "?")
	return strings.HasSuffix(path, "/p/"+slug+p.path)
}

// deadLogos is where the LinkedIn import used to take logos from. The service no
// longer exists: a card with such an address has no logo, see Migrate.
const deadLogos = "https://logo.clearbit.com/"

// set is the SQL assignment of a new address, "" for none. Another phone of the
// owner may still have the address of an image that is gone, and sends it along
// with every edit: the card then stays without. An address at deadLogos is old for
// certain, so the card keeps what it has.
func (p picture) set(param int) string {
	address := fmt.Sprintf("$%d::text", param)
	return fmt.Sprintf(`%s = CASE WHEN %s LIKE '%s%%' THEN %s WHEN %s AND EXISTS (
			SELECT 1 FROM photo_deletions d WHERE d.slug = cards.slug || '%s' AND d.next_try_at = %s)
		THEN NULL ELSE NULLIF(%s, '') END`,
		p.column, address, deadLogos, p.column, p.stored(address, "cards.slug"), p.name, noImage, address)
}

// changePictures updates one card and queues the removal of those of the given
// pictures that it no longer shows, both in one statement. sets and where are
// SQL; the result has one row if the card was changed.
func changePictures(sets, where string, changed ...picture) string {
	q := `WITH changed AS (UPDATE cards SET ` + sets + ` WHERE ` + where + `
		RETURNING slug, photo_url, brand_logo_url, updated_at)`
	var off []string
	for _, p := range changed {
		off = append(off, fmt.Sprintf(`SELECT slug || '%s', %s FROM changed WHERE NOT %s`,
			p.name, afterRemoval, p.stored(p.column, "slug")))
	}
	if off != nil {
		q += `, queued AS (INSERT INTO photo_deletions AS d (slug, next_try_at) ` + strings.Join(off, " UNION ALL ") + `
			ON CONFLICT (slug) DO UPDATE SET next_try_at = LEAST(d.next_try_at, EXCLUDED.next_try_at)
			WHERE d.next_try_at < ` + noImage + `)`
	}
	return q + ` SELECT updated_at, COALESCE(photo_url, ''), COALESCE(brand_logo_url, '') FROM changed`
}

// write runs a statement that may have to wait for a removal under way, see
// PhotoCleaner.settle, and scans its one row. ErrBusy if that takes too long.
func (r *Repo) write(ctx context.Context, q string, args []any, row ...any) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SET LOCAL lock_timeout = '`+lockWait+`'`); err != nil {
		return err
	}
	err = tx.QueryRowContext(ctx, q, args...).Scan(row...)
	if pgerr.LockTimeout(err) {
		return ErrBusy
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// expectUpload comes before a new image is stored: a removal that is queued for
// the old one must not take it. While a removal is being carried out this waits
// for its end, but not for long: ErrBusy.
func (r *Repo) expectUpload(ctx context.Context, slug string, p picture) error {
	err := r.write(ctx, `
		INSERT INTO photo_deletions (slug, next_try_at) VALUES ($1, `+afterUpload+`)
		ON CONFLICT (slug) DO UPDATE SET next_try_at = EXCLUDED.next_try_at, attempts = 0
		RETURNING slug`, []any{slug + p.name}, &slug)
	if err != nil {
		return fmt.Errorf("expect upload: %w", err)
	}
	return nil
}

// queueGonePhotos completes "WITH gone AS (DELETE FROM cards ... RETURNING
// slug)": the card and the order to remove its images are one statement.
const queueGonePhotos = `
	INSERT INTO photo_deletions (slug) SELECT slug FROM gone
	ON CONFLICT (slug) DO UPDATE SET next_try_at = now()`

// PhotoCleaner removes from storage the images of deleted cards, and those that
// their owner took off a card.
//
// Pattern: transactional outbox, delivered at least once. photo_deletions gets
// its row in the statement that changes or deletes the card, so neither happens
// without the other, and is done with it only when photo-cdn has confirmed. An
// outage of storage, photo-cdn or this process delays the removal and never
// cancels it. Removing images twice is harmless.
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
			err = p.settle(ctx, slug, attempt)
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

// settle carries out one claimed row. The row stays locked until photo-cdn has
// answered, and an upload locks it before it stores anything (expectUpload): so
// a newer image comes after the removal or instead of it, never before it.
func (p *PhotoCleaner) settle(ctx context.Context, slug string, attempt int) error {
	tx, err := p.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// An upload has set attempts to 0: then this claim counts no more.
	err = tx.QueryRowContext(ctx, `SELECT slug FROM photo_deletions WHERE slug = $1 AND attempts = $2 FOR UPDATE`, slug, attempt).Scan(&slug)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// A statement of its own: it sees every change of the card that was made
	// while the first one waited for the lock. And not in the transaction: that
	// would hold cards until photo-cdn has answered, and a migration needs it.
	var shown bool
	err = p.DB.QueryRowContext(ctx, fmt.Sprintf(`SELECT slug || '%s' = $1 AND %s OR slug || '%s' = $1 AND %s
		FROM cards WHERE slug = split_part($1, '-', 1)`,
		photo.name, photo.stored(photo.column, "slug"), brandLogo.name, brandLogo.stored(brandLogo.column, "slug")), slug).Scan(&shown)
	gone := errors.Is(err, sql.ErrNoRows)
	if err != nil && !gone {
		return err
	}
	done := `UPDATE photo_deletions SET next_try_at = ` + noImage + ` WHERE slug = $1`
	if shown {
		done = `DELETE FROM photo_deletions WHERE slug = $1`
	}
	if gone { // nor does anybody need to know any more which of its images were gone before
		done = `DELETE FROM photo_deletions WHERE slug = $1 OR split_part(slug, '-', 1) = $1 AND next_try_at = ` + noImage
	}
	if !shown {
		if err := p.remove(ctx, slug); err != nil {
			slog.Warn("photo cleanup failed; will retry", "slug", slug, "attempt", attempt, "err", err)
			return nil
		}
	}
	if _, err := tx.ExecContext(ctx, done, slug); err != nil {
		return err
	}
	return tx.Commit()
}

// remove asks photo-cdn to delete the images a row stands for. No owner is
// there to vouch for the request, so vcard-api signs it itself;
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

// photosPending reports whether the images a row stands for wait for removal.
func (r *Repo) photosPending(ctx context.Context, slug string) (pending bool, err error) {
	err = r.db.QueryRowContext(ctx, photosPendingQ, slug).Scan(&pending)
	return pending, err
}

const photosPendingQ = `SELECT EXISTS (SELECT 1 FROM photo_deletions WHERE slug = $1 AND next_try_at < ` + noImage + `)`
