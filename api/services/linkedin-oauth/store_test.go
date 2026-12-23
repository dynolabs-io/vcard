package main

import (
	"fmt"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"testing"
	"time"
)

// authorize needs no credential, so what it keeps has to stay small.
func TestOpenSignInsAreBounded(t *testing.T) {
	store := newStateStore()
	mux := newMux(store, false, "client", "https://api.example/cb", nil, nil)
	authorize := func(state, more string) int {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET",
			"/oauth/linkedin/authorize?state="+state+"&redirect="+url.QueryEscape(appRedirect)+more, nil))
		return rec.Code
	}
	if code := authorize(strings.Repeat("a", maxState+1), ""); code != 400 {
		t.Errorf("long state: %d", code)
	}
	if code := authorize(strings.Repeat("a", maxState), ""); code != 200 {
		t.Errorf("longest state: %d", code)
	}

	// A short state in a long address must not keep the address.
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	junk := "&x=" + strings.Repeat("a", 100_000)
	for i := range 300 {
		authorize(fmt.Sprint("junk", i), junk)
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	if kept := int64(after.HeapAlloc) - int64(before.HeapAlloc); kept > 5<<20 {
		t.Errorf("300 sign-ins keep %d MiB", kept>>20)
	}

	for i := 0; len(store.m) < maxOpen; i++ {
		store.put(fmt.Sprint("fill", i), appRedirect, stateTTL)
	}
	if code := authorize("onemore", ""); code != 503 {
		t.Errorf("above the limit: %d", code)
	}
	if code := authorize("junk1", ""); code != 200 {
		t.Errorf("starting a known sign-in again: %d", code)
	}
	store.sweep(time.Now())
	if n := len(store.m); n != maxOpen {
		t.Errorf("open sign-ins removed: %d left", n)
	}
	store.sweep(time.Now().Add(stateTTL + time.Second))
	if n := len(store.m); n != 0 {
		t.Errorf("%d expired sign-ins left", n)
	}
	if code := authorize("onemore", ""); code != 200 {
		t.Errorf("after the clean-up: %d", code)
	}
}
