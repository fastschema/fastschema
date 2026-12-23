package mailer_test

import (
	"mime"
	"net"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/mailer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewSMTPMailer(t *testing.T) {
	tests := []struct {
		name    string
		config  *mailer.SMTPConfig
		wantErr bool
	}{
		{
			name: "valid config",
			config: &mailer.SMTPConfig{
				Host:     "smtp.example.com",
				Port:     587,
				Username: "user",
				Password: "pass",
			},
			wantErr: false,
		},
		{
			name: "missing host",
			config: &mailer.SMTPConfig{
				Host:     "",
				Port:     587,
				Username: "user",
				Password: "pass",
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mailer, err := mailer.NewSMTPMailer("testMailer", tt.config)
			if tt.wantErr {
				assert.Error(t, err)
				assert.Nil(t, mailer)
			} else {
				assert.NoError(t, err)
				assert.NotNil(t, mailer)
			}
		})
	}
}

func TestSmtpMethods(t *testing.T) {
	// Invalid mock server address
	mock, err := mailer.CreateMockSMTPServer("invalid")
	assert.Error(t, err)
	assert.Nil(t, mock)

	mock, err = mailer.CreateMockSMTPServer()
	require.NoError(t, err)
	defer func() {
		assert.NoError(t, mock.Close())
	}()
	config := &mailer.SMTPConfig{
		Host:     mock.Host,
		Port:     mock.Port,
		Username: "user",
		Password: "pass",
	}

	smtpMailer, err := mailer.NewSMTPMailer("testMailer", config)
	assert.NoError(t, err)

	assert.Equal(t, "smtp", smtpMailer.Driver())
	assert.Equal(t, "testMailer", smtpMailer.Name())

	sampleMail := &fs.Mail{
		Subject: "Test",
		Body:    "Test body",
		CC:      []string{"ccuser@site.local"},
		BCC:     []string{"bccuser@site.local"},
	}

	// No recipient
	err = smtpMailer.Send(sampleMail)
	assert.Error(t, err)

	// With recipient
	sampleMail.To = []string{"touser@site.local"}
	from := mail.Address{Address: "admin@somesite.com"}
	err = smtpMailer.Send(sampleMail, from)
	assert.NoError(t, err)
	assert.Contains(t, string(mock.Backend.Messages[0]), "Test body")
}

func TestSMTPMessage(t *testing.T) {
	mock, err := mailer.CreateMockSMTPServer()
	require.NoError(t, err)
	defer func() { assert.NoError(t, mock.Close()) }()
	smtpMailer, err := mailer.NewSMTPMailer("test", &mailer.SMTPConfig{
		DefaultSenderMail: "sender@site.local",
		Host:              mock.Host,
		Port:              mock.Port,
	})
	require.NoError(t, err)

	to := append(make([]string, 0, 3), "to@site.local")
	require.NoError(t, smtpMailer.Send(&fs.Mail{
		Subject: "Chào bạn\r\nX-Injected: yes",
		To:      to,
		CC:      []string{"cc@site.local"},
		BCC:     []string{"hidden@site.local"},
	}))
	assert.Equal(t, []string{"to@site.local", "cc@site.local", "hidden@site.local"}, mock.Backend.Rcpts)
	assert.Empty(t, to[:2][1], "the list of the caller has changed")

	message := string(mock.Backend.Messages[0])
	assert.NotContains(t, message, "hidden@site.local")
	parsed, err := mail.ReadMessage(strings.NewReader(message))
	require.NoError(t, err)
	assert.Empty(t, parsed.Header.Get("X-Injected"))
	assert.Equal(t, "cc@site.local", parsed.Header.Get("Cc"))
	for _, char := range parsed.Header.Get("Subject") {
		require.Less(t, char, rune(128), "header must be ASCII")
	}
	subject, err := new(mime.WordDecoder).DecodeHeader(parsed.Header.Get("Subject"))
	require.NoError(t, err)
	assert.Contains(t, subject, "Chào bạn")

	assert.Error(t, smtpMailer.Send(&fs.Mail{To: []string{"to@site.local\r\nBcc: other@site.local"}}))
}

func TestSMTPTimeout(t *testing.T) {
	// A server that accepts connections but never answers.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listener.Close()

	mailer.SetSMTPTimeout(t, 200*time.Millisecond)
	smtpMailer, err := mailer.NewSMTPMailer("test", &mailer.SMTPConfig{
		Host: "127.0.0.1",
		Port: listener.Addr().(*net.TCPAddr).Port,
	})
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() { done <- smtpMailer.Send(&fs.Mail{To: []string{"to@site.local"}}) }()
	select {
	case err := <-done:
		assert.Error(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Send waits forever")
	}
}
