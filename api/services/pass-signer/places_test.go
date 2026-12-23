package main

import (
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// waiting counts the callers in the queue.
func (p *places) waiting() (n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range p.cards {
		n += len(s.callers)
	}
	return n
}

// eventually fails the test when the condition does not come true.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 1000 {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("not within five seconds: %s", what)
}

// ask lets a caller wait for a place and returns when he is in the queue or
// has his answer.
func ask(t *testing.T, p *places, card string) (answer chan func()) {
	t.Helper()
	queued := func() int {
		p.mu.Lock()
		defer p.mu.Unlock()
		if s := p.cards[card]; s != nil {
			return len(s.callers)
		}
		return 0
	}
	answer = make(chan func(), 1)
	before := queued()
	go func() {
		done, _ := p.take(context.Background(), card)
		answer <- done
	}()
	eventually(t, card+" waits or has an answer", func() bool { return queued() > before || len(answer) > 0 })
	return answer
}

func TestCardHoldsTwoPlaces(t *testing.T) {
	p := newPlaces(8, 2, 64, time.Minute)
	first := <-ask(t, p, "one")
	<-ask(t, p, "one")
	third := ask(t, p, "one")
	if len(third) > 0 {
		t.Fatal("a card has three places")
	}
	for _, card := range []string{"two", "three", "four"} {
		for range 2 {
			if done := <-ask(t, p, card); done == nil {
				t.Fatalf("no room for %s", card)
			}
		}
	}
	first()
	first() // twice is once
	if done := <-third; done == nil {
		t.Error("the third caller has no place, although one is free")
	}
	if p.free != 0 {
		t.Errorf("%d places too many", p.free)
	}
}

// Whoever had no turn yet comes before those who had one.
func TestPlacesGoRoundTheCards(t *testing.T) {
	p := newPlaces(1, 1, 64, time.Minute)
	done := <-ask(t, p, "greedy")
	waiting := map[string][]chan func(){}
	for _, card := range []string{"greedy", "greedy", "greedy", "second", "second", "third"} {
		waiting[card] = append(waiting[card], ask(t, p, card))
	}
	for i, card := range []string{"second", "third", "greedy", "second", "greedy", "greedy"} {
		done()
		select {
		case done = <-waiting[card][0]:
			waiting[card] = waiting[card][1:]
		case <-time.After(5 * time.Second):
			t.Fatalf("turn %d is not that of the %s card", i+1, card)
		}
	}
}

// Ten cards with callers without end, and then somebody with an eleventh.
func TestNewcomerIsNext(t *testing.T) {
	p := newPlaces(8, 2, 64, time.Minute)
	var working []func()
	for i := range 40 {
		answer := ask(t, p, fmt.Sprint("card", i%10))
		if i < 8 {
			working = append(working, <-answer)
		}
	}
	mine := ask(t, p, "mine")
	for _, done := range working[:3] { // for the ninth and the tenth card, which had no turn either, and for mine
		done()
	}
	eventually(t, "the newcomer has his turn", func() bool { return len(mine) > 0 })
}

// A full queue takes from the card that has the most callers in it.
func TestFullQueue(t *testing.T) {
	p := newPlaces(1, 1, 5, time.Minute)
	<-ask(t, p, "greedy")
	var greedy []chan func()
	for range 5 {
		greedy = append(greedy, ask(t, p, "greedy"))
	}
	if done := <-ask(t, p, "greedy"); done != nil {
		t.Error("a sixth caller is in a queue of five")
	}
	mine := ask(t, p, "mine")
	if len(mine) > 0 {
		t.Fatal("the queue belongs to one card")
	}
	if done := <-greedy[4]; done != nil || len(greedy[0]) > 0 || p.waiting() != 5 {
		t.Errorf("not the newest caller made room; %d wait", p.waiting())
	}
}

func TestPatienceEnds(t *testing.T) {
	p := newPlaces(1, 1, 5, 50*time.Millisecond)
	done := <-ask(t, p, "one")
	start := time.Now()
	if other, ok := p.take(context.Background(), "two"); ok || other != nil {
		t.Fatal("two callers in one place")
	}
	if took := time.Since(start); took < 50*time.Millisecond || p.waiting() != 0 {
		t.Errorf("refused after %v, %d still in the queue", took, p.waiting())
	}
	done()
	if len(p.cards) != 0 || p.free != 1 {
		t.Errorf("%d cards remembered, %d places free", len(p.cards), p.free)
	}
}

