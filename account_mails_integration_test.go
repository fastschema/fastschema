package fastschema_test

import (
	"encoding/json"
	"html"
	"io"
	"net"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-smtp"
	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	toolservice "github.com/fastschema/fastschema/services/tool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mailbox is a mail server that passes the mails to a channel.
type mailbox chan string

func (m mailbox) NewSession(*smtp.Conn) (smtp.Session, error) { return m, nil }
func (mailbox) Mail(string, *smtp.MailOptions) error          { return nil }
func (mailbox) Rcpt(string, *smtp.RcptOptions) error          { return nil }
func (mailbox) Reset()                                        {}
func (mailbox) Logout() error                                 { return nil }
func (m mailbox) Data(r io.Reader) error {
	data, err := io.ReadAll(r)
	m <- string(data)
	return err
}

func TestAccountMails(t *testing.T) {
	tests := []struct {
		name           string
		dashURL        string
		provider       fs.Map
		activationURL  string
		recoveryURL    string
		emailChangeURL string
	}{
		{
			"default", "", fs.Map{},
			"http://localhost:8000/dash/activate",
			"http://localhost:8000/dash/reset-password",
			"http://localhost:8000/dash/confirm-email",
		},
		{
			"dash on another host", "https://admin.example.com/", fs.Map{},
			"https://admin.example.com/activate",
			"https://admin.example.com/reset-password",
			"https://admin.example.com/confirm-email",
		},
		{
			"own pages", "", fs.Map{
				"activation_url":   "https://example.com/welcome",
				"recovery_url":     "https://example.com/recover",
				"email_change_url": "https://example.com/new-email",
			},
			"https://example.com/welcome", "https://example.com/recover", "https://example.com/new-email",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnvs(t)
			mails := make(mailbox, 1)
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			mailServer := smtp.NewServer(mails)
			go func() { _ = mailServer.Serve(listener) }()
			t.Cleanup(func() { _ = mailServer.Close() })

			tt.provider["activation_method"] = "email"
			config := &fs.Config{
				AuthConfig:        &fs.AuthConfig{Providers: map[string]fs.Map{"local": tt.provider}},
				HideResourcesInfo: true,
				Dir:               t.TempDir(),
				Port:              "8000",
				DashURL:           tt.dashURL,
				MailConfig: &fs.MailConfig{
					SenderMail: "app@example.com",
					Clients: []fs.Map{{
						"name": "test", "driver": "smtp", "host": "127.0.0.1", "insecure": true,
						"port": float64(listener.Addr().(*net.TCPAddr).Port),
					}},
				},
			}
			app, err := fastschema.New(config)
			require.NoError(t, err)
			shutdownAfter(t, app)
			require.NoError(t, toolservice.SetupRolesOnly(t.Context(), app.DB(), logger.CreateMockLogger(true)))
			require.NoError(t, app.Resources().Init())
			server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
				ResourceManager: app.Resources(),
				Logger:          logger.CreateMockLogger(true),
			}).Server()
			accessToken := ""
			send := func(method, path string, body any) (int, string) {
				data, err := json.Marshal(body)
				require.NoError(t, err)
				req := httptest.NewRequest(method, path, strings.NewReader(string(data)))
				req.Header.Set("Content-Type", "application/json")
				if accessToken != "" {
					req.Header.Set("Authorization", "Bearer "+accessToken)
				}
				resp, err := server.Test(req, -1)
				require.NoError(t, err)
				defer func() { assert.NoError(t, resp.Body.Close()) }()
				answer, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				return resp.StatusCode, string(answer)
			}

			nextMail := func() string {
				select {
				case mail := <-mails:
					return mail
				case <-time.After(10 * time.Second):
					t.Fatal("no mail was sent")
					return ""
				}
			}
			tokenOfMail := func(address string) string {
				mail := nextMail()
				match := regexp.MustCompile(`href="([^"]+)"`).FindStringSubmatch(mail)
				require.Len(t, match, 2, mail)
				link, err := url.Parse(html.UnescapeString(match[1]))
				require.NoError(t, err)
				token := link.Query().Get("token")
				link.RawQuery = ""
				assert.Equal(t, address, link.String())
				return token
			}

			_, methods := send("GET", "/api/auth/methods", nil)
			assert.Contains(t, methods, `"recovery":"link"`)

			status, answer := send("POST", "/api/auth/local/register", fs.Map{
				"username": "jane", "email": "jane@example.com", "password": "old-secret", "password_confirmation": "old-secret",
			})
			require.Equal(t, 200, status, answer)
			login := fs.Map{"login": "jane", "password": "old-secret"}
			status, _ = send("POST", "/api/auth/local/login", login)
			assert.NotEqual(t, 200, status, "the account is not active")
			status, _ = send("POST", "/api/auth/local/activate", fs.Map{"token": tokenOfMail(tt.activationURL)})
			assert.Equal(t, 200, status)
			status, _ = send("POST", "/api/auth/local/login", login)
			assert.Equal(t, 200, status)

			status, _ = send("POST", "/api/auth/local/recover", fs.Map{"email": "jane@example.com"})
			assert.Equal(t, 200, status)
			reset := fs.Map{"token": tokenOfMail(tt.recoveryURL), "password": "new-secret", "password_confirmation": "new-secret"}
			status, _ = send("POST", "/api/auth/local/recover/reset", reset)
			assert.Equal(t, 200, status)
			status, _ = send("POST", "/api/auth/local/login", fs.Map{"login": "jane", "password": "new-secret"})
			assert.Equal(t, 200, status)
			status, _ = send("POST", "/api/auth/local/recover/reset", reset)
			assert.NotEqual(t, 200, status, "the link works only once")

			_, answer = send("POST", "/api/auth/local/login", fs.Map{"login": "jane", "password": "new-secret"})
			var session struct {
				Data struct {
					Token string `json:"token"`
				} `json:"data"`
			}
			require.NoError(t, json.Unmarshal([]byte(answer), &session))
			accessToken = session.Data.Token
			status, answer = send("POST", "/api/auth/local/email/change", fs.Map{
				"new_email": "new@example.com", "current_password": "new-secret",
			})
			require.Equal(t, 200, status, answer)
			assert.Contains(t, nextMail(), "To: jane@example.com\r\n")
			confirm := fs.Map{"token": tokenOfMail(tt.emailChangeURL)}
			_, me := send("GET", "/api/auth/me", nil)
			assert.Contains(t, me, "jane@example.com", "the new address is not confirmed")
			accessToken = ""
			status, _ = send("POST", "/api/auth/local/email/confirm", confirm)
			assert.Equal(t, 200, status)
			status, _ = send("POST", "/api/auth/local/login", fs.Map{"login": "new@example.com", "password": "new-secret"})
			assert.Equal(t, 200, status)
		})
	}
}
