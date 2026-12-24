package main

import (
	"context"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dynolabs-io/api/services/vcard-api/cards"
	"github.com/dynolabs-io/api/shared/files"

	"github.com/jackc/pgx/v5"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// databaseAddress returns where the database is, "" when there is none.
func databaseAddress() (string, error) {
	dir := os.Getenv("DB_BINDING_DIR")
	if dir == "" {
		if files.Strict() {
			return "", errors.New("DB_BINDING_DIR is not set, and the files of the database are needed from there")
		}
		return os.Getenv("DATABASE_URL"), nil
	}
	return boundDatabase(dir)
}

// boundDatabase builds the address from the files of a database binding. An
// error names the file and not what it holds.
//
// The files are read once: a new password, user or host needs a restart. Only
// the certificate authority is read again, by the driver, for each connection.
func boundDatabase(dir string) (string, error) {
	v := map[string]string{}
	for _, name := range []string{"host", "port", "database", "username", "password", "sslmode"} {
		value, err := files.Read(dir, name)
		if err != nil {
			return "", err
		}
		v[name] = value
	}
	if _, err := strconv.ParseUint(v["port"], 10, 16); err != nil {
		return "", fmt.Errorf("file %s is not a port number", filepath.Join(dir, "port"))
	}
	if !slices.Contains([]string{"disable", "require", "verify-ca", "verify-full"}, v["sslmode"]) {
		return "", fmt.Errorf("file %s is none of disable, require, verify-ca, verify-full", filepath.Join(dir, "sslmode"))
	}
	query := url.Values{"sslmode": {v["sslmode"]}}
	// The authority may be an empty file. The driver would refuse that, and
	// with one it checks the server's certificate also for "require".
	ca, err := files.Read(dir, "ca.crt")
	if err != nil && !errors.Is(err, files.ErrMissing) {
		return "", err
	}
	if strings.TrimSpace(ca) != "" {
		path := filepath.Join(dir, "ca.crt")
		if !x509.NewCertPool().AppendCertsFromPEM([]byte(ca)) {
			return "", fmt.Errorf("file %s holds no certificate", path)
		}
		query.Set("sslrootcert", path)
	}
	return (&url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(v["username"], v["password"]), // escapes @ and /
		Host:     net.JoinHostPort(v["host"], v["port"]),
		Path:     "/" + v["database"],
		RawQuery: query.Encode(),
	}).String(), nil
}

// openDB makes the pool. The first connection is made when it is needed. An
// address that nobody can read will not get better by waiting. The driver's own
// words may show a part of the password.
func openDB(address string) (*sql.DB, error) {
	if _, err := pgx.ParseConfig(address); err != nil {
		return nil, errors.New("the address of the database cannot be read; it may hold the password, so it is not shown")
	}
	db, err := sql.Open("pgx", address)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(30 * time.Minute)
	return db, nil
}

// prepare connects and brings the tables up to date.
func prepare(ctx context.Context, db *sql.DB) error {
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		return fmt.Errorf("postgres open failed: %w", err)
	}
	migrateCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := cards.Migrate(migrateCtx, db); err != nil {
		return fmt.Errorf("migrate failed: %w", err)
	}
	return nil
}

// Between two tries to reach the database. Half of each pause is random, so
// that replicas do not knock together when it comes back.
const (
	firstPause = 500 * time.Millisecond
	maxPause   = 30 * time.Second
)

// retry calls try until it succeeds. It returns false when ctx ends first. A few
// failures are part of every start, from the fifth on somebody should look.
func retry(ctx context.Context, what string, try func(context.Context) error) bool {
	pause, level := firstPause, slog.LevelWarn
	for tries := 1; ; tries++ {
		err := try(ctx)
		if err == nil {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		wait := pause/2 + rand.N(pause/2)
		if tries == 5 {
			level = slog.LevelError
		}
		slog.Log(ctx, level, what+" failed; will retry", "err", err, "in", wait.Round(time.Millisecond).String())
		pause = min(2*pause, maxPause)
		select {
		case <-ctx.Done():
			return false
		case <-time.After(wait):
		}
	}
}

// gate keeps requests away from a database that has never answered yet, or
// whose tables are not there yet. Only liveness gets through: a restart does
// not bring a database up.
type gate struct {
	db   *sql.DB // nil without persistence
	open atomic.Bool
}

// await prepares the database, however long that takes, and opens the gate. It
// returns false when ctx ends first. The database may come up after us, and a
// network policy may refuse a new Pod in its first second.
func (g *gate) await(ctx context.Context) bool {
	if g.open.Load() {
		return true
	}
	if !retry(ctx, "database", func(ctx context.Context) error { return prepare(ctx, g.db) }) {
		return false
	}
	g.open.Store(true)
	slog.Info("database is ready")
	return true
}

func (g *gate) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !g.open.Load() && r.URL.Path != "/healthz" && r.URL.Path != "/readyz" {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"starting, please try again"}`))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (g *gate) readyz(w http.ResponseWriter, r *http.Request) {
	if g.db != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if !g.open.Load() || g.db.PingContext(ctx) != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"ready":false,"db":"down"}`))
			return
		}
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"ready":true}`))
}
