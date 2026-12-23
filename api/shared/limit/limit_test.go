package limit

import (
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestFromEnv(t *testing.T) {
	for v, want := range map[string]int{"": 0, "0": 0, "120": 120, "-1": -1, "many": -1, "1.5": -1} {
		t.Setenv("ANON_WRITES_PER_MINUTE", v)
		got, err := FromEnv()
		if err != nil {
			got = -1
		}
		if got != want {
			t.Errorf("%q: %d, %v", v, got, err)
		}
	}
}

func TestZeroIsNoLimit(t *testing.T) {
	l := New("photo", 0)
	for range 1000 {
		if l.Refuse(httptest.NewRecorder()) {
			t.Fatal("refused")
		}
	}
}

func TestOneMinute(t *testing.T) {
	l := New("photo", 3)
	refused := func() (bool, string) {
		rec := httptest.NewRecorder()
		no := l.Refuse(rec)
		if no != (rec.Code == 429) {
			t.Fatalf("refused %v with status %d", no, rec.Code)
		}
		return no, rec.Header().Get("Retry-After")
	}
	for i := range 3 {
		if no, _ := refused(); no {
			t.Fatalf("write %d refused", i+1)
		}
	}
	l.since = l.since.Add(-30500 * time.Millisecond) // half a minute later
	if no, after := refused(); !no || after != "30" {
		t.Errorf("fourth write: refused %v, Retry-After %q", no, after)
	}
	l.since = l.since.Add(-30 * time.Second) // the minute is over
	if no, _ := refused(); no {
		t.Error("refused in the next minute")
	}
}

func TestTotalUnderLoad(t *testing.T) {
	l := New("photo", 50)
	var taken atomic.Int32
	var wg sync.WaitGroup
	for range 200 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !l.Refuse(httptest.NewRecorder()) {
				taken.Add(1)
			}
		}()
	}
	wg.Wait()
	if n := taken.Load(); n != 50 {
		t.Errorf("%d writes accepted", n)
	}
}