// Callers come and go at any moment, also at the one when their turn comes.
func TestNoPlaceIsLost(t *testing.T) {
	p := newPlaces(4, 2, 8, 20*time.Millisecond)
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := rand.New(rand.NewSource(int64(i)))
			for range 100 {
				ctx, cancel := context.WithTimeout(context.Background(), time.Duration(r.Intn(2000))*time.Microsecond)
				if done, ok := p.take(ctx, fmt.Sprint(r.Intn(6))); ok {
					time.Sleep(time.Duration(r.Intn(200)) * time.Microsecond)
					done()
				}
				cancel()
			}
		}()
	}
	wg.Wait()
	if p.free != 4 || len(p.cards) != 0 {
		t.Errorf("%d of 4 places free, %d cards remembered", p.free, len(p.cards))
	}
}

// inWorkFor gives the test places of its own.
func inWorkFor(t *testing.T, p *places) *places {
	before := inWork
	inWork = p
	t.Cleanup(func() { inWork = before })
	return p
}

// cardsServer answers for every card, and for those whose slug begins with
// "slow" only when release is closed.
func cardsServer(t *testing.T, release chan struct{}) *httptest.Server {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slug := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		if strings.HasPrefix(slug, "slow") {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
		_, _ = fmt.Fprintf(w, `{"slug":%q,"name":"Ada"}`, slug)
	}))
	t.Cleanup(api.Close)
	return api
}

// One person asks for his card without end; the others get theirs.
func TestOneCardLeavesRoomForOthers(t *testing.T) {
	p := inWorkFor(t, newPlaces(8, 2, 64, time.Minute))
	release := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	defer letGo()
	mux := (&server{signer: throwawaySigner(t), apiBase: cardsServer(t, release).URL}).mux()
	paths := []string{"/pass/apple?slug=%s", "/v/%s"}
	codes := make(chan int, 40)
	for i := range 40 {
		go func() { codes <- get(mux, fmt.Sprintf(paths[i%2], "slow2222")).Code }()
	}
	eventually(t, "two are worked on, the rest waits", func() bool { return p.waiting() == 38 })
	for _, path := range paths {
		if rec := get(mux, fmt.Sprintf(path, "abcd2345")); rec.Code != 200 || p.waiting() != 38 {
			t.Errorf("%s: %d, after %d of the others", path, rec.Code, 38-p.waiting())
		}
	}
	letGo()
	for range 40 {
		if code := <-codes; code != 200 {
			t.Errorf("one of the forty: %d", code)
		}
	}
}

// Over a real connection, because that is where a caller hangs up.
func TestCallerWhoHangsUpLeavesTheQueue(t *testing.T) {
	p := inWorkFor(t, newPlaces(2, 2, 2, time.Minute))
	release := make(chan struct{})
	srv := httptest.NewServer((&server{signer: throwawaySigner(t), apiBase: cardsServer(t, release).URL}).mux())
	defer srv.Close()
	ctx, hangUp := context.WithCancel(context.Background())
	defer hangUp()
	call := func(ctx context.Context, path, body string) {
		method := "GET"
		if body != "" {
			method = "POST"
		}
		req, _ := http.NewRequestWithContext(ctx, method, srv.URL+path, strings.NewReader(body))
		if res, err := http.DefaultClient.Do(req); err == nil {
			res.Body.Close()
		}
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	defer close(release)
	start := func(ctx context.Context, path, body string) {
		wg.Add(1)
		go func() { defer wg.Done(); call(ctx, path, body) }()
	}
	start(context.Background(), "/v/slow2222", "")
	start(context.Background(), "/v/slow2222", "")
	eventually(t, "both places are taken", func() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.free == 0 })
	start(ctx, "/v/slow2222", "")
	start(ctx, "/pass/apple", `{"slug":"slow2222"}`)
	eventually(t, "the queue is full", func() bool { return p.waiting() == 2 })
	hangUp()
	eventually(t, "the queue is empty", func() bool { return p.waiting() == 0 })
}
