package cards

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// migrateLock is the advisory lock that lets one replica migrate at a time.
const migrateLock = 7_283_640_119

// Migrate creates the schema on first startup. Idempotent — uses
// IF NOT EXISTS so a v1 cluster can boot repeatedly without a separate
// migration runner. v1.1 will move to a real migration tool (golang-migrate).
//
// IF NOT EXISTS alone is not safe when two replicas start together: both see
// that a table is missing and the slower one fails. So the second waits here
// until the first is done. The lock lives in a transaction of its own, which
// frees it on every way out, a lost connection included.
func Migrate(ctx context.Context, db *sql.DB) error {
	lock, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("migrate: lock: %w", err)
	}
	defer lock.Rollback()
	if _, err := lock.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, migrateLock); err != nil {
		return fmt.Errorf("migrate: lock: %w", err)
	}

	stmts := []string{
		`CREATE EXTENSION IF NOT EXISTS pgcrypto`,
		`CREATE TABLE IF NOT EXISTS cards (
			id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			slug         TEXT UNIQUE NOT NULL,
			label        TEXT NOT NULL DEFAULT 'Work',
			name         TEXT NOT NULL,
			title        TEXT,
			company      TEXT,
			emails       JSONB NOT NULL DEFAULT '[]'::jsonb,
			phones       JSONB NOT NULL DEFAULT '[]'::jsonb,
			socials      JSONB NOT NULL DEFAULT '[]'::jsonb,
			photo_url    TEXT,
			template     TEXT NOT NULL DEFAULT 'mono',
			custom_color TEXT,
			device_id    TEXT,
			created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
			updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
		)`,
		`CREATE INDEX IF NOT EXISTS cards_device_idx ON cards(device_id)`,
		`ALTER TABLE cards ADD COLUMN IF NOT EXISTS wallet_style TEXT`,
		`ALTER TABLE cards ADD COLUMN IF NOT EXISTS brand_logo_url TEXT`,
		// Optional Apple-Sign-In account ownership. user_id NULL = the
		// card is anonymous, device-bound (legacy & first-launch path).
		// user_id SET = the card syncs across all the user's devices.
		`CREATE TABLE IF NOT EXISTS users (
			id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			apple_sub   TEXT UNIQUE NOT NULL,
			name        TEXT,
			email       TEXT,
			created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
		)`,
		`ALTER TABLE cards ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE SET NULL`,
		`CREATE INDEX IF NOT EXISTS cards_user_idx ON cards(user_id)`,
		// "scans" — the rolodex. One row per scan event by a Dynolabs user.
		// scanner_user_id NULL when the scanner is anonymous (mobile keeps
		// the row locally only). target_slug is the public slug of the
		// scanned card — owner is found via cards.slug lookup.
		// notes / tags / location / event_name / scanned_at all per-scan.
		`CREATE TABLE IF NOT EXISTS scans (
			id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			scanner_user_id UUID REFERENCES users(id) ON DELETE CASCADE,
			target_slug     TEXT NOT NULL,
			notes           TEXT,
			tags            JSONB NOT NULL DEFAULT '[]'::jsonb,
			lat             DOUBLE PRECISION,
			lon             DOUBLE PRECISION,
			place_name      TEXT,
			event_name      TEXT,
			scanned_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
			created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
			updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
		)`,
		`CREATE INDEX IF NOT EXISTS scans_scanner_idx ON scans(scanner_user_id, scanned_at DESC)`,
		`CREATE INDEX IF NOT EXISTS scans_target_idx ON scans(target_slug, scanned_at DESC)`,
		// "leads" — visitors to dynolabs.io/c/<slug> who used the
		// "request callback" form. Belongs to the card OWNER via the
		// slug lookup (cards.slug → cards.user_id).
		`CREATE TABLE IF NOT EXISTS leads (
			id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			target_slug  TEXT NOT NULL,
			from_name    TEXT,
			from_email   TEXT,
			from_phone   TEXT,
			message      TEXT,
			created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
		)`,
		`CREATE INDEX IF NOT EXISTS leads_target_idx ON leads(target_slug, created_at DESC)`,
		// "scan_events" — anonymous fact table: every hit on /v/<slug>
		// or web profile page view counts here. Used for Inbox reach
		// analytics. Lightweight: ip_geo (city), ua_family, no PII.
		`CREATE TABLE IF NOT EXISTS scan_events (
			id          BIGSERIAL PRIMARY KEY,
			target_slug TEXT NOT NULL,
			kind        TEXT NOT NULL,  -- 'vcf' | 'profile' | 'pkpass'
			city        TEXT,
			country     TEXT,
			ua_family   TEXT,
			occurred_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`,
		`CREATE INDEX IF NOT EXISTS scan_events_target_idx ON scan_events(target_slug, occurred_at DESC)`,
		// Reveal mode: opt-in flag on a scan. When true, the scanner has
		// chosen to disclose their identity (Dynolabs user_id) to the
		// scanned card's owner so they show up in Inbox > Connections.
		`ALTER TABLE scans ADD COLUMN IF NOT EXISTS reveal BOOLEAN NOT NULL DEFAULT FALSE`,
		// Block list — a card owner can hide a specific scanner_user_id
		// from their inbox. The scanner still has their rolodex entry;
		// the owner just doesn't see them.
		`CREATE TABLE IF NOT EXISTS blocks (
			owner_user_id   UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			blocked_user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
			PRIMARY KEY (owner_user_id, blocked_user_id)
		)`,
		// Apple Wallet pass-registrations for push-update web-service.
		// One row per (device, pass-serial). pushToken used to send APNs.
		`CREATE TABLE IF NOT EXISTS wallet_registrations (
			pass_type_id    TEXT NOT NULL,
			serial_number   TEXT NOT NULL,
			device_id       TEXT NOT NULL,
			push_token      TEXT NOT NULL,
			created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
			updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
			PRIMARY KEY (pass_type_id, serial_number, device_id)
		)`,
		`CREATE INDEX IF NOT EXISTS wallet_reg_serial_idx ON wallet_registrations(serial_number)`,
		// LinkedIn identity alongside Apple. A user can sign in with
		// either provider; they may eventually link both. apple_sub is
		// already UNIQUE NOT NULL — relax to allow NULL so LinkedIn-only
		// users exist, and add linkedin_sub UNIQUE.
		`ALTER TABLE users ALTER COLUMN apple_sub DROP NOT NULL`,
		`ALTER TABLE users ADD COLUMN IF NOT EXISTS linkedin_sub TEXT`,
		`CREATE UNIQUE INDEX IF NOT EXISTS users_linkedin_sub_uniq ON users(linkedin_sub) WHERE linkedin_sub IS NOT NULL`,
		`ALTER TABLE users ADD COLUMN IF NOT EXISTS photo_url TEXT`,
		// LinkedIn URL slug (the "satyanadella" in linkedin.com/in/satyanadella).
		// Captured by linkedin-oauth's OIDC userinfo / profile-URL parse and
		// persisted here so vcard-api can fall back to LinkedIn-via-iogrid
		// enrichment when Apollo returns empty title/company for the user's
		// own email. Optional — many LinkedIn apps' OIDC payloads omit the
		// slug; downstream enrichment no-ops gracefully when empty.
		`ALTER TABLE users ADD COLUMN IF NOT EXISTS linkedin_vanity TEXT`,
		// What is stored about a card goes with the card, and nothing can be
		// stored for a card that does not exist.
		belongsToCard("leads", "target_slug"),
		belongsToCard("scan_events", "target_slug"),
		// A pass serial is "<slug>-<mode>".
		`ALTER TABLE wallet_registrations ADD COLUMN IF NOT EXISTS slug TEXT
			GENERATED ALWAYS AS (split_part(serial_number, '-', 1)) STORED`,
		`CREATE INDEX IF NOT EXISTS wallet_reg_slug_idx ON wallet_registrations(slug)`,
		belongsToCard("wallet_registrations", "slug"),
		// Images that no card shows and storage has not confirmed as gone; see
		// PhotoCleaner.
		`CREATE TABLE IF NOT EXISTS photo_deletions (
			slug        TEXT PRIMARY KEY,
			attempts    INT NOT NULL DEFAULT 0,
			next_try_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
		)`,
		`CREATE INDEX IF NOT EXISTS photo_deletions_due_idx ON photo_deletions(next_try_at)`,
		// What card owners have reported from their Inbox, see package reports. A
		// copy, because whoever wrote it may remove the original. It goes with
		// either account: the one that reported it and the one it is about.
		`CREATE TABLE IF NOT EXISTS reports (
			id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			kind             TEXT NOT NULL,  -- 'lead' | 'connection'
			source_id        UUID NOT NULL,  -- the row in leads or scans, which may be gone
			reporter_user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			reported_user_id UUID REFERENCES users(id) ON DELETE CASCADE,  -- NULL for a lead
			content          JSONB NOT NULL,
			created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
			UNIQUE (reporter_user_id, source_id)
		)`,
		// The app no longer shows such a logo and leaves it to us to clear it.
		`UPDATE cards SET brand_logo_url = NULL WHERE brand_logo_url LIKE '` + deadLogos + `%'`,
	}
	// A statement that waits for a long read of a table holds up every read that
	// comes after it. So it gives up soon, and the caller tries again.
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `SET lock_timeout = '`+lockWait+`'`); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		conn.ExecContext(ctx, `RESET lock_timeout`)
	}()
	for _, s := range stmts {
		if _, err := conn.ExecContext(ctx, s); err != nil {
			return fmt.Errorf("migrate: %q: %w", firstLine(s), err)
		}
	}
	return nil
}

// belongsToCard ties a table to cards.slug with ON DELETE CASCADE. Until
// December 2026 there was no such key, so rows of deleted cards stayed
// behind: they are removed once, when the key is added. cards is locked too, or
// an old replica could delete a card in between and leave rows the key refuses.
func belongsToCard(table, column string) string {
	return fmt.Sprintf(`DO $$ BEGIN
		IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = '%[1]s_card_fk' AND conrelid = '%[1]s'::regclass) THEN
			LOCK TABLE cards, %[1]s IN SHARE ROW EXCLUSIVE MODE;
			DELETE FROM %[1]s t WHERE NOT EXISTS (SELECT 1 FROM cards c WHERE c.slug = t.%[2]s);
			ALTER TABLE %[1]s ADD CONSTRAINT %[1]s_card_fk
				FOREIGN KEY (%[2]s) REFERENCES cards(slug) ON DELETE CASCADE;
		END IF;
	END $$`, table, column)
}

func firstLine(s string) string {
	for i, c := range s {
		if c == '\n' || c == '\r' {
			return s[:i]
		}
		if i > 60 {
			return s[:60] + "..."
		}
	}
	return s
}
