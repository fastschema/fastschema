package restfulresolver

import (
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// unusedConnAge is how long a client has to send its first request while the
// server shuts down.
const unusedConnAge = 500 * time.Millisecond

// unusedConns knows the connections that have not sent anything yet. Browsers
// and load balancers open them in advance, and fasthttp does not tell them apart
// from connections with a running request when it shuts down.
type unusedConns struct {
	mu    sync.Mutex
	conns map[*trackedConn]time.Time

	shuttingDown atomic.Bool
	kept         map[*trackedConn]struct{} // see trackedConn.Close
}

// closeKept closes what is still open when all requests are finished.
func (u *unusedConns) closeKept() {
	u.mu.Lock()
	defer u.mu.Unlock()
	for conn := range u.kept {
		_ = conn.TCPConn.Close()
	}
	u.kept = nil
}

func (u *unusedConns) add(conn *trackedConn) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.conns == nil {
		u.conns = make(map[*trackedConn]time.Time)
	}
	u.conns[conn] = time.Now()
}

func (u *unusedConns) remove(conn *trackedConn) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.conns, conn)
}

func (u *unusedConns) keep(conn *trackedConn) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.kept == nil {
		u.kept = make(map[*trackedConn]struct{})
	}
	u.kept[conn] = struct{}{}
}

func (u *unusedConns) forget(conn *trackedConn) {
	if !conn.closing.Load() {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.kept, conn)
}

// closeUntil closes unused connections until done is closed.
func (u *unusedConns) closeUntil(done <-chan struct{}) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		u.mu.Lock()
		for conn, opened := range u.conns {
			if time.Since(opened) >= unusedConnAge {
				_ = conn.TCPConn.Close()
				delete(u.conns, conn)
			}
		}
		u.mu.Unlock()

		select {
		case <-done:
			return
		case <-ticker.C:
		}
	}
}

type trackedListener struct {
	net.Listener

	unused *unusedConns
}

func (l *trackedListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}

	tcpConn, ok := conn.(*net.TCPConn)
	if !ok {
		return conn, nil
	}

	tracked := &trackedConn{TCPConn: tcpConn, unused: l.unused}
	l.unused.add(tracked)
	return tracked, nil
}

type trackedConn struct {
	*net.TCPConn

	unused *unusedConns
	used   atomic.Bool

	reading  atomic.Bool // a goroutine is in Read
	pending  atomic.Bool // data was read after the last response
	closing  atomic.Bool // Close was called while the server shuts down
	hijacked atomic.Bool // the connection does not belong to fasthttp anymore
}

func (c *trackedConn) Read(b []byte) (n int, err error) {
	c.reading.Store(true)
	defer c.reading.Store(false)

	for {
		n, err = c.TCPConn.Read(b)
		if n > 0 {
			c.setUsed()
			c.pending.Store(true)
			return n, err
		}

		// Close has interrupted a request that is not received completely.
		if err != nil && c.closing.Load() && c.pending.Load() && !c.hijacked.Load() &&
			errors.Is(err, os.ErrDeadlineExceeded) {
			if err = c.SetReadDeadline(time.Time{}); err == nil {
				continue
			}
		}
		if err != nil {
			c.pending.Store(false)
		}

		return n, err
	}
}

func (c *trackedConn) Write(b []byte) (int, error) {
	c.pending.Store(false)
	return c.TCPConn.Write(b)
}

// ReadFrom is used instead of Write to send files.
func (c *trackedConn) ReadFrom(r io.Reader) (int64, error) {
	c.pending.Store(false)
	return c.TCPConn.ReadFrom(r)
}

// Close closes the connection, unless a request has just arrived on it while the
// server shuts down.
//
// fasthttp closes idle connections then, and still sees a connection as idle for
// a moment after it has read a request. The request would be handled, but not
// answered. So the first Close only stops the reading. The request is answered
// with "Connection: close", and fasthttp calls Close again.
func (c *trackedConn) Close() error {
	if c.unused.shuttingDown.Load() && !c.hijacked.Load() && !c.closing.Load() {
		// The order is the reverse of the one in Read.
		reading, pending := c.reading.Load(), c.pending.Load()
		if (reading || pending) && c.closing.CompareAndSwap(false, true) {
			c.unused.keep(c)
			if reading {
				return c.SetReadDeadline(time.Now())
			}
			return nil
		}
	}

	c.setUsed()
	c.unused.forget(c)
	return c.TCPConn.Close()
}

func (c *trackedConn) setUsed() {
	if !c.used.Load() && c.used.CompareAndSwap(false, true) {
		c.unused.remove(c)
	}
}
