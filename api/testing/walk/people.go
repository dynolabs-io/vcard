package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type person struct{ Name, Email, Title, Company, Phone string }

// Ada is the one who uses the app. Nobody here exists.
var people = map[string]person{
	"ada": {"Ada Example", "ada@example.com", "Architect", "Example Studio", "+1 555 0100"},
	"ben": {"Ben Example", "ben@example.com", "Buyer", "Sample Trading", "+1 555 0101"},
	"cem": {"Cem Example", "cem@example.com", "Engineer", "Sample Works", "+1 555 0102"},
}

// phone sends what the app of one person sends (lib/api.ts, lib/auth.ts). After
// a request that failed it does nothing any more, so err is looked at once.
type phone struct {
	base, device, token string
	err                 error
}

func (w *walk) phone() *phone { return &phone{base: w.base, device: random()} }

// do sends one request, with extra as further "Name: value" headers.
func (p *phone) do(method, path string, body, answer any, extra ...string) {
	if p.err != nil {
		return
	}
	status, text, err := p.send(method, path, body, extra...)
	if err == nil && status >= 300 {
		err = fmt.Errorf("%d %s", status, text)
	}
	if err == nil && answer != nil {
		err = json.Unmarshal(text, answer)
	}
	if err != nil {
		p.err = fmt.Errorf("%s %s: %w", method, strings.Split(path, "?")[0], err)
	}
}

func (p *phone) send(method, path string, body any, extra ...string) (int, []byte, error) {
	var sent io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		sent = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, p.base+path, sent)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Device-Id", p.device)
	if p.token != "" {
		req.Header.Set("Authorization", "Bearer "+p.token)
	}
	for _, h := range extra {
		name, value, _ := strings.Cut(h, ": ")
		req.Header.Set(name, value)
	}
	res, err := browser.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	text, err := io.ReadAll(res.Body)
	return res.StatusCode, text, err
}

// browser stops where the sign-in leaves the web for the app.
var browser = &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

// signIn does what lib/linkedin.ts and enter() in lib/auth.ts do, and in
// between what the person does in the browser.
func (p *phone) signIn(who string) {
	state := random()[:32]
	var start struct{ URL string }
	p.do("GET", "/oauth/linkedin/authorize?"+url.Values{
		"state": {state}, "redirect": {"dynolabs-vcard://oauth/linkedin"}}.Encode(), nil, &start)
	if p.err != nil {
		return
	}
	back, err := tapOwnName(start.URL, people[who].Name)
	if err != nil {
		p.err = err
		return
	}
	var profile struct{ Assertion string }
	p.do("GET", "/oauth/linkedin/result?"+url.Values{"state": {state}, "code": {back.Query().Get("code")}}.Encode(), nil, &profile)
	var session struct{ Token string }
	p.do("POST", "/v1/auth/linkedin", map[string]string{"assertion": profile.Assertion}, &session)
	p.token = session.Token
	p.do("POST", "/v1/cards/claim", map[string]any{"deviceId": p.device, "conflicts": []any{}}, nil)
}

// tapOwnName opens the page of the sign-in and returns where it leads back to.
func tapOwnName(page, name string) (*url.URL, error) {
	res, err := browser.Get(page)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	text, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	link := regexp.MustCompile(`href="([^"]*)">Continue as ` + name + `<`).FindSubmatch(text)
	if link == nil {
		return nil, fmt.Errorf("the page of the sign-in does not have %s", name)
	}
	answer, err := browser.Get(html.UnescapeString(string(link[1])))
	if err != nil {
		return nil, err
	}
	defer answer.Body.Close()
	back, err := answer.Location()
	if err != nil {
		return nil, fmt.Errorf("the sign-in does not lead back to the app: %s, %w", answer.Status, err)
	}
	return back, nil
}

func (p *phone) makeCard(who string) (slug string) {
	me := people[who]
	var card struct{ Slug string }
	p.do("POST", "/v1/cards", map[string]any{
		"deviceId": p.device, "label": "Work", "template": "mono", "name": me.Name, "title": me.Title, "company": me.Company,
		"emails": []string{me.Email}, "phones": []string{me.Phone}, "socials": []any{},
	}, &card)
	return card.Slug
}

