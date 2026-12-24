package restfulresolver

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"

	"github.com/gofiber/fiber/v2/middleware/adaptor"
	"golang.org/x/net/http/httpguts"
)

// httpHandler serves the app with a server of net/http.
func (s *Server) httpHandler() http.HandlerFunc {
	handler := adaptor.FiberApp(s.App)

	return func(w http.ResponseWriter, r *http.Request) {
		if httpguts.HeaderValuesContainsToken(r.Header["Connection"], "upgrade") && r.Header.Get("Upgrade") != "" {
			s.serveUpgrade(w, r)
			return
		}

		handler(w, r)
	}
}

// serveUpgrade answers a request for a websocket. The adaptor of fiber only copies
// the response, so nothing would use the connection after that. fasthttp gets the
// connection instead, and reads the request again.
func (s *Server) serveUpgrade(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength != 0 {
		http.Error(w, "An upgrade request must not have a body", http.StatusBadRequest)
		return
	}

	// Routes and middlewares are only ready after the first call of Handler.
	s.Handler()

	conn, buffer, err := http.NewResponseController(w).Hijack()
	if err != nil {
		s.logger.Errorf("the server does not support websockets for this request: %v", err)
		http.Error(w, http.StatusText(http.StatusNotImplemented), http.StatusNotImplemented)
		return
	}

	request := &bytes.Buffer{}
	fmt.Fprintf(request, "%s %s HTTP/1.1\r\nHost: %s\r\n", r.Method, r.RequestURI, r.Host)
	_ = r.Header.Write(request) // A buffer has no errors.
	request.WriteString("\r\n")

	upgrade := &upgradeConn{Conn: conn, request: request, buffer: buffer.Reader, remoteAddr: conn.RemoteAddr()}
	if addr, err := net.ResolveTCPAddr("tcp", r.RemoteAddr); err == nil {
		upgrade.remoteAddr = addr
	}

	if err := s.Server().ServeConn(upgrade); err != nil {
		s.logger.Errorf("failed to serve a websocket: %v", err)
	}
}

var switchingProtocols = []byte("HTTP/1.1 101 ")

// upgradeConn is a connection with one request that is already read. Data of the
// client can only be read after the request is accepted. Otherwise, fasthttp would
// answer the next requests of the connection, which must go to the server of the
// caller.
type upgradeConn struct {
	net.Conn

	request    *bytes.Buffer
	buffer     *bufio.Reader // has what the first server read after the request
	remoteAddr net.Addr

	// Both are only written before fasthttp starts the handler of the websocket.
	responded, accepted bool
}

func (c *upgradeConn) Read(b []byte) (int, error) {
	if c.request.Len() > 0 {
		return c.request.Read(b)
	}
	if !c.accepted {
		return 0, io.EOF
	}

	return c.buffer.Read(b)
}

func (c *upgradeConn) Write(b []byte) (int, error) {
	if !c.responded {
		c.responded = true
		c.accepted = bytes.HasPrefix(b, switchingProtocols)
	}

	return c.Conn.Write(b)
}

func (c *upgradeConn) RemoteAddr() net.Addr {
	return c.remoteAddr
}
