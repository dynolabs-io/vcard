package cards

import (
	"errors"
	"fmt"
	"net/http"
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

// checkDevice comes before every handler that reads DeviceHeader.
func checkDevice(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := CheckDeviceID(r.Header.Get(DeviceHeader)); err != nil {
			respondErr(w, err)
			return
		}
		next(w, r)
	}
}

func (h *Handlers) caller(r *http.Request) Caller {
	return Caller{UserID: h.userID(r), DeviceID: r.Header.Get(DeviceHeader)}
}
