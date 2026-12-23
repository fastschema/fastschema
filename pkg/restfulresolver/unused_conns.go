package restfulresolver

import (
	"net"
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
}

func (c *trackedConn) Read(b []byte) (int, error) {
	n, err := c.TCPConn.Read(b)
	if n > 0 {
		c.setUsed()
	}
	return n, err
}

func (c *trackedConn) Close() error {
	c.setUsed()
	return c.TCPConn.Close()
}

func (c *trackedConn) setUsed() {
	if !c.used.Load() && c.used.CompareAndSwap(false, true) {
		c.unused.remove(c)
	}
}
