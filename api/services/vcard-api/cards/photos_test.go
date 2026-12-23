package cards

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/dynolabs-io/api/shared/assertion"
)

// A new photo is announced after a cleaner has taken the row of the old one and
// before it has locked it: that removal must not go on.
func TestUploadVoidsAClaimedRemoval(t *testing.T) {
	db, ctx := migrated(t), context.Background()
	r := NewRepo(db)
	asked := 0
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		w.WriteHeader(http.StatusNoContent)
	}))
	defer cdn.Close()
	p := &PhotoCleaner{DB: db, PhotoCDN: cdn.URL, Key: assertion.DerivePhotoKey([]byte("secret"))}

	c := &Card{Name: "Ada", DeviceID: "d"}
	if err := r.Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	for _, uploaded := range []bool{true, false} {
		if _, err := r.Patch(ctx, c.ID, Caller{DeviceID: "d"}, map[string]json.RawMessage{"photoUrl": []byte("null")}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`UPDATE photo_deletions SET next_try_at = now()`); err != nil {
			t.Fatal(err)
		}
		slug, attempt, err := p.claim(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if uploaded {
			if err := r.expectUpload(ctx, c.Slug, photo); err != nil {
				t.Fatal(err)
			}
		}
		if err := p.settle(ctx, slug, attempt); err != nil {
			t.Fatal(err)
		}
		if (asked == 0) != uploaded {
			t.Errorf("upload %v: %d removals", uploaded, asked)
		}
	}
}
