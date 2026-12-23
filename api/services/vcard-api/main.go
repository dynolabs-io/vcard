// vcard-api: HTTP service for cards CRUD + slug resolution.
// CAP-AP design — eventual consistency via NATS replication (Phase 6.5).
// PostgreSQL is the source-of-truth.
package main

import (
	"context"
	"crypto/rand"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/dynolabs-io/api/services/vcard-api/auth"
	"github.com/dynolabs-io/api/services/vcard-api/cards"
	"github.com/dynolabs-io/api/services/vcard-api/enrich"
	"github.com/dynolabs-io/api/services/vcard-api/leads"
	"github.com/dynolabs-io/api/services/vcard-api/scans"
	"github.com/dynolabs-io/api/services/vcard-api/selftest"
	"github.com/dynolabs-io/api/services/vcard-api/users"
	"github.com/dynolabs-io/api/services/vcard-api/wallet"
	"github.com/dynolabs-io/api/shared/assertion"
	"github.com/dynolabs-io/api/shared/files"
	"github.com/dynolabs-io/api/shared/health"
	"github.com/dynolabs-io/api/shared/limit"
)

// version is injected at link time via -ldflags "-X main.version=<sha>".
var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "self-test" {
		os.Exit(selftest.Main(os.Args[2:], os.Stdout))
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	mux := http.NewServeMux()
	mux.Handle("GET /healthz", health.Handler("vcard-api", version))

	perMinute, err := limit.FromEnv()
	if err != nil {
		refuseToStart(err)
	}
	// Postgres is wired in if there is an address for it. If absent (e.g.
	// unit-test runs of this binary), we skip wiring the cards endpoints and
	// /readyz reports DB:disabled — the pod still passes liveness.
	address, bound, err := databaseAddress()
	if err != nil {
		refuseToStart(err)
	}
	door := &gate{}
	door.open.Store(address == "")
	var handler http.Handler = mux
	var photos *cards.PhotoCleaner
	if address != "" {
		db, err := openDB(address)
		if err != nil {
			refuseToStart(err)
		}
		door.db = db
		if !bound {
			// An address in DATABASE_URL has to work at the start. A database
			// the platform makes for us may come up later, see gate.await.
			if err := prepare(ctx, db); err != nil {
				refuseToStart(err)
			}
			door.open.Store(true)
		}

		// Sign-in with Apple: optional. Bundle ID identifies the iOS
		// app; the signing value signs our own session tokens.
		// Falls back to an ephemeral secret with a warning so the pod
		// boots even before the K8s secret is wired — auth simply won't
		// survive a pod restart in that fallback.
		bundleID := getenv("APPLE_BUNDLE_ID", "io.dynolabs.vcard")
		secret, err := files.SigningValue()
		if err != nil {
			refuseToStart(err)
		}
		if secret == nil {
			secret = make([]byte, 32)
			_, _ = rand.Read(secret)
			slog.Warn("VCARD_HMAC_SECRET not set — using ephemeral secret; sessions WILL invalidate on pod restart",
				"hint", "set VCARD_HMAC_SECRET to 64 hex chars (openssl rand -hex 32)")
		}
		verifier := auth.New(bundleID, secret)
		usersRepo := users.NewRepo(db)
		cardsRepo := cards.NewRepo(db)
		handler = door.wrap(verifier.Sessions(usersRepo, limitStrangers(mux, perMinute)))
		photos = &cards.PhotoCleaner{
			DB:       db,
			PhotoCDN: getenv("PHOTO_CDN_URL", "http://photo-cdn.dynolabs.svc"),
			Key:      assertion.DerivePhotoKey(secret),
		}
		(&cards.Handlers{Repo: cardsRepo, AuthVerify: auth.UserID, PhotoKey: photos.Key}).Mount(mux)
		(&auth.Handlers{
			V: verifier, Users: usersRepo, Cards: cardsRepo,
			LinkedInKey: assertion.DeriveKey(secret),
		}).Mount(mux)
		scansRepo := scans.NewRepo(db)
		(&scans.Handlers{Repo: scansRepo, AuthVerify: auth.UserID}).Mount(mux)
		leadsRepo := leads.NewRepo(db)
		(&leads.Handlers{Repo: leadsRepo, AuthVerify: auth.UserID}).Mount(mux)
		// Apple Wallet web-service. PassBuilder is a passthrough to
		// pass-signer's /pass/apple endpoint — when iOS Wallet asks for
		// a refreshed pass we proxy the call.
		walletRepo := wallet.NewRepo(db)
		walletFiles, err := files.NewFeature("wallet updates", "WALLET_ENABLED", "wallet-updates")
		if err != nil {
			refuseToStart(err)
		}
		(&wallet.Handlers{
			Repo:        walletRepo,
			AuthToken:   getenv("WALLET_WEBSERVICE_TOKEN", ""),
			Files:       walletFiles,
			PassBuilder: wallet.PassSignerBuilder(getenv("PASS_SIGNER_URL", "http://pass-signer.dynolabs.svc")),
		}).Mount(mux)
		// LinkedIn vanity-page enrichment via the iogrid residential
		// SOCKS5+TLS proxy. The only enrichment path — Apollo was
		// removed 2026-05-21 (free tier returns empty payloads, not
		// worth the carry). Graceful-skip when any of IOGRID_API_KEY /
		// IOGRID_WORKSPACE / IOGRID_PROXY_URL is unset, when iogrid
		// has no eligible provider online, or when LinkedIn returns
		// non-200 — endpoint still 200s with an empty Result.
		(&enrich.Handlers{
			LinkedIn:   enrich.LinkedInFromEnv(),
			AuthVerify: auth.UserID,
		}).Mount(mux)
		slog.Info("postgres + cards + auth + scans + leads + wallet + enrich mounted", "bundle", bundleID)
	} else {
		slog.Warn("DATABASE_URL not set — running without persistence")
	}

	mux.HandleFunc("GET /readyz", door.readyz)

	addr := getenv("LISTEN_ADDR", ":8080")
	srv := &http.Server{
		Addr:              addr,
		Handler:           http.MaxBytesHandler(handler, 1<<20), // JSON only; photos go to photo-cdn
		ReadHeaderTimeout: 10 * time.Second,
	}

	photosDone := make(chan struct{})
	go func() {
		defer close(photosDone)
		if photos != nil && door.await(ctx) {
			photos.Run(ctx)
		}
	}()
	go func() {
		slog.Info("vcard-api listening", "addr", addr, "version", version)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("listen failed", "err", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	slog.Info("shutting down")
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
	<-photosDone
	if door.db != nil {
		_ = door.db.Close()
	}
}

func refuseToStart(err error) {
	slog.Error("vcard-api does not start", "err", err)
	os.Exit(1)
}

const scanEvents = "POST /v1/internal/scan-events"

// limitStrangers bounds the writes that need no session, each route for itself.
func limitStrangers(mux *http.ServeMux, perMinute int) http.Handler {
	limits := map[string]*limit.Writes{}
	for _, route := range []string{"POST /v1/cards", "POST /v1/leads", scanEvents} {
		limits[route] = limit.New(route, perMinute)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, route := mux.Handler(r)
		// A scan event from outside is refused by its handler. It must not use
		// up what our own services may send.
		outside := route == scanEvents && r.Header.Get("X-Forwarded-For") != ""
		if auth.UserID(r) == "" && !outside && limits[route].Refuse(w) {
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
