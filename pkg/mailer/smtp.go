package mailer

import (
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fastschema/fastschema/fs"
)

// smtpTimeout limits the time to send a mail. The default client has no limit, so
// that every mail would wait forever if the server does not answer.
var smtpTimeout = time.Minute

// Connections to this port are encrypted from the start, without STARTTLS.
var implicitTLSPort = 465

var smtpDial = net.DialTimeout

type SMTPConfig struct {
	DefaultSenderName string
	DefaultSenderMail string
	Host              string
	Port              int
	Username          string
	Password          string
	// Insecure accepts any certificate of the server, and sends the password even if
	// the connection is not encrypted.
	Insecure bool
}

type SMTPMailer struct {
	name   string
	config *SMTPConfig
}

func NewSMTPMailer(name string, config *SMTPConfig) (fs.Mailer, error) {
	if config.Host == "" {
		return nil, fmt.Errorf("mailer %s: host is required", name)
	}

	return &SMTPMailer{
		name:   name,
		config: config,
	}, nil
}

func (s *SMTPMailer) Driver() string {
	return "smtp"
}

func (s *SMTPMailer) Name() string {
	return s.name
}

func (s *SMTPMailer) Send(content *fs.Mail, froms ...mail.Address) error {
	if len(content.To) == 0 {
		return fmt.Errorf("mailer %s: no recipient", s.name)
	}

	from := append(froms, mail.Address{
		Name:    s.config.DefaultSenderName,
		Address: s.config.DefaultSenderMail,
	})[0]

	// Build the message. The recipients in Bcc must not be part of it.
	var messageBuilder strings.Builder
	writeHeader := func(name, value string) {
		fmt.Fprintf(&messageBuilder, "%s: %s\r\n", name, value)
	}
	writeHeader("From", from.String())
	writeHeader("To", strings.Join(content.To, ", "))
	if len(content.CC) > 0 {
		writeHeader("Cc", strings.Join(content.CC, ", "))
	}
	// Encoding also keeps line breaks from adding other headers. The addresses are
	// checked when they are sent to the server.
	writeHeader("Subject", mime.QEncoding.Encode("utf-8", content.Subject))
	writeHeader("MIME-Version", "1.0")
	writeHeader("Content-Type", `text/html; charset="UTF-8"`)
	writeHeader("Date", time.Now().Format(time.RFC1123Z))
	messageBuilder.WriteString("\r\n<html><body>")
	messageBuilder.WriteString(content.Body)
	messageBuilder.WriteString("</body></html>")
	message := messageBuilder.String()

	// Combine all recipients (To, Cc, Bcc)
	recipients := slices.Concat(content.To, content.CC, content.BCC)

	// Authentication
	var auth smtp.Auth
	if s.config.Username != "" {
		// PlainAuth refuses to send the password without encryption, except to localhost.
		auth = smtp.PlainAuth("", s.config.Username, s.config.Password, s.config.Host)
		if s.config.Insecure {
			auth = &insecureAuth{username: s.config.Username, password: s.config.Password}
		}
	}

	return s.send(auth, from.Address, recipients, []byte(message))
}

// insecureAuth is smtp.PlainAuth without the check of the connection.
type insecureAuth struct {
	username, password string
}

func (a *insecureAuth) Start(*smtp.ServerInfo) (string, []byte, error) {
	return "PLAIN", []byte("\x00" + a.username + "\x00" + a.password), nil
}

func (a *insecureAuth) Next(_ []byte, more bool) ([]byte, error) {
	if more {
		return nil, errors.New("smtp: unexpected challenge of the server")
	}

	return nil, nil
}

// send does the same as smtp.SendMail, but with a timeout and implicit TLS.
func (s *SMTPMailer) send(auth smtp.Auth, from string, recipients []string, message []byte) (err error) {
	addr := net.JoinHostPort(s.config.Host, strconv.Itoa(s.config.Port))
	conn, err := smtpDial("tcp", addr, smtpTimeout)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(smtpTimeout)); err != nil {
		return err
	}

	tlsConfig := &tls.Config{
		ServerName:         s.config.Host,
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: s.config.Insecure, // only if the config allows it
	}
	implicitTLS := s.config.Port == implicitTLSPort
	if implicitTLS {
		tlsConn := tls.Client(conn, tlsConfig)
		if err := tlsConn.Handshake(); err != nil {
			_ = conn.Close()
			return err
		}
		conn = tlsConn
	}

	client, err := smtp.NewClient(conn, s.config.Host)
	if err != nil {
		return err
	}
	defer client.Close()

	if ok, _ := client.Extension("STARTTLS"); ok && !implicitTLS {
		if err := client.StartTLS(tlsConfig); err != nil {
			return err
		}
	}

	if auth != nil {
		if ok, _ := client.Extension("AUTH"); !ok {
			return errors.New("smtp: server doesn't support AUTH")
		}
		if err := client.Auth(auth); err != nil {
			return err
		}
	}

	if err := client.Mail(from); err != nil {
		return err
	}
	for _, recipient := range recipients {
		if err := client.Rcpt(recipient); err != nil {
			return err
		}
	}

	w, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(message); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}

	return client.Quit()
}
