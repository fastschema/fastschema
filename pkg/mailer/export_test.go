package mailer

import (
	"net"
	"testing"
	"time"
)

// SetSMTPTimeout changes the timeout until the end of the test.
func SetSMTPTimeout(t *testing.T, timeout time.Duration) {
	previous := smtpTimeout
	smtpTimeout = timeout
	t.Cleanup(func() { smtpTimeout = previous })
}

// SetImplicitTLSPort changes the port for implicit TLS until the end of the test.
func SetImplicitTLSPort(t *testing.T, port int) {
	previous := implicitTLSPort
	implicitTLSPort = port
	t.Cleanup(func() { implicitTLSPort = previous })
}

// SetSMTPAddress connects to the address, whatever the host of the mailer is.
func SetSMTPAddress(t *testing.T, addr string) {
	previous := smtpDial
	smtpDial = func(network, _ string, timeout time.Duration) (net.Conn, error) {
		return previous(network, addr, timeout)
	}
	t.Cleanup(func() { smtpDial = previous })
}
