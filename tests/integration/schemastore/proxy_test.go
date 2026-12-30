package schemastore

import (
	"net"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// proxy forwards to a server and cuts all connections after a statement.
type proxy struct {
	listener net.Listener
	server   string
	outage   time.Duration // no new connections after the cut
	until    atomic.Int64

	mu      sync.Mutex
	pattern *regexp.Regexp
	conns   map[net.Conn]bool
}

func newProxy(t *testing.T, server string, outage time.Duration) *proxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	p := &proxy{listener: listener, server: server, outage: outage, conns: map[net.Conn]bool{}}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			if p.isDown() {
				client.Close()
				continue
			}
			go p.serve(client)
		}
	}()
	return p
}

func (p *proxy) port() string {
	_, port, _ := net.SplitHostPort(p.listener.Addr().String())
	return port
}

func (p *proxy) isDown() bool { return time.Now().UnixMilli() < p.until.Load() }

// cutAfter cuts the connections as soon as the server has a statement that matches. The
// client gets no answer to it.
func (p *proxy) cutAfter(pattern string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pattern = regexp.MustCompile(pattern)
}

func (p *proxy) isLast(content []byte) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pattern == nil || !p.pattern.Match(content) {
		return false
	}
	p.pattern = nil
	return true
}

func (p *proxy) serve(client net.Conn) {
	defer client.Close()
	server, err := net.Dial("tcp", p.server)
	if err != nil {
		return
	}
	defer server.Close()
	p.mu.Lock()
	p.conns[client], p.conns[server] = true, true
	p.mu.Unlock()

	silent := atomic.Bool{}
	go func() {
		defer client.Close()
		buffer := make([]byte, 64<<10)
		for {
			n, err := server.Read(buffer)
			if n > 0 && !silent.Load() {
				_, _ = client.Write(buffer[:n])
			}
			if err != nil {
				return
			}
		}
	}()

	buffer := make([]byte, 64<<10)
	for {
		n, err := client.Read(buffer)
		if err != nil {
			return
		}
		last := p.isLast(buffer[:n])
		silent.Store(last)
		if _, err := server.Write(buffer[:n]); err != nil {
			return
		}
		if last {
			time.Sleep(200 * time.Millisecond) // The server executes it.
			p.until.Store(time.Now().Add(p.outage).UnixMilli())
			p.mu.Lock()
			for conn := range p.conns {
				conn.Close()
			}
			p.conns = map[net.Conn]bool{}
			p.mu.Unlock()
			return
		}
	}
}
