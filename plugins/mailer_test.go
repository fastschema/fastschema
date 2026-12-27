package plugins_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/mailer"
	"github.com/fastschema/fastschema/plugins"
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

}

// failingMailApp has a mail client whose connection fails.
type failingMailApp struct {
	*fastschema.App

	err error
}

type failingMailer struct {
	fs.Mailer

	err error
}

func (a *failingMailApp) Mailer(...string) fs.Mailer { return &failingMailer{err: a.err} }

func (m *failingMailer) Send(*fs.Mail, ...mail.Address) error { return m.err }

// The reason is only in the log, because it has the address of the mail server. The time
// limit of the mail client is not the one of the function.
func TestMailerError(t *testing.T) {
	log := logger.CreateMockLogger(true)
	config := mailConfig("127.0.0.1", 1)
	config.Logger = log
	app, _ := newAccessPlugin(t, config, mailPlugin)
	for _, reason := range []error{errors.New("refused"), context.DeadlineExceeded, context.Canceled} {
		connection := &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 25}, Err: reason}
		plugin, err := plugins.NewPlugin(&failingMailApp{App: app, err: connection}, "data/plugins/test-plugin", nil, nil)
		require.NoError(t, err)
		_, err = plugin.InvokeJsFunc("send", map[string]any{"to": "a@site.local", "subject": "s", "body": "b"})
		require.ErrorContains(t, err, "the mail could not be sent, see the log")
		assert.NotContains(t, err.Error(), "127.0.0.1")
		assert.Contains(t, log.Last().String(), connection.Error())
	}
}

// A plugin can keep everything that it got in an earlier call.
func TestValuesAreKeptBetweenCalls(t *testing.T) {
	server, err := mailer.CreateMockSMTPServer()
	require.NoError(t, err)
	api := httptest.NewServer(http.HandlerFunc(echoHandler))
	defer api.Close()
	t.Setenv("PLUGIN_TEST_KEY", "value")
	config := mailConfig(server.Host, server.Port)
	config.PluginConfig.FetchHosts, config.PluginConfig.Secrets = []string{"*"}, []string{"PLUGIN_TEST_KEY"}
	_, plugin := newAccessPlugin(t, config, `
		let kept;
		const run = async base => {
			const mail = { to: 'a@site.local', subject: 's', body: 'b' };
			if (!kept) {
				const controller = new AbortController(), mailer = $mailer();
				kept = {
					calls: 0, controller, mailer, send: mailer.Send, fetch, secret: $secret, signal: AbortSignal.timeout(60000),
					response: await fetch(base + '/first', { signal: controller.signal }), promise: fetch(base + '/promise'),
				};
				await kept.promise;
			}
			kept.calls++;
			kept.mailer.Send(mail);
			kept.send(mail);
			const { path } = await (await kept.fetch(base + '/next', { signal: kept.signal })).json();
			const first = (await kept.response.json()).path + kept.response.headers.get('x-list') + (await kept.promise).status;
			if (kept.calls === 3) kept.controller.abort();
			const aborted = await kept.fetch(base, { signal: kept.controller.signal }).then(() => 'response', e => e.name);
			return [kept.calls, path, first, kept.secret('PLUGIN_TEST_KEY'), aborted].join(' ');
		};
		export default { run };
	`)
	for i, expected := range []string{"response", "response", "AbortError"} {
		result, err := plugin.InvokeJsFunc("run", api.URL)
		require.NoError(t, err, "call %d", i+1)
		assert.Equal(t, fmt.Sprintf("%d /next /firsta, b201 value %s", i+1, expected), result)
	}
	assert.Len(t, server.Backend.Messages, 6)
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
