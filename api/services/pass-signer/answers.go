package main

import (
	"context"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"
)

// sending has room for 32 answers of up to 0.5 MB that their callers have not
// read yet. In a minute a phone with 3 KB a second gets a pass with photo and
// logo, about 160 KB.
var sending = answers{room: 32, limit: time.Minute}

// sendBuffer is what the kernel may keep of an answer. Left alone it takes all
// of it, out of the memory of the container and where no time limit counts.
const sendBuffer = 16 << 10

// answers are the ones on their way, the oldest first. One that nobody reads
// ends when its time is up, or earlier when there are too many: the oldest is
// cut off, so that callers who never read keep nobody else from his pass.
type answers struct {
	room  int
	limit time.Duration

	mu   sync.Mutex
	open []*http.ResponseController
}

func (a *answers) send(w http.ResponseWriter, r *http.Request, body []byte) {
	me := http.NewResponseController(w)
	_ = me.SetWriteDeadline(time.Now().Add(a.limit))
	conn, tcp := r.Context().Value(connection{}).(*net.TCPConn)
	if tcp {
		_ = conn.SetLinger(0) // when it is cut off, the kernel drops its part as well
	}
	a.mu.Lock()
	a.open = append(a.open, me)
	for _, old := range a.open[:max(0, len(a.open)-a.room)] {
		_ = old.SetWriteDeadline(time.Now())
	}
	a.mu.Unlock()

	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, err := w.Write(body)
	if err == nil {
		err = me.Flush()
	}

	a.mu.Lock()
	a.open = slices.DeleteFunc(a.open, func(c *http.ResponseController) bool { return c == me })
	a.mu.Unlock()
	if tcp && err == nil {
		_ = conn.SetLinger(-1) // as usual
	}
}

type connection struct{}

// prepare is for each new connection of the server.
func prepare(ctx context.Context, c net.Conn) context.Context {
	if tcp, ok := c.(*net.TCPConn); ok {
		_ = tcp.SetWriteBuffer(sendBuffer)
	}
	return context.WithValue(ctx, connection{}, c)
}

func newServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr: addr, Handler: h, ConnContext: prepare,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute, // also ends one whose last answer nobody read
	}
}
