package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/dynolabs-io/api/services/vcard-api/leads"
	"github.com/dynolabs-io/api/services/vcard-api/reports"
	"github.com/dynolabs-io/api/services/vcard-api/scans"
)

func (e *env) get(w who, path string, into any) {
	e.t.Helper()
	if err := json.Unmarshal(e.want(200, w, "GET", path, ``), into); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) leads(w who) (all []leads.Lead) {
	e.t.Helper()
	e.get(w, "/v1/leads", &all)
	return all
}

func (e *env) connections(w who) (all []scans.RevealedScanner) {
	e.t.Helper()
	e.get(w, "/v1/scans/connections", &all)
	return all
}

func (e *env) blocked(w who) (people []scans.Blocked) {
	e.t.Helper()
	var all struct {
		Blocked []string
		People  []scans.Blocked
	}
	e.get(w, "/v1/blocks", &all)
	if len(all.Blocked) != len(all.People) {
		e.t.Errorf("%d ids for %d people", len(all.Blocked), len(all.People))
	}
	return all.People
}

// reportsBy returns what a user has reported, as "kind|content".
func (e *env) reportsBy(userID string) (all []string) {
	e.t.Helper()
	rows, err := e.db.Query(`SELECT kind || '|' || (content - 'at')::text FROM reports WHERE reporter_user_id = $1 ORDER BY created_at`, userID)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			e.t.Fatal(err)
		}
		all = append(all, s)
	}
	return all
}

// lead puts a call-back request on a new card of w.
func (e *env) lead(w who) (id string) {
	e.t.Helper()
	c := e.card(e.want(201, w, "POST", "/v1/cards", `{"name":"Ada"}`))
	e.want(201, who{}, "POST", "/v1/leads", `{"targetSlug":"`+c.Slug+`","fromName":"Eve","fromEmail":"eve@example.com","message":"rude"}`)
	return e.leads(w)[0].ID
}

const noID = "00000000-0000-0000-0000-000000000000"

func TestOnlyTheOwnerDeletesOrReportsALead(t *testing.T) {
	e := setup(t)
	owner, other := e.signIn("owner"), e.signIn("other")
	id := e.lead(owner)
	report := func(kind, id string) string { return `{"kind":"` + kind + `","id":"` + id + `"}` }

	unknown := string(e.want(404, other, "DELETE", "/v1/leads/"+noID, ``))
	if got := string(e.want(404, other, "DELETE", "/v1/leads/"+id, ``)); got != unknown {
		t.Errorf("another's lead: %s, an unknown one: %s", got, unknown)
	}
	unknown = string(e.want(404, other, "POST", "/v1/reports", report("lead", noID)))
	if got := string(e.want(404, other, "POST", "/v1/reports", report("lead", id))); got != unknown {
		t.Errorf("report of another's lead: %s, of an unknown one: %s", got, unknown)
	}
	e.want(404, owner, "DELETE", "/v1/leads/not-an-id", ``)
	e.want(404, owner, "POST", "/v1/reports", report("lead", "not-an-id"))
	e.want(404, owner, "POST", "/v1/reports", report("connection", id))
	e.want(400, owner, "POST", "/v1/reports", report("card", id))
	e.want(400, owner, "POST", "/v1/reports", `{`)
	e.want(401, who{}, "DELETE", "/v1/leads/"+id, ``)
	e.want(401, who{device: "d"}, "POST", "/v1/reports", report("lead", id))
	if n := len(e.leads(owner)); n != 1 {
		t.Fatalf("%d leads are left", n)
	}

	e.want(204, owner, "DELETE", "/v1/leads/"+id, ``)
	e.want(404, owner, "DELETE", "/v1/leads/"+id, ``)
	e.want(404, owner, "POST", "/v1/reports", report("lead", id))
	if n := len(e.leads(owner)); n != 0 {
		t.Errorf("%d leads after the deletion", n)
	}
	if got := append(e.reportsBy(e.uid(owner)), e.reportsBy(e.uid(other))...); got != nil {
		t.Errorf("reports without a reported lead: %q", got)
	}
}

