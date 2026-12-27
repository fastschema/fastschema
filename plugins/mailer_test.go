package plugins_test

import (
	"net"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/mailer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const mailPlugin = `
const send = async mail => { await $mailer().Send(mail); return 'sent'; };
const many = count => $mailer().Send({ to: Array.from({ length: count }, (_, i) => 'u' + i + '@site.local'), subject: 's', body: 'b' });
const Config = () => { $mailer().Send({ to: 'a@site.local', subject: 's', body: 'b' }); };
export default { Config, send, many };
`

func mailConfig(host string, port int) *fs.Config {
	return &fs.Config{
		PluginConfig: &fs.PluginConfig{Mail: true},
		MailConfig: &fs.MailConfig{SenderName: "App", SenderMail: "app@site.local", Clients: []fs.Map{{
			"name": "smtp", "driver": "smtp", "host": host, "port": float64(port),
		}}},
	}
}

func TestMailer(t *testing.T) {
	server, err := mailer.CreateMockSMTPServer()
	require.NoError(t, err)
	_, plugin := newAccessPlugin(t, mailConfig(server.Host, server.Port), mailPlugin)

	result, err := plugin.InvokeJsFunc("send", map[string]any{
		"to": []string{"a@site.local", "b@site.local"}, "cc": "c@site.local", "bcc": []string{"d@site.local"},
		"subject": "Xin chào", "body": "1 < 2\n<b>next</b>",
	})
	require.NoError(t, err)
	assert.Equal(t, "sent", result)
	assert.Equal(t, []string{"app@site.local"}, server.Backend.Froms)
	assert.Equal(t, []string{"a@site.local", "b@site.local", "c@site.local", "d@site.local"}, server.Backend.Rcpts)
	message := string(server.Backend.Messages[0])
	assert.Contains(t, message, "To: a@site.local, b@site.local\r\nCc: c@site.local\r\n")
	assert.NotContains(t, message, "d@site.local")
	assert.Contains(t, message, "1 &lt; 2<br>\r\n&lt;b&gt;next&lt;/b&gt;")

	_, err = plugin.InvokeJsFunc("send", map[string]any{"to": "a@site.local", "subject": "s", "html": "<b>bold</b>"})
	require.NoError(t, err)
	assert.Contains(t, string(server.Backend.Messages[1]), "<b>bold</b>")

	// A line break in the subject must not become a header.
	_, err = plugin.InvokeJsFunc("send", map[string]any{"to": "a@site.local", "subject": "s\r\nBcc: x@site.local", "body": "b"})
	require.ErrorContains(t, err, "subject")

	valid := func(changes map[string]any) map[string]any {
		mail := map[string]any{"to": "a@site.local", "subject": "s", "body": "b"}
		for name, value := range changes {
			mail[name] = value
		}
		return mail
	}
	for _, address := range []string{
		"", "a", "a@site.local\r\nBcc: x@site.local", "a@site.local\nBcc: x@site.local", "a@site.local, b@site.local",
		"Name <a@site.local>", "<a@site.local>", "\"a\r\nb\"@site.local", "a@site.local\x00",
	} {
		for _, field := range []string{"to", "cc", "bcc"} {
			_, err = plugin.InvokeJsFunc("send", valid(map[string]any{field: []string{"ok@site.local", address}}))
			require.ErrorContains(t, err, field, "%q", address)
		}
	}
	for name, mail := range map[string]map[string]any{
		"no recipient":  {"cc": "a@site.local", "subject": "s", "body": "b"},
		"from":          valid(map[string]any{"from": "other@site.local"}),
		"body or html":  {"to": "a@site.local", "subject": "s"},
		"body and html": valid(map[string]any{"html": "h"}),
		"to must be":    valid(map[string]any{"to": 5}),
		"subject":       valid(map[string]any{"subject": 5}),
	} {
		_, err = plugin.InvokeJsFunc("send", mail)
		assert.ErrorContains(t, err, name)
	}
	assert.Len(t, server.Backend.Messages, 2)

	_, err = plugin.InvokeJsFunc("many", 51)
	require.ErrorContains(t, err, "50 recipients")
	_, err = plugin.InvokeJsFunc("many", 50)
	require.NoError(t, err)
}

func TestMailerIsOffOrMissing(t *testing.T) {
	mail := map[string]any{"to": "a@site.local", "subject": "s", "body": "b"}
	config := mailConfig("127.0.0.1", 1)
	config.PluginConfig = nil
	_, plugin := newAccessPlugin(t, config, mailPlugin)
	_, err := plugin.InvokeJsFunc("send", mail)
	require.ErrorContains(t, err, "APP_PLUGIN_MAIL")

	_, plugin = newAccessPlugin(t, &fs.Config{PluginConfig: &fs.PluginConfig{Mail: true}}, mailPlugin)
	_, err = plugin.InvokeJsFunc("send", mail)
	require.ErrorContains(t, err, "no mail client is configured")
	require.ErrorContains(t, plugin.Config(), "no mail client is configured")

	// The address of the mail server must not reach a user.
	_, plugin = newAccessPlugin(t, mailConfig("127.0.0.1", 1), mailPlugin)
	_, err = plugin.InvokeJsFunc("send", mail)
	require.ErrorContains(t, err, "the mail could not be sent")
	assert.NotContains(t, err.Error(), "127.0.0.1")
}

// The mail client has a longer time limit than the function.
func TestMailerTimeout(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listener.Close()
	config := mailConfig("127.0.0.1", listener.Addr().(*net.TCPAddr).Port)
	config.PluginTimeout = 1
	_, plugin := newAccessPlugin(t, config, mailPlugin)

	start := time.Now()
	_, err = plugin.InvokeJsFunc("send", map[string]any{"to": "a@site.local", "subject": "s", "body": "b"})
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "time limit") || strings.Contains(err.Error(), "interrupted"), err.Error())
	assert.Less(t, time.Since(start), 5*time.Second)
}
