package cards

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// DeviceHeader carries the app's per-install id. For a card nobody has
// claimed yet that id is the only proof of ownership, so it must never be
// returned to anyone but the caller who already holds it.
const DeviceHeader = "X-Device-Id"

var ErrForbidden = errors.New("card not owned by caller")

// Caller is who is making a request: a signed-in user, a device, or both.
type Caller struct {
	UserID   string
	DeviceID string
}

// CanEdit is the ownership rule. A claimed card belongs to its user alone;
// an unclaimed card belongs to the device that created it.
func (c Caller) CanEdit(card *Card) bool {
	if card.UserID != "" {
		return c.UserID == card.UserID
	}
	return card.DeviceID != "" && c.DeviceID == card.DeviceID
}

// ownedBy is CanEdit as SQL, so the check and the write are one statement.
// It takes the user id and the device id as parameters n and n+1.
func ownedBy(n int) string {
	return fmt.Sprintf(`((user_id IS NOT NULL AND user_id::text = $%d::text)
		OR (user_id IS NULL AND $%d::text <> '' AND device_id = $%d::text))`, n, n+1, n+1)
}

// Public is the card as anyone may see it, without the owner's identifiers.
func (c Card) Public() Card {
	c.DeviceID = ""
	c.UserID = ""
	return c
}

func (h *Handlers) caller(r *http.Request) Caller {
	return Caller{UserID: h.userID(r), DeviceID: r.Header.Get(DeviceHeader)}
}

// PhotoDeleter returns a function that removes a card's stored images. It
// passes on the caller's own credentials, so photo-cdn applies the same
// ownership check as for an upload. Call it before the card row is gone.
func PhotoDeleter(photoCDN string) func(ctx context.Context, r *http.Request, slug string) error {
	client := &http.Client{Timeout: 5 * time.Second}
	return func(ctx context.Context, r *http.Request, slug string) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, photoCDN+"/p/"+url.PathEscape(slug), nil)
		if err != nil {
			return err
		}
		for _, k := range []string{"Authorization", DeviceHeader} {
			if v := r.Header.Get(k); v != "" {
				req.Header.Set(k, v)
			}
		}
		res, err := client.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusNoContent {
			return fmt.Errorf("photo-cdn delete: HTTP %d", res.StatusCode)
		}
		return nil
	}
}