func TestReportedLeadLeavesTheInboxAndIsKept(t *testing.T) {
	e := setup(t)
	var log strings.Builder
	quiet(t)
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	owner := e.signIn("owner")
	id := e.lead(owner)
	log.Reset()
	e.want(204, owner, "POST", "/v1/reports", `{"kind":"lead","id":"`+id+`"}`)
	e.want(404, owner, "POST", "/v1/reports", `{"kind":"lead","id":"`+id+`"}`)
	if n := len(e.leads(owner)); n != 0 {
		t.Errorf("%d leads after the report", n)
	}
	want := `lead|{"name": "Eve", "email": "eve@example.com", "message": "rude"}`
	if got := e.reportsBy(e.uid(owner)); len(got) != 1 || got[0] != want {
		t.Errorf("kept: %q", got)
	}
	lines := strings.TrimSpace(log.String())
	if strings.Count(lines, "inbox entry reported") != 1 || strings.Contains(lines, "\n") {
		t.Errorf("log: %s", lines)
	}
	for _, s := range []string{"Eve", "eve@", "rude", e.uid(owner)} {
		if strings.Contains(lines, s) {
			t.Errorf("%q is in the log: %s", s, lines)
		}
	}
}

func TestReportedConnectionIsKeptAsItWas(t *testing.T) {
	e := setup(t)
	var log strings.Builder
	quiet(t)
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	owner, bob, other := e.signIn("owner"), e.signIn("bob"), e.signIn("other")
	c := e.card(e.want(201, owner, "POST", "/v1/cards", `{"name":"Ada"}`))
	scan := func(more string) string {
		var s scans.Scan
		if err := json.Unmarshal(e.want(201, bob, "POST", "/v1/scans", `{"targetSlug":"`+c.Slug+`","notes":"private"`+more+`}`), &s); err != nil {
			t.Fatal(err)
		}
		return s.ID
	}
	hidden, shown := scan(``), scan(`,"reveal":true,"eventName":"rude","placeName":"London","lat":1,"lon":2`)
	if all := e.connections(owner); len(all) != 1 || all[0].ID != shown {
		t.Fatalf("connections: %+v", all)
	}
	body := `{"kind":"connection","id":"` + shown + `"}`
	e.want(404, owner, "POST", "/v1/reports", `{"kind":"connection","id":"`+hidden+`"}`) // tells nothing
	e.want(404, other, "POST", "/v1/reports", body)
	e.want(404, bob, "POST", "/v1/reports", body)
	e.want(204, owner, "POST", "/v1/reports", body)
	if n := len(e.connections(owner)); n != 1 {
		t.Errorf("%d connections after the report: that is what a block is for", n)
	}

	// Changed or removed, the copy stays as it was; the same entry is one report.
	e.want(200, bob, "PATCH", "/v1/scans/"+shown, `{"eventName":"nice"}`)
	e.want(204, owner, "POST", "/v1/reports", body)
	e.want(204, bob, "DELETE", "/v1/scans/"+shown, ``)
	want := `connection|{"name": "` + t.Name() + `/bob", "event": "rude", "place": "London"}`
	if got := e.reportsBy(e.uid(owner)); len(got) != 1 || got[0] != want {
		t.Errorf("kept: %q", got)
	}
	if got := append(e.reportsBy(e.uid(other)), e.reportsBy(e.uid(bob))...); got != nil {
		t.Errorf("reports by others: %q", got)
	}
	if n := strings.Count(log.String(), "inbox entry reported"); n != 1 {
		t.Errorf("%d lines in the log for one report", n)
	}
}

