// Package limit bounds what strangers can write: a new card, lead, scan event
// or photo needs no account, so nothing else keeps them from filling the
// database and the store.
//
// Pattern: a fixed window of one minute, one counter per route and process.
// It is a total and not a share per caller. Behind a gateway the network
// address says little about who calls, and we do not keep addresses.
package limit

import (
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"
)

// SessionHeader is set by vcard-api when it lets a signed-in caller change a
// card. photo-cdn cannot read a session, so it learns from this whose photo
// counts as a stranger's.
const SessionHeader = "X-Vcard-Session"

// Writes counts the writes of one route. A nil *Writes has no limit.
type Writes struct {
	route string
	max   int

	mu    sync.Mutex
	since time.Time // start of the current minute
	used  int
}

// FromEnv reads ANON_WRITES_PER_MINUTE; 0 and unset mean no limit.
func FromEnv() (int, error) {
	v := os.Getenv("ANON_WRITES_PER_MINUTE")
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, errors.New("ANON_WRITES_PER_MINUTE must be a whole number, 0 for no limit")
	}
	return n, nil
}

// New returns a counter for one route, nil when there is no limit.
func New(route string, perMinute int) *Writes {
	if perMinute <= 0 {
		return nil
	}
	return &Writes{route: route, max: perMinute}
}

// Refuse counts one write. Above the limit it answers 429 and returns true.
func (l *Writes) Refuse(w http.ResponseWriter) bool {
	if l == nil {
		return false
	}
	wait := l.take()
	if wait == 0 {
		return false
	}
	w.Header().Set("Retry-After", strconv.Itoa(int((wait+time.Second-1)/time.Second)))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = w.Write([]byte(`{"error":"too many requests, please try again in a minute"}`))
	return true
}

// take returns 0, or how long it takes until the next write is accepted.
func (l *Writes) take() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if now.Sub(l.since) >= time.Minute {
		l.since, l.used = now, 0
	}
	l.used++
	if l.used <= l.max {
		return 0
	}
	if l.used == l.max+1 { // once a minute, however many come
		slog.Warn("limit of writes without a session reached", "route", l.route, "perMinute", l.max)
	}
	return l.since.Add(time.Minute).Sub(now)
}
