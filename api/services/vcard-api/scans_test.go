package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/dynolabs-io/api/services/vcard-api/scans"
)

// Two phones of one account change a scan. Who names the version it has seen
// writes over nothing newer; who names none, as older apps do, writes last.
func TestScanIsChangedOnlyAsSeen(t *testing.T) {
	e := setup(t)
	u, other := e.signIn("u"), e.signIn("other")
	send := func(w who, id, match, notes string) (int, scans.Scan) {
		r := httptest.NewRequest("PATCH", "/v1/scans/"+id, strings.NewReader(`{"notes":"`+notes+`"}`))
		r.Header.Set("Authorization", "Bearer "+w.token)
		if match != "" {
			r.Header.Set("If-Match", match)
		}
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, r)
		var s scans.Scan
		if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
			t.Error(err)
		}
		return rec.Code, s
	}
	patch := func(w who, id, seen, notes string) (int, scans.Scan) { return send(w, id, `"`+seen+`"`, notes) }
	// The time as the client gets it, as text.
	list := func() (id, updatedAt, notes string) {
		var all []struct{ ID, UpdatedAt, Notes string }
		if err := json.Unmarshal(e.want(200, u, "GET", "/v1/scans", ""), &all); err != nil || len(all) != 1 {
			t.Fatal(all, err)
		}
		return all[0].ID, all[0].UpdatedAt, all[0].Notes
	}
	e.want(201, u, "POST", "/v1/scans", `{"targetSlug":"abcdefgh"}`)

	id, first, _ := list()
	if code, _ := patch(u, id, first, "one"); code != 200 {
		t.Fatalf("the version it has seen: %d", code)
	}
	if code, _ := patch(u, id, first, "late"); code != http.StatusPreconditionFailed {
		t.Errorf("an older version: %d", code)
	}
	if _, _, notes := list(); notes != "one" {
		t.Errorf("%q was written over", notes)
	}
	if code, _ := send(u, id, "", "last"); code != 200 {
		t.Errorf("no version: %d", code)
	}
	_, now, _ := list()
	for _, c := range []struct {
		w        who
		id, seen string
		want     int
	}{
		{other, id, now, 404}, {other, id, first, 404},
		{u, "00000000-0000-0000-0000-000000000000", now, 404}, {u, "not-a-uuid", now, 404},
		{u, id, "yesterday", 400}, {u, id, "", 400},
	} {
		if code, _ := patch(c.w, c.id, c.seen, "x"); code != c.want {
			t.Errorf("%+v: %d", c, code)
		}
	}

	// Many at the same moment with the same version: one of them.
	var done [8]int
	var wg sync.WaitGroup
	for i := range done {
		wg.Go(func() { done[i], _ = patch(u, id, now, "x") })
	}
	wg.Wait()
	ok := 0
	for _, code := range done {
		if code == 200 {
			ok++
		} else if code != http.StatusPreconditionFailed {
			t.Error(code)
		}
	}
	if ok != 1 {
		t.Errorf("%d of them changed it", ok)
	}
}
