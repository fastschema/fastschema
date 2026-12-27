package plugins

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/mail"
	"slices"
	"strings"

	"github.com/fastschema/fastschema/fs"
)

// maxMailRecipients is the number of addresses in to, cc and bcc of one mail.
const maxMailRecipients = 50

// Mailer sends mails for a plugin. It hides the mail client, whose Send can also
// change the sender.
type Mailer struct {
	// The call is read in Send, because a plugin can keep the mailer for the next calls.
	runtime *pluginRuntime
}

// Send sends a mail with the default client. The fields are to, cc, bcc, subject and
// either body for a text or html.
func (m *Mailer) Send(fields map[string]any) error {
	content, err := parseMail(fields)
	if err != nil {
		return fmt.Errorf("$mailer: %w", err)
	}

	plugin, call := m.runtime.plugin, m.runtime.call.Load()
	app, ok := plugin.app.(interface {
		Mailer(names ...string) fs.Mailer
	})
	if !ok || app.Mailer() == nil {
		return errors.New("$mailer: no mail client is configured")
	}

	send := func() error { return app.Mailer().Send(content) }
	if call == nil {
		err = send()
	} else {
		err = call.wait(send)
	}

	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return errors.New("$mailer: the time limit of the function ended before the mail was sent")
	case errors.Is(err, errTooManyCalls):
		return fmt.Errorf("$mailer: %w", err)
	}

	// The error can have the address of the mail server, and this one may reach a user.
	if logger := plugin.app.Logger(); logger != nil {
		logger.Errorf("plugin %s: send mail: %v", plugin.name, err)
	}

	return errors.New("$mailer: the mail could not be sent, see the log")
}

func parseMail(fields map[string]any) (*fs.Mail, error) {
	for name := range fields {
		if !slices.Contains([]string{"to", "cc", "bcc", "subject", "body", "html"}, name) {
			return nil, fmt.Errorf("unknown field %s", name)
		}
	}

	content := &fs.Mail{}
	for name, target := range map[string]*[]string{"to": &content.To, "cc": &content.CC, "bcc": &content.BCC} {
		addresses, err := mailAddresses(fields[name])
		if err != nil {
			return nil, fmt.Errorf("%s %w", name, err)
		}
		*target = addresses
	}

	if len(content.To) == 0 {
		return nil, errors.New("there is no recipient in to")
	}
	if len(content.To)+len(content.CC)+len(content.BCC) > maxMailRecipients {
		return nil, fmt.Errorf("a mail can have at most %d recipients", maxMailRecipients)
	}

	subject, ok := fields["subject"].(string)
	if !ok || strings.ContainsAny(subject, "\r\n\x00") {
		return nil, errors.New("subject must be a string of one line")
	}
	content.Subject = subject

	text, isText := fields["body"].(string)
	markup, isHTML := fields["html"].(string)
	if isText == isHTML {
		return nil, errors.New("one of body or html must be a string, but not both body and html")
	}

	// The client sends all mails as HTML.
	content.Body = markup
	if isText {
		content.Body = strings.ReplaceAll(html.EscapeString(text), "\n", "<br>\n")
	}

	return content, nil
}

func mailAddresses(value any) ([]string, error) {
	var addresses []string
	switch value := value.(type) {
	case nil:
		return nil, nil
	case string:
		addresses = []string{value}
	case []string:
		addresses = value
	case []any:
		for _, item := range value {
			address, ok := item.(string)
			if !ok {
				return nil, errors.New("must be an address or a list of addresses")
			}
			addresses = append(addresses, address)
		}
	default:
		return nil, errors.New("must be an address or a list of addresses")
	}

	for _, address := range addresses {
		// The addresses are a part of the headers. The form "Name <address>" and quoted
		// names, which can have any character, are not equal to the parsed address.
		parsed, err := mail.ParseAddress(address)
		if err != nil || parsed.Address != address || strings.ContainsAny(address, " \t\r\n\x00,;<>\"") {
			return nil, fmt.Errorf("has an invalid address %q", address)
		}
	}

	return addresses, nil
}
