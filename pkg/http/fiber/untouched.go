package fiberserver

import (
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/valyala/fasthttp"
)

// untouchedGrace is how long a connection may sit unused before shutdown
// closes it: long enough for a request already on the wire to arrive.
const untouchedGrace = 500 * time.Millisecond

// untouched tracks connections a client opened and has sent no request on.
// fasthttp marks a connection active as soon as it starts waiting for the
// first request, so at shutdown it cannot tell such a connection from a
// request in progress and waits for it until the read timeout: a load
// balancer's pre-opened connection would hold every shutdown for that long.
// net/http closes connections that stayed new for a few seconds; this does
// the same for fasthttp, telling the two apart by whether a handler ever ran.
type untouched struct {
	count atomic.Int64
	mu    sync.Mutex
	since map[net.Conn]time.Time
}

func newUntouched() *untouched {
	return &untouched{since: make(map[net.Conn]time.Time)}
}

// observe is the server's ConnState hook.
func (u *untouched) observe(conn net.Conn, state fasthttp.ConnState) {
	switch state {
	case fasthttp.StateNew:
		u.mu.Lock()
		u.since[conn] = time.Now()
		u.count.Add(1)
		u.mu.Unlock()
	case fasthttp.StateClosed, fasthttp.StateHijacked:
		u.forget(conn)
	case fasthttp.StateActive, fasthttp.StateIdle:
		// Every request passes through these; the first request forgets the
		// connection from the handler side, see Module.joinRuntimeContext.
	}
}

// forget stops tracking conn: it carried a request, or it is gone.
func (u *untouched) forget(conn net.Conn) {
	// nil for an app the module never served, as in-memory tests drive it.
	if u == nil || u.count.Load() == 0 {
		return
	}

	u.mu.Lock()
	defer u.mu.Unlock()

	if _, tracked := u.since[conn]; tracked {
		delete(u.since, conn)
		u.count.Add(-1)
	}
}

// closeStale closes the connections that have gone unused for the grace.
func (u *untouched) closeStale() {
	u.mu.Lock()
	defer u.mu.Unlock()

	for conn, since := range u.since {
		if time.Since(since) >= untouchedGrace {
			_ = conn.Close()
		}
	}
}

// closeUntil keeps closing stale connections until stop is closed, for the
// ones that were still within the grace when shutdown began.
func (u *untouched) closeUntil(stop <-chan struct{}) {
	ticker := time.NewTicker(untouchedGrace)
	defer ticker.Stop()

	for {
		u.closeStale()

		select {
		case <-stop:
			return
		case <-ticker.C:
		}
	}
}
