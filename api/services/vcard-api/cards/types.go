// Package cards defines the Card domain type and its persistence + HTTP
// handlers. Mirrors the mobile-side lib/types.ts so server and client share
// the same JSON shape.
package cards

import (
	"net/url"
	"time"
	"unicode/utf8"
)

// maxText bounds each text field of a card. The longest real one is a job
// title taken from a LinkedIn headline, which has up to 220 characters.
const maxText = 300

// MaxSlug is the longest slug that can belong to a card: photo-cdn and
// web-profile accept no longer one, and ours have 8 characters.
const MaxSlug = 16

// maxDeviceID is far above a real id: the app sends a UUID, Apple Wallet 32
// characters.
const maxDeviceID = 200

// CheckDeviceID refuses an id that no device has.
func CheckDeviceID(id string) error {
	if utf8.RuneCountInString(id) > maxDeviceID {
		return ErrDeviceID
	}
	return nil
}

type Social struct {
	Kind string `json:"kind"`
	URL  string `json:"url"`
}

type Card struct {
	ID           string    `json:"id"`
	Slug         string    `json:"slug"`
	Label        string    `json:"label"`
	Name         string    `json:"name"`
	Title        string    `json:"title,omitempty"`
	Company      string    `json:"company,omitempty"`
	Emails       []string  `json:"emails"`
	Phones       []string  `json:"phones"`
	Socials      []Social  `json:"socials"`
	PhotoURL     string    `json:"photoUrl,omitempty"`
	BrandLogoURL string    `json:"brandLogoUrl,omitempty"` // company/brand mark, separate from face photo
	Template     string    `json:"template"`
	CustomColor  string    `json:"customColor,omitempty"`
	WalletStyle  string    `json:"walletStyle,omitempty"`
	DeviceID     string    `json:"deviceId,omitempty"`
	UserID       string    `json:"userId,omitempty"` // set when the card is attached to a signed-in user
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

// Check refuses texts nobody could read, ids no device has, and image
// addresses that are not https: those are files on somebody's phone, or
// nothing a reader of the card should open.
func (c *Card) Check() error {
	for _, s := range []string{c.Label, c.Name, c.Title, c.Company, c.Template, c.CustomColor, c.WalletStyle} {
		if utf8.RuneCountInString(s) > maxText {
			return ErrTooLong
		}
	}
	if !validImage(c.PhotoURL) || !validImage(c.BrandLogoURL) {
		return ErrImageAddress
	}
	return CheckDeviceID(c.DeviceID)
}

func validImage(address string) bool {
	if address == "" {
		return true
	}
	if len(address) > 2048 {
		return false
	}
	u, err := url.Parse(address)
	return err == nil && u.Scheme == "https" && u.Hostname() != ""
}
