package main

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"time"
)

// inWork has a place for each pass or contact file that may be made at the
// same time. Each holds up to 1 MB of pictures while it waits for its turn.
var inWork = newPlaces(8, 2, 64, 5*time.Second)

// takePlace waits for one of them; done gives it back and may be called twice.
// As with rendering, never hold it while talking to a caller. When there is no
// room, ok is false and the answer to give is a 503.
func takePlace(w http.ResponseWriter, r *http.Request, card string) (done func(), ok bool) {
	done, ok = inWork.take(r.Context(), card)
	if !ok {
		w.Header().Set("Retry-After", "5")
	}
	return done, ok
}

// places are shared by card and not by request, because one person can ask for
// his card on any number of connections (fair queueing). A card holds perCard
// of them at most. A free one goes to a card that had no turn yet, else to the
// one whose turn is the longest ago; a card without callers is forgotten, and
// new when it comes again. Nobody waits longer than patience. When more than
// queue callers wait, the card with the most of them loses its newest one.
//
// A card has two names, its id and its slug, and each counts as a card. That
// is no hole: anybody can make a second card.
type places struct {
	perCard, queue int
	patience       time.Duration

	mu    sync.Mutex
	free  int
	turns int               // counts up, instead of a clock
	cards map[string]*share // those with a place or a caller waiting
}

type share struct {
	held    int
	served  bool        // had a turn
	since   int         // the turn when it came or last got a place
	callers []chan bool // waiting, the oldest first: true is a place, false a refusal
}

func (s *share) before(o *share) bool {
	if s.served != o.served {
		return o.served
	}
	return s.since < o.since
}

func newPlaces(total, perCard, queue int, patience time.Duration) *places {
	return &places{perCard: perCard, queue: queue, patience: patience, free: total, cards: map[string]*share{}}
}

func (p *places) take(ctx context.Context, card string) (done func(), ok bool) {
	ctx, cancel := context.WithTimeout(ctx, p.patience)
	defer cancel()
	answer := p.join(card)
	select {
	case ok = <-answer:
	case <-ctx.Done():
		p.leave(card, answer)
	}
	if !ok {
		return nil, false
	}
	return sync.OnceFunc(func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.giveBack(card)
	}), true
}

func (p *places) join(card string) chan bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	mine := p.cards[card]
	if mine == nil {
		p.turns++
		mine = &share{since: p.turns}
		p.cards[card] = mine
	}
	answer := make(chan bool, 1)
	mine.callers = append(mine.callers, answer)
	p.handOut()

	waiting, longest := 0, mine
	for _, s := range p.cards {
		waiting += len(s.callers)
		if len(s.callers) > len(longest.callers) {
			longest = s
		}
	}
	if waiting > p.queue {
		newest := len(longest.callers) - 1
		longest.callers[newest] <- false
		longest.callers = longest.callers[:newest]
		p.forget(card) // a longer one than ours has others left
	}
	return answer
}

// leave takes a caller out of the queue who does not wait any longer.
func (p *places) leave(card string, answer chan bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case ok := <-answer: // it came at the same moment
		if ok {
			p.giveBack(card)
		}
	default:
		s := p.cards[card]
		s.callers = slices.DeleteFunc(s.callers, func(c chan bool) bool { return c == answer })
		p.forget(card)
	}
}

// The three below need the lock.

func (p *places) giveBack(card string) {
	p.cards[card].held--
	p.free++
	p.handOut()
	p.forget(card)
}

func (p *places) handOut() {
	for p.free > 0 {
		var next *share
		for _, s := range p.cards {
			if len(s.callers) > 0 && s.held < p.perCard && (next == nil || s.before(next)) {
				next = s
			}
		}
		if next == nil {
			return
		}
		next.callers[0] <- true
		next.callers = next.callers[1:]
		next.held++
		p.free--
		p.turns++
		next.served, next.since = true, p.turns
	}
}

func (p *places) forget(card string) {
	if s := p.cards[card]; s.held == 0 && len(s.callers) == 0 {
		delete(p.cards, card)
	}
}
