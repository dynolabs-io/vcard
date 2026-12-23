package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"syscall"
	"testing"
	"time"
)

// callWithoutReading sends a request and reads the first line of the answer
// only. Little of the rest fits into the buffers between the two.
func callWithoutReading(t *testing.T, srv *httptest.Server, path string) net.Conn {
	d := net.Dialer{Control: func(_, _ string, c syscall.RawConn) error {
		return c.Control(func(fd uintptr) { _ = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, 16<<10) })
	}}
	c, err := d.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	_, _ = fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: x\r\n\r\n", path)
	if line, err := bufio.NewReaderSize(c, 16).ReadSlice(' '); err != nil {
		t.Fatalf("%q %v", line, err)
	}
	return c
}

// answering sends 500 KB to everybody through a, on a server like ours, the
// same ones to those who ask for /same. What is received when an answer ends is
// how long it took.
func answering(t *testing.T, a *answers) (*httptest.Server, chan time.Duration) {
	ended := make(chan time.Duration, 100)
	same := bytes.Repeat([]byte("x"), 500<<10)
	srv := httptest.NewUnstartedServer(nil)
	srv.Config = newServer("", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, start := same, time.Now()
		if r.URL.Path != "/same" {
			body = bytes.Clone(same)
		}
		a.send(w, r, body)
		ended <- time.Since(start)
	}))
	srv.Start()
	t.Cleanup(srv.Close)
	return srv, ended
}

func TestUnreadAnswerEnds(t *testing.T) {
	a := &answers{room: 10 << 20, limit: time.Second}
	srv, ended := answering(t, a)
	c := callWithoutReading(t, srv, "/")
	select {
	case took := <-ended:
		if took < a.limit {
			t.Errorf("the kernel took all of it, or it ended after %v", took)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("an answer that nobody reads never ends")
	}
	if len(a.open) != 0 {
		t.Errorf("%d answers still open", len(a.open))
	}
	// The connection is reset, or the kernel would go on offering the rest.
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if n, err := io.Copy(io.Discard, c); !errors.Is(err, syscall.ECONNRESET) {
		t.Errorf("%d bytes, then %v", n, err)
	}

	// The next one on the same server is complete, twice on one connection.
	for range 2 {
		res, err := srv.Client().Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(res.Body)
		res.Body.Close()
		if len(b) != 500<<10 || res.ContentLength != 500<<10 || err != nil {
			t.Errorf("%d bytes of %d, %v", len(b), res.ContentLength, err)
		}
		time.Sleep(a.limit) // the limit of one answer is not that of the next
	}
}

// A complete answer is not thrown away with its connection.
func TestLateReaderGetsAll(t *testing.T) {
	body := bytes.Repeat([]byte("x"), 24<<10) // the caller's side takes 16, ours keeps the rest
	a := &answers{room: 10 << 20, limit: time.Minute}
	srv := httptest.NewUnstartedServer(nil)
	srv.Config = newServer("", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		a.send(w, r, body)
	}))
	srv.Start()
	defer srv.Close()
	c := callWithoutReading(t, srv, "/")
	time.Sleep(time.Second) // the server has closed it by now
	if b, err := io.ReadAll(c); !bytes.HasSuffix(b, body) || err != nil {
		t.Errorf("%d bytes, %v", len(b), err)
	}
}

func TestOldestUnreadAnswerMakesRoom(t *testing.T) {
	a := &answers{room: 3 * (500<<10 + perCaller), limit: time.Minute}
	srv, ended := answering(t, a)
	for i := range 6 {
		callWithoutReading(t, srv, "/")
		if i < 3 {
			continue
		}
		select {
		case <-ended:
		case <-time.After(10 * time.Second):
			t.Fatalf("caller %d: nobody was cut off", i+1)
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.open) != 3 {
		t.Errorf("%d answers open", len(a.open))
	}
}

// A room full of people who read slowly gets one answer, which is there once.
// Each of them costs something nevertheless.
func TestSameAnswerCountsOnce(t *testing.T) {
	a := &answers{room: 500<<10 + 10*perCaller, limit: time.Minute}
	srv, ended := answering(t, a)
	for range 10 {
		callWithoutReading(t, srv, "/same")
	}
	time.Sleep(100 * time.Millisecond)
	if len(ended) > 0 {
		t.Error("one of ten was cut off, although all have room")
	}
	callWithoutReading(t, srv, "/same")
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Error("callers cost nothing")
	}
}

// Both kinds of answer go out with the limit.
func TestPassAndContactFileHaveTheLimit(t *testing.T) {
	before := sending.limit
	sending.limit = 0
	defer func() { sending.limit = before }()
	api := cardsServer(t)
	srv := httptest.NewUnstartedServer(nil)
	srv.Config = newServer("", (&server{signer: throwawaySigner(t), apiBase: api.URL}).mux())
	srv.Start()
	defer srv.Close()
	for _, path := range []string{"/pass/apple?slug=abcd2345", "/v/abcd2345"} {
		if res, err := http.Get(srv.URL + path); err == nil {
			res.Body.Close()
			t.Errorf("%s: %d, although its time was up", path, res.StatusCode)
		}
	}
}
