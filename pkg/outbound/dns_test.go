package outbound_test

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/dns/dnsmessage"
)

// dnsServer answers every query for an A record with the addresses of the name.
type dnsServer struct {
	mu      sync.Mutex
	records map[string][]string
	conn    net.PacketConn
}

func newDNSServer(t *testing.T, records map[string][]string) *dnsServer {
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	server := &dnsServer{records: records, conn: conn}
	go server.serve()
	return server
}

func (s *dnsServer) set(name string, addresses ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records[name] = addresses
}

func (s *dnsServer) resolver() *net.Resolver {
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "udp", s.conn.LocalAddr().String())
		},
	}
}

func (s *dnsServer) serve() {
	buffer := make([]byte, 1500)
	for {
		n, client, err := s.conn.ReadFrom(buffer)
		if err != nil {
			return
		}
		if answer := s.answer(buffer[:n]); answer != nil {
			_, _ = s.conn.WriteTo(answer, client)
		}
	}
}

func (s *dnsServer) answer(query []byte) []byte {
	var message dnsmessage.Message
	if err := message.Unpack(query); err != nil || len(message.Questions) != 1 {
		return nil
	}

	question := message.Questions[0]
	name := strings.ToLower(question.Name.String())
	s.mu.Lock()
	addresses, ok := s.records[name[:len(name)-1]]
	s.mu.Unlock()

	message.Response, message.Additionals = true, nil
	if !ok {
		message.RCode = dnsmessage.RCodeNameError
	}
	for _, address := range addresses {
		addr := netip.MustParseAddr(address)
		header := dnsmessage.ResourceHeader{Name: question.Name, Class: question.Class}
		if addr.Is4() && question.Type == dnsmessage.TypeA {
			message.Answers = append(message.Answers, dnsmessage.Resource{Header: header, Body: &dnsmessage.AResource{A: addr.As4()}})
		} else if !addr.Is4() && question.Type == dnsmessage.TypeAAAA {
			message.Answers = append(message.Answers, dnsmessage.Resource{Header: header, Body: &dnsmessage.AAAAResource{AAAA: addr.As16()}})
		}
	}

	answer, _ := message.Pack()
	return answer
}
