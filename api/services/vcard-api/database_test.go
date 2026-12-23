package main

import (
	"context"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// bind writes the files of a database binding; more replaces or, with nil,
// leaves out some of them.
func bind(t *testing.T, more map[string]*string) string {
	t.Helper()
	dir := t.TempDir()
	content := map[string]string{
		"host": "db.example", "port": "5432", "database": "cards", "username": "vcard",
		"password": "plain", "sslmode": "require", "ca.crt": "", "type": "postgresql", "provider": "test",
	}
	for name, v := range content {
		if other, given := more[name]; given {
			if other == nil {
				continue
			}
			v = *other
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func ptr(s string) *string { return &s }

// What the driver understands counts, not how the address looks.
func TestAddressFromFiles(t *testing.T) {
	for _, password := range []string{"p@ss/w:rd?x=1#y%41+z &", "@", "/", " leading and trailing ", "ünï"} {
		address, err := boundDatabase(bind(t, map[string]*string{
			"password": ptr(password + "\n"), "username": ptr("v@card/x"), "database": ptr("cards?1"), "port": ptr("6432\n"),
		}))
		if err != nil {
			t.Fatal(err)
		}
		c, err := pgx.ParseConfig(address)
		if err != nil {
			t.Fatalf("%q: %v", password, err)
		}
		if c.Password != password || c.User != "v@card/x" || c.Database != "cards?1" || c.Host != "db.example" || c.Port != 6432 {
			t.Errorf("%q became %q, user %q, database %q, %s:%d", password, c.Password, c.User, c.Database, c.Host, c.Port)
		}
		if c.TLSConfig == nil || len(c.Fallbacks) != 0 {
			t.Error("sslmode require is not what the driver does")
		}
	}
}

func TestAuthorityOfTheDatabase(t *testing.T) {
	srv := httptest.NewTLSServer(nil)
	defer srv.Close()
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	for name, c := range map[string]struct {
		file *string
		want bool
	}{"empty": {ptr(""), false}, "a line break": {ptr("\n"), false}, "no file": {nil, false}, "a certificate": {&ca, true}} {
		address, err := boundDatabase(bind(t, map[string]*string{"ca.crt": c.file}))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		cfg, err := pgx.ParseConfig(address)
		if err != nil {
			t.Fatalf("%s: the driver refuses it: %v", name, err)
		}
		if got := cfg.TLSConfig.RootCAs != nil; got != c.want {
			t.Errorf("%s: authority given to the driver: %v", name, got)
		}
	}
}

func TestWrongFilesAreNamed(t *testing.T) {
	const content = "secret-content"
	for name, v := range map[string]*string{
		"host": nil, "port": ptr(content), "database": ptr(""), "username": nil, "password": ptr("\n"),
		"sslmode": ptr(content), "ca.crt": ptr(content),
	} {
		t.Setenv("DB_BINDING_DIR", bind(t, map[string]*string{name: v}))
		_, bound, err := databaseAddress()
		if !bound || err == nil || !strings.Contains(err.Error(), filepath.Join(os.Getenv("DB_BINDING_DIR"), name)) || strings.Contains(err.Error(), content) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestWhichDatabase(t *testing.T) {
	const older = "postgres://older.example/cards"
	for name, c := range map[string]struct {
		dir, older, strict string
		want               string // part of the address
		bound, fails       bool
	}{
		"none":                       {},
		"today's variable":           {older: older, want: older},
		"the files go first":         {dir: bind(t, nil), older: older, want: "db.example", bound: true},
		"strict with files":          {dir: bind(t, nil), strict: "1", want: "db.example", bound: true},
		"strict without":             {older: older, strict: "1", fails: true},
		"a folder that is not there": {dir: "/does/not/exist", older: older, bound: true, fails: true},
	} {
		t.Setenv("DB_BINDING_DIR", c.dir)
		t.Setenv("DATABASE_URL", c.older)
		t.Setenv("VCARD_STRICT", c.strict)
		got, bound, err := databaseAddress()
		if (err != nil) != c.fails || bound != c.bound || !strings.Contains(got, c.want) || (c.want == "") != (got == "") {
			t.Errorf("%s: %q, %v, %v", name, got, bound, err)
		}
	}
}

func TestPausesGrow(t *testing.T) {
	quiet(t)
	synctest.Test(t, func(t *testing.T) {
		var at []time.Time
		ok := retry(t.Context(), "test", func(context.Context) error {
			if at = append(at, time.Now()); len(at) < 12 {
				return errors.New("down")
			}
			return nil
		})
		if !ok || len(at) != 12 {
			t.Fatalf("%v after %d tries", ok, len(at))
		}
		full, different := firstPause, false
		for i := 1; i < len(at); i++ {
			got := at[i].Sub(at[i-1])
			if got < full/2 || got >= full {
				t.Errorf("pause %d: %v, want half to all of %v", i, got, full)
			}
			different = different || got != full/2
			full = min(2*full, maxPause)
		}
		if !different {
			t.Error("no part of the pauses is random")
		}

		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		start := time.Now()
		if retry(ctx, "test", func(context.Context) error { return errors.New("down") }) || time.Since(start) != time.Minute {
			t.Errorf("went on for %v after the end", time.Since(start)-time.Minute)
		}
	})
}

// The database comes up after us. Nothing restarts, nobody is let in early.
func TestWaitsForItsDatabase(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	real, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	// An address where nothing listens yet.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	here := l.Addr().(*net.TCPAddr)
	l.Close()

	password := real.Password
	if password == "" {
		password = "not/looked@at"
	}
	t.Setenv("DB_BINDING_DIR", bind(t, map[string]*string{
		"host": ptr("127.0.0.1"), "port": ptr(strconv.Itoa(here.Port)), "database": &real.Database,
		"username": &real.User, "password": &password, "sslmode": ptr("disable"),
	}))
	address, _, err := databaseAddress()
	if err != nil {
		t.Fatal(err)
	}
	db, err := openDB(address)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	door := &gate{db: db}
	mux := http.NewServeMux()
	for _, p := range []string{"GET /healthz", "POST /v1/cards"} {
		mux.HandleFunc(p, func(http.ResponseWriter, *http.Request) {})
	}
	mux.HandleFunc("GET /readyz", door.readyz)
	ask := func(method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		door.wrap(mux).ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		return rec
	}
	done := make(chan bool, 1)
	go func() { done <- door.await(t.Context()) }()

	time.Sleep(700 * time.Millisecond) // longer than the first pause
	if a, b, c := ask("GET", "/healthz"), ask("GET", "/readyz"), ask("POST", "/v1/cards"); a.Code != 200 || b.Code != 503 || c.Code != 503 || c.Header().Get("Retry-After") == "" {
		t.Errorf("database down: healthz %d, readyz %d, a request %d", a.Code, b.Code, c.Code)
	}

	l, err = net.Listen("tcp", here.String())
	if err != nil {
		t.Skipf("the port was taken meanwhile: %v", err)
	}
	defer l.Close()
	go forward(l, real)
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("gave up")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("does not notice that the database is up")
	}
	if a, b := ask("GET", "/readyz"), ask("POST", "/v1/cards"); a.Code != 200 || b.Code != 200 {
		t.Errorf("database up: readyz %d, a request %d", a.Code, b.Code)
	}
	// The database answers, but nobody has made the tables yet.
	rec := httptest.NewRecorder()
	(&gate{db: db}).readyz(rec, httptest.NewRequest("GET", "/readyz", nil))
	if rec.Code != 503 {
		t.Errorf("ready before the tables are there: %d", rec.Code)
	}
	if _, err := db.Exec(`SELECT 1 FROM cards LIMIT 1`); err != nil {
		t.Errorf("ready without tables: %v", err)
	}
}

// forward lets connections through to the real database.
func forward(l net.Listener, to *pgx.ConnConfig) {
	network, address := pgconn.NetworkAddress(to.Host, to.Port)
	for {
		in, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer in.Close()
			out, err := net.Dial(network, address)
			if err != nil {
				return
			}
			defer out.Close()
			go func() { _, _ = io.Copy(out, in) }()
			_, _ = io.Copy(in, out)
		}()
	}
}

func quiet(t *testing.T) {
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
}
