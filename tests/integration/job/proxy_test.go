package job

import (
	"net"
	"sync"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/stretchr/testify/require"
)

// proxy is between an app and its database. Once it is frozen, the connections stay open
// and new ones are accepted, but nothing arrives.
type proxy struct {
	listener net.Listener
	target   string
	stop     chan struct{}

	mu     sync.Mutex
	frozen chan struct{} // closed while the data flows
	conns  []net.Conn
}

// throughProxy returns the config of a client that uses the proxy.
func throughProxy(t *testing.T, config *db.Config) (*db.Config, *proxy) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	p := &proxy{
		listener: listener, target: net.JoinHostPort(config.Host, config.Port),
		stop: make(chan struct{}), frozen: make(chan struct{}),
	}
	close(p.frozen)
	t.Cleanup(p.close)
	go p.run()

	config = config.Clone()
	config.Host, config.Port, err = net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	return config, p
}

func (p *proxy) run() {
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		server, err := net.Dial("tcp", p.target)
		if err != nil {
			_ = client.Close()
			continue
		}
		p.mu.Lock()
		p.conns = append(p.conns, client, server)
		p.mu.Unlock()
		go p.copy(server, client)
		go p.copy(client, server)
	}
}

func (p *proxy) copy(to, from net.Conn) {
	defer to.Close()
	defer from.Close()
	buffer := make([]byte, 32<<10)
	for {
		n, err := from.Read(buffer)
		p.mu.Lock()
		frozen := p.frozen
		p.mu.Unlock()
		select {
		case <-frozen:
		case <-p.stop:
			return
		}
		if n > 0 {
			if _, err := to.Write(buffer[:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *proxy) freeze() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.frozen = make(chan struct{})
}

func (p *proxy) close() {
	close(p.stop)
	_ = p.listener.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, conn := range p.conns {
		_ = conn.Close()
	}
}
