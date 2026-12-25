package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// build makes the services as scripts/ios-simulator.sh does.
func build(t *testing.T, linkedIn string) (bin string) {
	bin = t.TempDir()
	cmd := exec.Command("go", "build", "-ldflags", "-X main.linkedInWeb="+linkedIn+" -X main.linkedInAPI="+linkedIn,
		"-o", bin+"/", "./services/vcard-api", "./services/pass-signer", "./services/linkedin-oauth")
	cmd.Dir = "../.."
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return bin
}

// database makes an empty one: the tests of vcard-api use the given one at the same time.
func database(t *testing.T) string {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("TEST_DATABASE_URL must be set in CI")
		}
		t.Skip("TEST_DATABASE_URL not set")
	}
	db, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := "walk_" + random()[:8]
	if _, err := db.Exec(context.Background(), "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
		_ = db.Close(context.Background())
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

type scan struct {
	ID, TargetSlug, Notes, PlaceName, UpdatedAt string
	Tags                                        []string
}

type entry struct {
	ID, UserID, Name, FromName, PlaceName, Message string
	Offensive                                      bool
}

// The server's half of .maestro/20-signed-in.yaml: what the app sends there,
// from the first card to the deleted account.
func TestSignedInWalk(t *testing.T) {
	dsn := database(t)
	var gateway http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { gateway.ServeHTTP(rw, r) }))
	t.Cleanup(srv.Close)
	folder, logs := filepath.Join(t.TempDir(), "storage"), t.TempDir()
	w := &walk{base: srv.URL, storage: func() (string, error) { return folder, nil }}
	ctx, stop := context.WithCancel(context.Background())
	handler, wait, err := w.start(ctx, stop, build(t, srv.URL), logs, dsn)
	t.Cleanup(func() {
		stop()
		wait()
		if t.Failed() {
			for _, name := range []string{"vcard-api", "pass-signer", "linkedin-oauth"} {
				text, _ := os.ReadFile(filepath.Join(logs, name+".log"))
				t.Logf("%s:\n%s", name, text)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	gateway = handler

	app := w.phone()
	ok := func() {
		t.Helper()
		if app.err != nil {
			t.Fatal(app.err)
		}
	}
	// A card made before the sign-in is in the account after it.
	slug := app.makeCard("ada")
	app.signIn("ada")
	var cards []map[string]any
	app.do("GET", "/v1/cards", nil, &cards)
	ok()
	if len(cards) != 1 || cards[0]["slug"] != slug || cards[0]["userId"] == nil {
		t.Fatalf("cards of the account: %v", cards)
	}

	// What the QR code leads to, and that it is counted.
	status, text, err := app.send("GET", "/v/"+slug, nil)
	if err != nil || status != 200 || !strings.Contains(string(text), "FN:Ada Example") {
		t.Fatalf("the link of the QR code: %d %v %s", status, err, text)
	}
	var reach struct{ Totals struct{ VCF int } }
	for i := 0; i < 50 && reach.Totals.VCF == 0 && app.err == nil; i++ {
		time.Sleep(100 * time.Millisecond)
		app.do("GET", "/v1/inbox/reach?slug="+slug, nil, &reach)
	}
	if reach.Totals.VCF != 1 {
		t.Errorf("saved contacts counted: %d, %v", reach.Totals.VCF, app.err)
	}
	if status, _, _ := app.send("POST", "/v1/internal/scan-events", map[string]string{"slug": slug, "kind": "vcf"}); status != 404 {
		t.Errorf("an internal route is open: %d", status)
	}

	var ben struct{ Slug string }
	app.do("POST", "/walk/others", struct{}{}, &ben)

	// The Inbox.
	var leads, people []entry
	app.do("GET", "/v1/leads", nil, &leads)
	app.do("GET", "/v1/scans/connections", nil, &people)
	ok()
	if len(leads) != 2 || leads[0].FromName != "Eve Example" || !leads[0].Offensive || leads[1].FromName != "Dora Example" || leads[1].Offensive {
		t.Fatalf("leads: %+v", leads)
	}
	if len(people) != 2 || people[0].Offensive || people[1].Offensive {
		t.Fatalf("connections: %+v", people)
	}
	cem := people[0]
	if cem.Name != "Cem Example" {
		cem = people[1]
	}
	if cem.Name != "Cem Example" || cem.PlaceName != "Example Square" {
		t.Fatalf("connections: %+v", people)
	}
	app.do("POST", "/v1/reports", map[string]string{"kind": "lead", "id": leads[0].ID}, nil)
	app.do("DELETE", "/v1/leads/"+leads[1].ID, nil, nil)
	app.do("POST", "/v1/reports", map[string]string{"kind": "connection", "id": cem.ID}, nil)
	app.do("POST", "/v1/blocks", map[string]string{"userId": cem.UserID}, nil)
	var blocks struct{ People []entry }
	app.do("GET", "/v1/leads", nil, &leads)
	app.do("GET", "/v1/scans/connections", nil, &people)
	app.do("GET", "/v1/blocks", nil, &blocks)
	ok()
	if len(leads) != 0 || len(people) != 1 || people[0].Name != "Ben Example" || len(blocks.People) != 1 || blocks.People[0].Name != "Cem Example" {
		t.Fatalf("after report, delete and block: %+v %+v %+v", leads, people, blocks)
	}
	app.do("DELETE", "/v1/blocks/"+cem.UserID, nil, nil)
	app.do("GET", "/v1/scans/connections", nil, &people)
	ok()
	if len(people) != 2 {
		t.Fatalf("after unblock: %+v", people)
	}

	// A scanned card with notes, and an edit of it.
	var made, edited scan
	app.do("POST", "/v1/scans", map[string]any{"targetSlug": ben.Slug, "notes": "Wants 40 chairs", "tags": []string{"trade fair"},
		"placeName": "Example Hall", "reveal": false, "scannedAt": time.Now().UTC()}, &made)
	app.do("PATCH", "/v1/scans/"+made.ID, map[string]any{"notes": "Wants 50 chairs", "tags": made.Tags, "placeName": made.PlaceName},
		&edited, `If-Match: "`+made.UpdatedAt+`"`)
	ok()
	if status, _, _ := app.send("PATCH", "/v1/scans/"+made.ID, map[string]any{"notes": "old"}, `If-Match: "`+made.UpdatedAt+`"`); status != 412 {
		t.Errorf("an edit of an old copy: %d", status)
	}

	// The second phone has the card as another record. It signs in, gets the scan,
	// and its version of the card wins.
	app.do("POST", "/walk/second-phone", struct{}{}, nil)
	ok()
	var stored map[string]string
	var here []map[string]any
	file, err := os.ReadFile(filepath.Join(folder, "manifest.json"))
	if err == nil {
		err = json.Unmarshal(file, &stored)
	}
	if err == nil {
		err = json.Unmarshal([]byte(stored["cards.v1"]), &here)
	}
	if err != nil || len(here) != 1 || here[0]["slug"] != slug || here[0]["id"] == cards[0]["id"] {
		t.Fatalf("the storage of the second phone: %v %s", err, file)
	}
	app = w.phone()
	app.signIn("ada")
	var scans []scan
	app.do("GET", "/v1/scans", nil, &scans)
	delete(here[0], "createdAt") // cardJSON in lib/api.ts leaves both out
	delete(here[0], "updatedAt")
	var merged struct{ Resolved, UserCards []map[string]any }
	app.do("POST", "/v1/cards/claim", map[string]any{"deviceId": app.device,
		"conflicts": []any{map[string]any{"slug": slug, "winner": "local", "local": here[0]}}}, &merged)
	ok()
	if len(scans) != 1 || scans[0].Notes != "Wants 50 chairs" || scans[0].TargetSlug != ben.Slug || len(scans[0].Tags) != 1 {
		t.Errorf("scans on the second phone: %+v", scans)
	}
	if len(merged.Resolved) != 1 || len(merged.UserCards) != 1 || merged.UserCards[0]["title"] != "Lead Architect" ||
		merged.UserCards[0]["id"] != cards[0]["id"] {
		t.Errorf("after the choice: %+v", merged)
	}

	// The account goes, and with it the session and the card.
	app.do("DELETE", "/v1/users/me", nil, nil)
	ok()
	for path, want := range map[string]int{"/v1/users/me": 401, "/v1/c/" + slug: 404, "/v/" + slug: 404, "/v1/c/" + ben.Slug: 200} {
		if status, _, err := app.send("GET", path, nil); status != want {
			t.Errorf("after the deletion %s: %d %v", path, status, err)
		}
	}
}