func TestReportGoesWithEitherAccountAndWithTime(t *testing.T) {
	e := setup(t)
	bob := e.signIn("bob")
	reporter := func(sub string) (w who, id string) {
		w = e.signIn(sub)
		e.want(204, w, "POST", "/v1/reports", `{"kind":"lead","id":"`+e.lead(w)+`"}`)
		c := e.card(e.want(201, w, "POST", "/v1/cards", `{"name":"Ada"}`))
		e.want(201, bob, "POST", "/v1/scans", `{"targetSlug":"`+c.Slug+`","reveal":true}`)
		e.want(204, w, "POST", "/v1/reports", `{"kind":"connection","id":"`+e.connections(w)[0].ID+`"}`)
		// A card may go: the report is about who wrote, not about the card.
		e.want(204, w, "DELETE", "/v1/cards/"+c.ID, ``)
		return w, e.uid(w)
	}
	leaver, leaverID := reporter("leaver")
	_, stayerID := reporter("stayer")
	if l, s := len(e.reportsBy(leaverID)), len(e.reportsBy(stayerID)); l != 2 || s != 2 {
		t.Fatalf("%d and %d reports", l, s)
	}
	e.want(204, leaver, "DELETE", "/v1/users/me", ``)
	if l, s := len(e.reportsBy(leaverID)), len(e.reportsBy(stayerID)); l != 0 || s != 2 {
		t.Errorf("the reporter is gone: %d of theirs, %d of the other", l, s)
	}
	e.want(204, bob, "DELETE", "/v1/users/me", ``)
	if got := e.reportsBy(stayerID); len(got) != 1 || !strings.HasPrefix(got[0], "lead|") {
		t.Errorf("the reported account is gone: %q", got)
	}

	for _, c := range []struct{ days, left int }{{89, 1}, {91, 0}} {
		if _, err := e.db.Exec(`UPDATE reports SET created_at = now() - make_interval(days => $2) WHERE reporter_user_id = $1`, stayerID, c.days); err != nil {
			t.Fatal(err)
		}
		if err := reports.NewRepo(e.db).RemoveOld(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n := len(e.reportsBy(stayerID)); n != c.left {
			t.Errorf("after %d days: %d reports", c.days, n)
		}
	}
}

// Both want the lead and the account. The deletion has the account first.
func TestReportDoesNotStopAnAccountDeletion(t *testing.T) {
	e := setup(t)
	owner := e.signIn("owner")
	id, uid := e.lead(owner), e.uid(owner)
	deletion, err := e.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer deletion.Rollback()
	if _, err := deletion.Exec(`SELECT 1 FROM users WHERE id = $1 FOR UPDATE`, uid); err != nil {
		t.Fatal(err)
	}
	reported := make(chan error, 1)
	go func() {
		_, err := reports.NewRepo(e.db).Create(t.Context(), uid, "lead", id)
		reported <- err
	}()
	time.Sleep(300 * time.Millisecond) // it waits for the account
	for _, q := range []string{`DELETE FROM cards WHERE user_id = $1`, `DELETE FROM users WHERE id = $1`} {
		if _, err := deletion.Exec(q, uid); err != nil {
			t.Fatal(err)
		}
	}
	if err := deletion.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-reported; err != reports.ErrNotFound {
		t.Errorf("the report: %v", err)
	}
	if n := len(e.reportsBy(uid)); n != 0 {
		t.Errorf("%d reports outlived the account", n)
	}
}

func TestBlockedPersonStaysOutOfTheInbox(t *testing.T) {
	e := setup(t)
	owner, bob, stranger := e.signIn("owner"), e.signIn("bob"), e.signIn("stranger")
	c := e.card(e.want(201, owner, "POST", "/v1/cards", `{"name":"Ada"}`))
	scan := func(slug string) { e.want(201, bob, "POST", "/v1/scans", `{"targetSlug":"`+slug+`","reveal":true}`) }
	scan(c.Slug)

	e.want(204, owner, "POST", "/v1/blocks", `{"userId":"`+e.uid(bob)+`"}`)
	second := e.card(e.want(201, owner, "POST", "/v1/cards", `{"name":"Ada"}`))
	scan(second.Slug) // later, and another card
	if all := e.connections(owner); len(all) != 0 {
		t.Errorf("blocked, and in the Inbox: %+v", all)
	}
	if all := e.blocked(owner); len(all) != 1 || all[0].UserID != e.uid(bob) || all[0].Name != t.Name()+"/bob" || all[0].BlockedAt.IsZero() {
		t.Errorf("blocked people: %+v", all)
	}
	if all := e.blocked(bob); len(all) != 0 {
		t.Errorf("the blocked person sees %+v", all)
	}

	// The list tells no name that its bearer has not revealed, or has taken back.
	e.want(204, owner, "POST", "/v1/blocks", `{"userId":"`+e.uid(stranger)+`"}`)
	var mine []scans.Scan
	e.get(bob, "/v1/scans", &mine)
	for _, s := range mine {
		e.want(204, bob, "DELETE", "/v1/scans/"+s.ID, ``)
	}
	e.want(201, bob, "POST", "/v1/scans", `{"targetSlug":"`+c.Slug+`"}`)
	scan(e.card(e.want(201, stranger, "POST", "/v1/cards", `{"name":"Not Ada"}`)).Slug)
	if all := e.blocked(owner); len(all) != 2 || all[0].Name != "" || all[1].Name != "" {
		t.Errorf("names in %+v", all)
	}

	scan(c.Slug)
	e.want(204, owner, "DELETE", "/v1/blocks/"+e.uid(bob), ``)
	if all := e.connections(owner); len(all) != 1 {
		t.Errorf("after the block: %+v", all)
	}
}

// Somebody else's words are marked for the one they reach. The sender does not
// hear of it, and nobody sees more or less than without the mark.
func TestOffensiveWordsAreMarkedForTheOneTheyReach(t *testing.T) {
	e := setup(t)
	owner, other, bob, rude := e.signIn("owner"), e.signIn("other"), e.signIn("bob"), e.signIn("whore")
	c := e.card(e.want(201, owner, "POST", "/v1/cards", `{"name":"Ada"}`))
	// words gives a field of each entry, and * after it if the entry is marked.
	words := func(all []map[string]any, field string) (got []string) {
		for _, entry := range all {
			s := fmt.Sprint(entry[field])
			if entry["offensive"] == true {
				s += "*"
			} else if entry["offensive"] != nil {
				t.Errorf("offensive: %v", entry["offensive"])
			}
			got = append(got, s)
		}
		return got
	}
	list := func(w who, path, field string) string {
		t.Helper()
		var all []map[string]any
		e.get(w, path, &all)
		return strings.Join(words(all, field), ", ")
	}
	is := func(got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}

	for _, more := range []string{`"message":"Scunthorpe"`, `"message":"you whore"`, `"message":"in the name","fromName":"WH0RE"`, `"message":"in the number","fromPhone":"whore","offensive":true`} {
		sent := e.want(201, who{}, "POST", "/v1/leads", `{"targetSlug":"`+c.Slug+`","fromEmail":"eve@example.com",`+more+`}`)
		if strings.Contains(string(sent), "offensive") {
			t.Errorf("the sender gets %s", sent)
		}
	}
	is(list(owner, "/v1/leads", "message"), "in the number*, in the name*, you whore*, Scunthorpe")
	is(list(other, "/v1/leads", "message"), "")
	e.want(204, owner, "DELETE", "/v1/leads/"+e.leads(owner)[0].ID, ``)
	e.want(204, owner, "POST", "/v1/reports", `{"kind":"lead","id":"`+e.leads(owner)[0].ID+`"}`)
	is(list(owner, "/v1/leads", "message"), "you whore*, Scunthorpe")

	for _, s := range []struct {
		by   who
		more string
	}{{bob, `"eventName":"Fair"`}, {bob, `"eventName":"whore"`}, {bob, `"eventName":"at","placeName":"Whore"`}, {rude, `"eventName":"by name"`}} {
		sent := e.want(201, s.by, "POST", "/v1/scans", `{"targetSlug":"`+c.Slug+`","reveal":true,`+s.more+`}`)
		if strings.Contains(string(sent), "offensive") {
			t.Errorf("the scanner gets %s", sent)
		}
	}
	is(list(owner, "/v1/scans/connections", "eventName"), "by name*, at*, whore*, Fair")
	is(list(other, "/v1/scans/connections", "eventName"), "")
	is(list(bob, "/v1/scans", "eventName"), "at, whore, Fair")
	// Looked at when the list is read, not when the text came in.
	e.want(200, bob, "PATCH", "/v1/scans/"+e.connections(owner)[2].ID, `{"eventName":"changed"}`)
	is(list(owner, "/v1/scans/connections", "eventName"), "by name*, at*, changed, Fair")

	for _, w := range []who{bob, rude} {
		e.want(204, owner, "POST", "/v1/blocks", `{"userId":"`+e.uid(w)+`"}`)
	}
	is(list(owner, "/v1/scans/connections", "eventName"), "")
	var blocks struct{ People []map[string]any }
	e.get(owner, "/v1/blocks", &blocks)
	is(strings.Join(words(blocks.People, "name"), ", "), t.Name()+"/whore*, "+t.Name()+"/bob")

	for _, card := range []struct{ body, want string }{
		{`{"name":"Dick Hancock","company":"Essex Ltd"}`, "Dick Hancock"},
		{`{"name":"Whore"}`, "Whore*"},
		{`{"name":"Eve","title":"whore"}`, "Eve*"},
		{`{"name":"Eve","company":"whore"}`, "Eve*"},
		{`{"name":"Eve","emails":["eve@example.com","whore@example.com"]}`, "Eve*"},
		{`{"name":"Eve","phones":["whore"]}`, "Eve*"},
	} {
		made := e.want(201, other, "POST", "/v1/cards", card.body)
		var seen map[string]any
		e.get(who{}, "/v1/c/"+e.card(made).Slug, &seen)
		is(strings.Join(words([]map[string]any{seen}, "name"), ""), card.want)
		if strings.Contains(string(made), "offensive") {
			t.Errorf("the owner of the card gets %s", made)
		}
	}
}