// others lets Ben and Cem open the link in Ada's QR code, scan her card and show
// who they are, and sends her two call-back requests. It returns the link of Ben's card, for Ada to scan.
func (w *walk) others() (any, error) {
	ada, _, err := w.adasCard()
	if err != nil {
		return nil, err
	}
	links := map[string]string{}
	for who, where := range map[string][2]string{"ben": {"Example Hall", "Example Fair"}, "cem": {"Example Square", ""}} {
		p := w.phone()
		p.signIn(who)
		links[who] = p.makeCard(who)
		status, contact, err := p.send("GET", "/v/"+ada, nil)
		if err != nil || status != http.StatusOK || !bytes.Contains(contact, []byte("FN:Ada Example")) {
			return nil, fmt.Errorf("the link in Ada's QR code: %d %v %s", status, err, contact)
		}
		p.do("POST", "/v1/scans", map[string]any{
			"targetSlug": ada, "notes": "", "tags": []string{}, "placeName": where[0], "eventName": where[1],
			"reveal": true, "scannedAt": time.Now().UTC(),
		}, nil)
		if p.err != nil {
			return nil, fmt.Errorf("%s: %w", who, p.err)
		}
	}
	visitor := &phone{base: w.base}
	for _, lead := range []map[string]string{
		{"fromName": "Dora Example", "fromEmail": "dora@example.com", "message": "Please call me about the new office."},
		{"fromName": "Eve Example", "fromPhone": "+1 555 0103", "message": "Call me back, dickhead."}, // from offensive/words.go
	} {
		lead["targetSlug"] = ada
		visitor.do("POST", "/v1/leads", lead, nil)
	}
	return map[string]string{"slug": links["ben"]}, visitor.err
}

// secondPhone gives the app, which is not running, the storage of a phone that
// has Ada's card as another record: with its link, another id and another title.
// Today's app and server make no such pair, so Ada could not make one by tapping.
func (w *walk) secondPhone() (any, error) {
	_, card, err := w.adasCard()
	if err != nil {
		return nil, err
	}
	card["id"], card["title"] = "local-second-phone", "Lead Architect"
	delete(card, "userId")
	cards, err := json.Marshal([]any{card})
	if err != nil {
		return nil, err
	}
	folder, err := w.storage()
	if err != nil {
		return nil, err
	}
	// How @react-native-async-storage keeps a value: as text, in this one file.
	manifest, err := json.Marshal(map[string]string{"cards.v1": string(cards)})
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return nil, err
	}
	return struct{}{}, os.WriteFile(filepath.Join(folder, "manifest.json"), manifest, 0o644)
}

// adasCard returns the link and all of the card that is in Ada's account.
func (w *walk) adasCard() (slug string, card map[string]any, err error) {
	p := w.phone()
	p.signIn("ada")
	var cards []map[string]any
	// The app says that Ada is signed in a moment before her card is in the account.
	for try := 0; try < 30 && len(cards) == 0 && p.err == nil; try++ {
		if try > 0 {
			time.Sleep(time.Second)
		}
		p.do("GET", "/v1/cards", nil, &cards)
	}
	if p.err != nil {
		return "", nil, p.err
	}
	if len(cards) != 1 {
		return "", nil, fmt.Errorf("Ada has %d cards in her account, not one", len(cards))
	}
	slug, _ = cards[0]["slug"].(string)
	if slug == "" {
		return "", nil, errors.New("Ada's card has no link")
	}
	return slug, cards[0], nil
}

func storage(phone string) (string, error) {
	const app = "io.dynolabs.vcard"
	cmd := exec.Command("xcrun", "simctl", "get_app_container", phone, app, "data")
	cmd.Stderr = os.Stderr
	folder, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("where the app keeps its data: %w", err)
	}
	return filepath.Join(strings.TrimSpace(string(folder)), "Library", "Application Support", app, "RCTAsyncLocalStorage_V1"), nil
}
