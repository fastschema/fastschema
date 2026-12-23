package mailer_test

import (
	"crypto/tls"
	"net"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/emersion/go-smtp"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/mailer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tlsServer starts a mail server with a certificate that nobody trusts.
func tlsServer(t *testing.T, implicit bool) (port int, backend *mailer.Backend) {
	t.Helper()
	web := httptest.NewTLSServer(nil)
	web.Close()
	config := &tls.Config{Certificates: web.TLS.Certificates}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port = listener.Addr().(*net.TCPAddr).Port

	backend = &mailer.Backend{}
	server := smtp.NewServer(backend)
	server.Domain = "localhost"
	if implicit {
		listener = tls.NewListener(listener, config)
	} else {
		server.TLSConfig = config // offers STARTTLS
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return port, backend
}

func send(t *testing.T, config *mailer.SMTPConfig) error {
	t.Helper()
	config.Username, config.Password, config.DefaultSenderMail = "user", "secret", "sender@site.local"
	smtpMailer, err := mailer.NewSMTPMailer("test", config)
	require.NoError(t, err)
	return smtpMailer.Send(&fs.Mail{To: []string{"to@site.local"}})
}

func TestSMTPWithTLS(t *testing.T) {
	for name, implicit := range map[string]bool{"STARTTLS": false, "implicit TLS": true} {
		t.Run(name, func(t *testing.T) {
			port, backend := tlsServer(t, implicit)
			if implicit {
				mailer.SetImplicitTLSPort(t, port)
			}

			err := send(t, &mailer.SMTPConfig{Host: "127.0.0.1", Port: port})
			var certificateError *tls.CertificateVerificationError
			assert.ErrorAs(t, err, &certificateError)
			assert.Empty(t, backend.Passwords)

			require.NoError(t, send(t, &mailer.SMTPConfig{Host: "127.0.0.1", Port: port, Insecure: true}))
			assert.Equal(t, []string{"secret"}, backend.Passwords)
			assert.Len(t, backend.Messages, 1)
		})
	}
}

func TestSMTPCredentialsWithoutTLS(t *testing.T) {
	mock, err := mailer.CreateMockSMTPServer()
	require.NoError(t, err)
	defer func() { assert.NoError(t, mock.Close()) }()
	// Localhost is an exception, so the server needs another name.
	const host = "mail.site.local"
	mailer.SetSMTPAddress(t, net.JoinHostPort(mock.Host, strconv.Itoa(mock.Port)))

	assert.ErrorContains(t, send(t, &mailer.SMTPConfig{Host: host, Port: mock.Port}), "unencrypted connection")
	assert.Empty(t, mock.Backend.Passwords)

	require.NoError(t, send(t, &mailer.SMTPConfig{Host: host, Port: mock.Port, Insecure: true}))
	assert.Equal(t, []string{"secret"}, mock.Backend.Passwords)
}
