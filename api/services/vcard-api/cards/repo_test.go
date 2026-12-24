package cards

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dynolabs-io/api/services/vcard-api/pgerr"
	"github.com/dynolabs-io/api/shared/assertion"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// emptyDB is a database of its own, without any table.
func emptyDB(t *testing.T) *sql.DB {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("TEST_DATABASE_URL must be set in CI")
		}
		t.Skip("TEST_DATABASE_URL not set")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	admin := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { admin.Close() })
	name := fmt.Sprintf("cards_%d", time.Now().UnixNano())
	if _, err := admin.Exec(`CREATE DATABASE ` + name); err != nil {
		t.Fatal(err)
	}
	cfg.Database = name
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() {
		db.Close()
		if _, err := admin.Exec(`DROP DATABASE ` + name); err != nil {
			t.Error(err)
		}
	})
	return db
}

func migrated(t *testing.T) *sql.DB {
	db := emptyDB(t)
	if err := Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	return db
}

func exec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func count(t *testing.T, db *sql.DB, q string, args ...any) (n int) {
	t.Helper()
	if err := db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

// Every replica migrates when it starts, and a rollout starts them together.
func TestReplicasMigrateTogether(t *testing.T) {
	for range 3 {
		db := emptyDB(t)
		errs := make(chan error, 6)
		for range cap(errs) {
			go func() { errs <- Migrate(context.Background(), db) }()
		}
		for range cap(errs) {
			if err := <-errs; err != nil {
				t.Error(err)
			}
		}
		if n := count(t, db, `SELECT count(*) FROM pg_locks l JOIN pg_database d ON d.oid = l.database
			WHERE l.locktype = 'advisory' AND d.datname = current_database()`); n != 0 {
			t.Errorf("%d advisory locks left", n)
		}
	}
}

// Somebody reads the table for a long time, a dump for example. A new replica must
// not queue up behind it: every later read would then wait behind the replica.
func TestMigrateDoesNotHoldUpReaders(t *testing.T) {
	db := migrated(t)
	long, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer long.Rollback()
	if _, err := long.Exec(`SELECT count(*) FROM cards`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := Migrate(ctx, db); !pgerr.LockTimeout(err) {
		t.Fatalf("%v, want a lock timeout", err)
	}
	if _, err := db.ExecContext(ctx, `SELECT count(*) FROM cards`); err != nil {
		t.Errorf("another reader: %v", err)
	}
	long.Rollback()
	if err := Migrate(t.Context(), db); err != nil {
		t.Errorf("the next try: %v", err)
	}
	db.SetMaxOpenConns(1) // the connection that Migrate has given back
	var left string
	if err := db.QueryRow(`SHOW lock_timeout`).Scan(&left); err != nil || left != "0" {
		t.Errorf("lock_timeout stays at %s, %v", left, err)
	}
}

// An upgrade of a database with data in it. Rows of cards that were deleted
// before the foreign keys existed go once; everything that has a card stays.
func TestMigrateRemovesOrphans(t *testing.T) {
	db := migrated(t)
	// Back to the schema before the foreign keys.
	exec(t, db, `ALTER TABLE leads DROP CONSTRAINT leads_card_fk`)
	exec(t, db, `ALTER TABLE scan_events DROP CONSTRAINT scan_events_card_fk`)
	exec(t, db, `ALTER TABLE wallet_registrations DROP COLUMN slug`)
	exec(t, db, `DROP TABLE photo_deletions`)
	exec(t, db, `INSERT INTO cards (slug, name) VALUES ('kept2345', 'Kept')`)
	for _, slug := range []string{"kept2345", "gone2345"} {
		exec(t, db, `INSERT INTO leads (target_slug, from_email) VALUES ($1, 'a@example.com')`, slug)
		exec(t, db, `INSERT INTO scan_events (target_slug, kind) VALUES ($1, 'vcf')`, slug)
		exec(t, db, `INSERT INTO wallet_registrations (pass_type_id, serial_number, device_id, push_token) VALUES ('p', $1, 'd', 't')`, slug+"-online")
	}
	for range 2 {
		if err := Migrate(context.Background(), db); err != nil {
			t.Fatal(err)
		}
		for table, column := range map[string]string{"leads": "target_slug", "scan_events": "target_slug", "wallet_registrations": "slug"} {
			gone := count(t, db, `SELECT count(*) FROM `+table+` WHERE `+column+` = 'gone2345'`)
			kept := count(t, db, `SELECT count(*) FROM `+table+` WHERE `+column+` = 'kept2345'`)
			if gone != 0 || kept != 1 {
				t.Errorf("%s: %d orphans, %d rows of the existing card", table, gone, kept)
			}
		}
	}
}

// An old replica deletes a card while the new one removes the orphans: the
// clean-up has to wait for it, or a lead without a card refuses the new key.
func TestCleanUpWaitsForACardBeingDeleted(t *testing.T) {
	db := migrated(t)
	exec(t, db, `ALTER TABLE leads DROP CONSTRAINT leads_card_fk`)
	exec(t, db, `INSERT INTO cards (slug, name) VALUES ('kept2345', 'Kept'), ('gone2345', 'Gone')`)
	exec(t, db, `INSERT INTO leads (target_slug, from_email) VALUES ('kept2345', 'a'), ('gone2345', 'a')`)
	old, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer old.Rollback()
	if _, err := old.Exec(`DELETE FROM cards WHERE slug = 'gone2345'`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := db.Exec(belongsToCard("leads", "target_slug"))
		done <- err
	}()
	for range 1000 { // until it waits
		if count(t, db, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := old.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, `SELECT count(*) FROM leads`); n != 1 {
		t.Errorf("%d leads, want the one of the living card", n)
	}
}

// The images of a deleted card are public under its slug until they are gone.
func TestSlugIsNotReusedWhileItsImagesExist(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	r := NewRepo(db)
	next := []string{}
	r.newSlug = func() string { s := next[0]; next = next[1:]; return s }
	owner := Caller{DeviceID: "d"}

	next = []string{"aaaa2222"}
	first := &Card{Name: "First", DeviceID: "d"}
	if err := r.Create(ctx, first); err != nil {
		t.Fatal(err)
	}
	next = []string{"aaaa2222", "bbbb2222"}
	second := &Card{Name: "Second", DeviceID: "d"}
	if err := r.Create(ctx, second); err != nil || second.Slug != "bbbb2222" {
		t.Fatalf("slug of a living card: %q, %v", second.Slug, err)
	}
	if err := r.Delete(ctx, first.ID, owner); err != nil {
		t.Fatal(err)
	}
	next = []string{"aaaa2222", "cccc2222"}
	third := &Card{Name: "Third", DeviceID: "d"}
	if err := r.Create(ctx, third); err != nil || third.Slug != "cccc2222" {
		t.Fatalf("slug of a deleted card with images: %q, %v", third.Slug, err)
	}
	next = []string{"aaaa2222", "aaaa2222", "aaaa2222", "aaaa2222", "aaaa2222"}
	if err := r.Create(ctx, &Card{Name: "Unlucky", DeviceID: "d"}); !errors.Is(err, errSlugTaken) {
		t.Fatalf("only taken slugs: %v", err)
	}
	exec(t, db, `DELETE FROM photo_deletions`)
	next = []string{"aaaa2222"}
	if err := r.Create(ctx, &Card{Name: "Fourth", DeviceID: "d"}); err != nil {
		t.Fatalf("after storage confirmed: %v", err)
	}

	// The slug is drawn while the deletion is still open: the insert waits
	// for it and must then see the images that are left.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`WITH gone AS (DELETE FROM cards WHERE slug = 'aaaa2222' RETURNING slug)` + queueGonePhotos); err != nil {
		t.Fatal(err)
	}
	next = []string{"aaaa2222", "dddd2222"}
	fifth := &Card{Name: "Fifth", DeviceID: "d"}
	done := make(chan error, 1)
	go func() { done <- r.Create(ctx, fifth) }()
	time.Sleep(200 * time.Millisecond)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil || fifth.Slug != "dddd2222" {
		t.Fatalf("slug of a card being deleted: %q, %v", fifth.Slug, err)
	}
}

func TestCreateForAMissingAccount(t *testing.T) {
	r := NewRepo(migrated(t))
	const nobody = "00000000-0000-0000-0000-000000000000"
	ctx := context.Background()
	if err := r.Create(ctx, &Card{Name: "Ghost", DeviceID: "d", UserID: nobody}); !errors.Is(err, ErrNoAccount) {
		t.Errorf("create: %v", err)
	}
	if err := r.Create(ctx, &Card{Name: "Ada", DeviceID: "d"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.AttachToUser(ctx, "d", nobody); !errors.Is(err, ErrNoAccount) {
		t.Errorf("claim: %v", err)
	}
	if _, err := r.ResolveConflict(ctx, nobody, "x", "both", &Card{Name: "Ghost"}); !errors.Is(err, ErrNoAccount) {
		t.Errorf("merge: %v", err)
	}
	if n := count(t, r.db, `SELECT count(*) FROM cards`); n != 1 {
		t.Errorf("%d cards", n)
	}
}

// The merge writes by id; the owner has to be part of that same statement.
func TestUpdateChecksTheOwner(t *testing.T) {
	db := migrated(t)
	r := NewRepo(db)
	ctx := context.Background()
	var owner, other string
	for name, id := range map[string]*string{"owner": &owner, "other": &other} {
		if err := db.QueryRow(`INSERT INTO users (linkedin_sub) VALUES ($1) RETURNING id`, name).Scan(id); err != nil {
			t.Fatal(err)
		}
	}
	c := &Card{Name: "Ada", UserID: owner}
	if err := r.Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.Name = "Mallory"
	if err := r.Update(ctx, c, other); !errors.Is(err, ErrForbidden) {
		t.Errorf("another user: %v", err)
	}
	if n := count(t, db, `SELECT count(*) FROM cards WHERE name = 'Ada'`); n != 1 {
		t.Error("the card was overwritten")
	}
	if err := r.Update(ctx, c, owner); err != nil {
		t.Errorf("owner: %v", err)
	}
}

// Two replicas share the work: nothing is done twice, nothing is left.
func TestTwoReplicasCleanPhotos(t *testing.T) {
	db := migrated(t)
	const n = 60
	exec(t, db, `INSERT INTO photo_deletions (slug) SELECT 'slug' || g FROM generate_series(1, $1) g`, n)
	key := assertion.DerivePhotoKey([]byte("secret"))
	var mu sync.Mutex
	seen := map[string]int{}
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slug := strings.TrimPrefix(r.URL.Path, "/p/")
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if err := assertion.VerifyPhotoDelete(key, tok, slug, time.Now()); err != nil || r.Method != http.MethodDelete {
			t.Errorf("%s %s: %v", r.Method, slug, err)
		}
		mu.Lock()
		seen[slug]++
		mu.Unlock()
		time.Sleep(time.Millisecond)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer cdn.Close()
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			(&PhotoCleaner{DB: db, PhotoCDN: cdn.URL, Key: key}).CleanDue(context.Background())
		}()
	}
	wg.Wait()
	if len(seen) != n {
		t.Errorf("%d of %d slugs handled", len(seen), n)
	}
	for slug, times := range seen {
		if times != 1 {
			t.Errorf("%s handled %d times", slug, times)
		}
	}
	if left := count(t, db, `SELECT count(*) FROM photo_deletions`); left != 0 {
		t.Errorf("%d rows left", left)
	}
}

// Only a confirmed deletion ends the retries; everything else backs off.
func TestPhotoCleanerBacksOff(t *testing.T) {
	db := migrated(t)
	exec(t, db, `INSERT INTO photo_deletions (slug) VALUES ('aaaa2222')`)
	status := http.StatusBadGateway
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
	defer cdn.Close()
	p := &PhotoCleaner{DB: db, PhotoCDN: cdn.URL, Key: []byte("key")}
	for attempt, wait := range []struct {
		status   int
		min, max float64 // seconds until the next try
	}{
		{502, 30, 60}, {404, 60, 120}, {403, 120, 240}, {200, 240, 480}, {500, 480, 960},
		{502, 960, 1920}, {502, 1800, 3600}, {502, 1800, 3600}, {502, 1800, 3600},
	} {
		status = wait.status
		p.CleanDue(context.Background())
		var attempts int
		var next float64
		if err := db.QueryRow(`SELECT attempts, extract(epoch FROM next_try_at - now())::float8 FROM photo_deletions`).Scan(&attempts, &next); err != nil {
			t.Fatalf("HTTP %d ended the retries: %v", wait.status, err)
		}
		if attempts != attempt+1 || next < wait.min-5 || next > wait.max {
			t.Errorf("attempt %d: %d tries, next in %.0f s, want %.0f to %.0f", attempt+1, attempts, next, wait.min, wait.max)
		}
		p.CleanDue(context.Background()) // not due: no further attempt
		if n := count(t, db, `SELECT attempts FROM photo_deletions`); n != attempts {
			t.Errorf("tried again before the wait was over")
		}
		exec(t, db, `UPDATE photo_deletions SET next_try_at = now()`)
	}
	status = http.StatusNoContent
	p.CleanDue(context.Background())
	if n := count(t, db, `SELECT count(*) FROM photo_deletions`); n != 0 {
		t.Error("confirmed, but still queued")
	}
}
