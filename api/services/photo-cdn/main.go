// photo-cdn: serves and accepts profile photos for Dynolabs vCards.
//
// Reads are public. Uploads and deletes are for the card's owner only: the
// slug is printed on every shared card, so it proves nothing. We forward the
// caller's credentials to vcard-api, which owns the ownership rule. vcard-api
// itself deletes images that no card shows any more the same way: it signs the
// request and recognises its signature when we ask. No secret is needed here.

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dynolabs-io/api/shared/health"
	"github.com/dynolabs-io/api/shared/limit"
	"github.com/minio/minio-go/v7"
)

var version = "dev"

const maxPhotoSize = 8 * 1024 * 1024 // 8 MiB

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	perMinute, err := limit.FromEnv()
	if err != nil {
		slog.Error("photo-cdn does not start", "err", err)
		os.Exit(1)
	}
	photos, endpoint, ours, err := openStore()
	if err != nil {
		slog.Error("photo-cdn does not start", "err", err)
		os.Exit(1)
	}
	if ours {
		photos.makeBucket()
	}

	mux := newMux(photos,
		ownerCheck(getenv("VCARD_API_URL", "http://vcard-api.dynolabs.svc")),
		getenv("PUBLIC_BASE_URL", "https://cdn.dynolabs.io"),
		limit.New("POST /p/{slug}", perMinute))

	addr := getenv("LISTEN_ADDR", ":8080")
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		slog.Info("photo-cdn listening", "addr", addr, "version", version, "bucket", photos.bucket, "endpoint", endpoint)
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
}

// errNoPhoto means storage answered and has no such object.
var errNoPhoto = errors.New("photo not found")

type store interface {
	Put(ctx context.Context, key, contentType string, body []byte) error
	Get(ctx context.Context, key string) (body io.ReadCloser, contentType string, size int64, err error)
	Delete(ctx context.Context, key string) error
	Ready(ctx context.Context) error
}

type minioStore struct {
	mc     *minio.Client
	bucket string
}

// makeBucket ensures the bucket exists. The MinIO admin we mounted has full
// access.
func (s minioStore) makeBucket() {
	bctx, bcancel := context.WithTimeout(context.Background(), 10*time.Second)
	exists, err := s.mc.BucketExists(bctx, s.bucket)
	bcancel()
	if err != nil {
		slog.Warn("bucket-exists check failed (will retry on first request)", "err", err)
	} else if !exists {
		mctx, mcancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := s.mc.MakeBucket(mctx, s.bucket, minio.MakeBucketOptions{}); err != nil {
			slog.Warn("create bucket failed", "bucket", s.bucket, "err", err)
		} else {
			slog.Info("bucket created", "bucket", s.bucket)
		}
		mcancel()
	}
}

func (s minioStore) Put(ctx context.Context, key, contentType string, body []byte) error {
	_, err := s.mc.PutObject(ctx, s.bucket, key, bytes.NewReader(body), int64(len(body)),
		minio.PutObjectOptions{ContentType: contentType, CacheControl: "public, max-age=86400"})
	return err
}

func (s minioStore) Get(ctx context.Context, key string) (io.ReadCloser, string, int64, error) {
	obj, err := s.mc.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, "", 0, err
	}
	stat, err := obj.Stat()
	if err != nil {
		obj.Close()
		if minio.ToErrorResponse(err).Code == "NoSuchKey" {
			err = errNoPhoto
		}
		return nil, "", 0, err
	}
	return obj, stat.ContentType, stat.Size, nil
}

// Delete succeeds when the object is already gone, as S3 does.
func (s minioStore) Delete(ctx context.Context, key string) error {
	return s.mc.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{})
}

// Ready asks for the bucket: the store answers, knows us and has it.
func (s minioStore) Ready(ctx context.Context) error {
	ok, err := s.mc.BucketExists(ctx, s.bucket)
	if err == nil && !ok {
		err = fmt.Errorf("no bucket %q", s.bucket)
	}
	return err
}

