package main

import (
	"context"
	"slices"
	"sync"
	"time"
)

// inWork has a place for each pass or contact file that may be made at the
// same time. Each holds up to 1 MB of pictures while it waits for its turn to
// be drawn.
var inWork = newPlaces(8, 2, 64, 5*time.Second)

// drawing lets one of them at a time work on pictures. A decoded picture and
// what is made of it take up to 12 MB, and a few at once would exceed the
// container's memory. Everybody in work may wait here.
var drawing = newPlaces(1, 1, 8, time.Minute)

// Never hold a place while talking to a caller: a slow one would stop others.

// A card stays known for so long after its last turn, unless there are more.
const (
	knownFor   = 10 * time.Minute
	knownCards = 4096
)

// places are shared by card (each kind of answer is one of its own, see answer)
// and not by request, because one person can ask for his card on any number of
// connections (fair queueing). A card holds perCard
// of them at most. A free one goes to a card that is not known, else to the
// one whose turn is the longest ago: with many cards that ask all the time one
// person stands behind everybody who asks now and then. Nobody waits longer
// than patience. When more than queue callers wait, the card with the most of
// them loses its newest one; among equals it is the card that is last in turn.
type places struct {
	perCard, queue int
	patience       time.Duration

	mu    sync.Mutex
	free  int
	turns int               // counts up, instead of a clock
	cards map[string]*share // those with a place or a caller waiting
	known map[string]*share // others that had a turn lately
}

type share struct {
	held    int
	served  bool        // had a turn
	last    time.Time   // when that was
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
	return &places{perCard: perCard, queue: queue, patience: patience, free: total, cards: map[string]*share{}, known: map[string]*share{}}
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
		mine = p.known[card]
		delete(p.known, card)
		if mine == nil || time.Since(mine.last) > knownFor {
			p.turns++
			mine = &share{since: p.turns}
		}
		p.cards[card] = mine
	}
	answer := make(chan bool, 1)
	mine.callers = append(mine.callers, answer)
	p.handOut()

	waiting, loser := 0, card
	for name, s := range p.cards {
		waiting += len(s.callers)
		l := p.cards[loser]
		if len(s.callers) > len(l.callers) || len(s.callers) == len(l.callers) && l.before(s) {
			loser = name
		}
	}
	if waiting > p.queue {
		l := p.cards[loser]
		newest := len(l.callers) - 1
		l.callers[newest] <- false
		l.callers = l.callers[:newest]
		p.forget(loser)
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
		next.served, next.last, next.since = true, time.Now(), p.turns
	}
}

// forget is for a card that may have neither a place nor callers any more.
func (p *places) forget(card string) {
	s := p.cards[card]
	if s.held > 0 || len(s.callers) > 0 {
		return
	}
	delete(p.cards, card)
	if !s.served {
		return
	}
	if len(p.known) >= knownCards {
		oldest := ""
		for name, k := range p.known {
			if oldest == "" || k.since < p.known[oldest].since {
				oldest = name
			}
		}
		delete(p.known, oldest)
	}
	s.callers = nil
	p.known[card] = s
}
