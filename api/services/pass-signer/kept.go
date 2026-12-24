package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"sync"
	"time"
)

// kept holds the latest passes and contact files. A card is made to be shown
// around: a whole room may ask for the same one within seconds, and to draw it
// is the costly part.
var kept = shelf{room: 16 << 20, age: 10 * time.Minute}

// shelf finds an answer by all it was made from. The card is read each time,
// so a changed one is drawn again and a deleted one is not found. age is for
// the pictures, which are known by their address only, and for the data of
// cards that are gone.
type shelf struct {
	room int
	age  time.Duration

	mu  sync.Mutex
	all []finished // the last used at the end
}

type finished struct {
	of   [sha256.Size]byte
	made time.Time
	body []byte
}

func (s *shelf) get(of [sha256.Size]byte) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.all = slices.DeleteFunc(s.all, func(f finished) bool { return time.Since(f.made) > s.age })
	i := slices.IndexFunc(s.all, func(f finished) bool { return f.of == of })
	if i < 0 {
		return nil
	}
	f := s.all[i]
	s.all = append(slices.Delete(s.all, i, i+1), f)
	return f.body
}

func (s *shelf) put(of [sha256.Size]byte, body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.all = append(s.all, finished{of, time.Now(), body})
	size := 0
	for i := len(s.all) - 1; i >= 0; i-- {
		if size += len(s.all[i].body) + 1<<10; size > s.room {
			s.all = slices.Delete(s.all, 0, i+1)
			return
		}
	}
}

// answer gives the pass or contact file of a card: the one at hand, or what
// build makes of it. An answer that is not whole, because a picture did not
// come, is for this caller only. signs is what a pass is signed with: renewed
// files for Apple Wallet make another pass.
//
// The turn is that of the card and the kind: the contact file that the code on
// a pass leads to must not stand behind others because the pass was just made.
func answer(ctx context.Context, c *card, kind string, signs []byte, build func(turn string) (body []byte, whole bool, err error)) ([]byte, error) {
	fields, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	of := sha256.Sum256(slices.Concat(fields, []byte(kind), signs))
	if body := kept.get(of); body != nil {
		return body, nil
	}
	turn := c.Slug + " " + kind
	done, ok := inWork.take(ctx, turn)
	if !ok {
		return nil, errBusy
	}
	defer done()
	if body := kept.get(of); body != nil { // made while we waited
		return body, nil
	}
	body, whole, err := build(turn)
	if err == nil && whole {
		kept.put(of, body)
	}
	return body, err
}