const (
	readyFor     = 5 * time.Second
	readyTimeout = 800 * time.Millisecond // a kubelet waits one second
)

// readiness reports whether the store answers. Everything we serve needs it, so
// an unready pod only takes requests away that would fail. vcard-api does not
// depend on us: a card is deleted all the same, and its images stay queued
// until we confirm. The route is public, so an answer counts for readyFor.
func readiness(photos store) http.HandlerFunc {
	var mu sync.Mutex
	var asked time.Time
	var down error
	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if time.Since(asked) >= readyFor {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), readyTimeout)
			down = photos.Ready(ctx)
			cancel()
			asked = time.Now()
			if down != nil {
				slog.Error("storage does not answer", "err", down)
			}
		}
		ready := down == nil
		mu.Unlock()
		if !ready {
			http.Error(w, `{"ready":false,"store":"down"}`, http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ready":true}`))
	}
}

// ownerRule tells whether the caller may change the card, and whether they are
// signed in. code is the HTTP status to answer with; anything but 204 means no.
type ownerRule func(r *http.Request, slug string) (code int, signedIn bool)

// ownerCheck leaves the decision to vcard-api. For an upload it asks with POST:
// vcard-api then leaves the new image alone when it still has to remove the one
// before it.
func ownerCheck(apiBase string) ownerRule {
	client := &http.Client{Timeout: 5 * time.Second}
	return func(r *http.Request, slug string) (int, bool) {
		method := http.MethodGet
		if r.Method == http.MethodPost {
			method = http.MethodPost
		}
		req, err := http.NewRequestWithContext(r.Context(), method, apiBase+"/v1/c/"+slug+"/access", nil)
		if err != nil {
			return http.StatusBadGateway, false
		}
		for _, k := range []string{"Authorization", "X-Device-Id"} {
			if v := r.Header.Get(k); v != "" {
				req.Header.Set(k, v)
			}
		}
		res, err := client.Do(req)
		if err != nil {
			slog.Error("owner check failed", "slug", slug, "err", err)
			return http.StatusBadGateway, false
		}
		res.Body.Close()
		switch res.StatusCode {
		case http.StatusNoContent, http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound,
			http.StatusServiceUnavailable: // the image before this one is being removed right now
			return res.StatusCode, res.Header.Get(limit.SessionHeader) != ""
		}
		slog.Error("owner check failed", "slug", slug, "status", res.StatusCode)
		return http.StatusBadGateway, false
	}
}

// newMux serves the photos under publicBase, the address they have for readers.
// strangers bounds the uploads of callers who are not signed in.
func newMux(photos store, owner ownerRule, publicBase string, strangers *limit.Writes) *http.ServeMux {
	publicBase = strings.TrimRight(publicBase, "/")
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", health.Handler("photo-cdn", version))
	mux.HandleFunc("GET /readyz", readiness(photos))

	mux.HandleFunc("POST /p/{slug}", func(w http.ResponseWriter, r *http.Request) {
		slug := r.PathValue("slug")
		if !validSlug(slug) {
			http.Error(w, `{"error":"invalid slug"}`, http.StatusBadRequest)
			return
		}
		code, signedIn := owner(r, slug)
		if code != http.StatusNoContent {
			denied(w, code)
			return
		}
		if !signedIn && strangers.Refuse(w) {
			return
		}
		// Read full body up to maxPhotoSize (image upload)
		body, err := io.ReadAll(io.LimitReader(r.Body, maxPhotoSize+1))
		if err != nil {
			http.Error(w, `{"error":"read body failed"}`, http.StatusBadRequest)
			return
		}
		if len(body) > maxPhotoSize {
			http.Error(w, `{"error":"photo larger than 8 MiB"}`, http.StatusRequestEntityTooLarge)
			return
		}
		ctype := http.DetectContentType(body)
		if !strings.HasPrefix(ctype, "image/") {
			http.Error(w, fmt.Sprintf(`{"error":"not an image: %s"}`, ctype), http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		putErr := photos.Put(ctx, objectKey(slug), ctype, body)
		if putErr != nil {
			slog.Error("minio put failed", "slug", slug, "err", putErr)
		}
		// The card may have been deleted while the photo was on its way, and
		// its images with it: then nobody would ever remove this one. Asked
		// even when the caller has hung up or storage reports an error,
		// because the photo may be stored all the same.
		after, cancelAfter := context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Second)
		defer cancelAfter()
		if code, _ := owner(r.WithContext(after), slug); code == http.StatusNotFound {
			if err := photos.Delete(after, objectKey(slug)); err != nil {
				slog.Error("photo of a deleted card remains in storage", "slug", slug, "err", err)
			}
			denied(w, http.StatusNotFound)
			return
		}
		if putErr != nil {
			http.Error(w, `{"error":"upload failed"}`, http.StatusBadGateway)
			return
		}
		// Public URL for the saved object.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"url":"%s/p/%s"}`, publicBase, slug)
	})

	mux.HandleFunc("GET /p/{slug}", func(w http.ResponseWriter, r *http.Request) {
		slug := r.PathValue("slug")
		if !validSlug(slug) {
			http.Error(w, `{"error":"invalid slug"}`, http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		body, ctype, size, err := photos.Get(ctx, objectKey(slug))
		if errors.Is(err, errNoPhoto) {
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
			return
		}
		if err != nil {
			// Not a 404: the photo may well exist, we just cannot reach it.
			slog.Error("minio get failed", "slug", slug, "err", err)
			http.Error(w, `{"error":"storage unavailable"}`, http.StatusBadGateway)
			return
		}
		defer body.Close()
		w.Header().Set("Content-Type", ctype)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", size))
		_, _ = io.Copy(w, body)
	})

	// "<slug>" removes every image of a card, the profile photo and the brand
	// logo. "<slug>-photo" and "<slug>-brand" remove one: only vcard-api may ask
	// for that.
	mux.HandleFunc("DELETE /p/{slug}", func(w http.ResponseWriter, r *http.Request) {
		slug := r.PathValue("slug")
		card, one, _ := strings.Cut(slug, "-")
		images, ok := map[string][]string{"": {card, card + "-brand"}, "photo": {card}, "brand": {card + "-brand"}}[one]
		if !ok || !validSlug(card) {
			http.Error(w, `{"error":"invalid slug"}`, http.StatusBadRequest)
			return
		}
		if code, _ := owner(r, slug); code != http.StatusNoContent {
			denied(w, code)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		for _, s := range images {
			if err := photos.Delete(ctx, objectKey(s)); err != nil {
				slog.Error("minio delete failed", "slug", s, "err", err)
				http.Error(w, `{"error":"delete failed"}`, http.StatusBadGateway)
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

func denied(w http.ResponseWriter, code int) {
	msg := map[int]string{
		http.StatusBadRequest: "request not accepted",
		http.StatusForbidden:  "card not owned by caller",
		http.StatusNotFound:   "no such card",

		http.StatusServiceUnavailable: "busy, try again",
	}[code]
	if msg == "" {
		msg = "owner check unavailable"
	}
	http.Error(w, `{"error":"`+msg+`"}`, code)
}

// we standardize on .jpg for vCard compatibility
func objectKey(slug string) string { return slug + ".jpg" }

func validSlug(s string) bool {
	// Slugs are server-issued base32-like strings. We also accept a
	// "<slug>-brand" suffix for brand-logo uploads — same security
	// model (no traversal, no shell metachars), one optional dash.
	base := s
	if strings.HasSuffix(s, "-brand") {
		base = strings.TrimSuffix(s, "-brand")
	}
	if len(base) < 4 || len(base) > 16 {
		return false
	}
	for _, c := range base {
		if !((c >= 'a' && c <= 'z') || (c >= '2' && c <= '9')) {
			return false
		}
	}
	return true
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
