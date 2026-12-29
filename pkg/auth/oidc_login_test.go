package auth_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/internal/oidctest"
	"github.com/fastschema/fastschema/pkg/auth"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOIDCLogin(t *testing.T) {
	t.Parallel()
	idp := oidctest.New(t)
	provider := newOIDCProvider(t, idp, nil)
	assert.Equal(t, "corp", provider.Name())
	assert.Zero(t, idp.Requests("/.well-known/openid-configuration"), "the app starts without the provider")

	browser := newOIDCBrowser()
	callback := browser.login(t, provider, idp)
	location, err := url.Parse(browser.location)
	require.NoError(t, err)
	query := location.Query()
	assert.Equal(t, idp.URL+"/authorize", location.Scheme+"://"+location.Host+location.Path)
	assert.Equal(t, "code", query.Get("response_type"))
	assert.Equal(t, oidctest.ClientID, query.Get("client_id"))
	assert.Equal(t, oidcCallback, query.Get("redirect_uri"))
	assert.Equal(t, "openid email profile", query.Get("scope"))
	assert.Equal(t, browser.args["auth_state"], query.Get("state"))
	assert.Equal(t, "S256", query.Get("code_challenge_method"))
	assert.Len(t, query.Get("code_challenge"), 43)
	assert.GreaterOrEqual(t, len(query.Get("nonce")), 32)

	require.Len(t, browser.written, 1)
	cookie := browser.written[0]
	assert.True(t, cookie.HTTPOnly)
	assert.False(t, cookie.Secure, "the app uses http")
	assert.Equal(t, "Lax", cookie.SameSite)
	assert.Equal(t, "/api/auth/corp/callback", cookie.Path)
	assert.WithinDuration(t, time.Now().Add(5*time.Minute), cookie.Expires, time.Minute)
	assert.NotContains(t, cookie.Value, query.Get("nonce"))

	user, err := browser.callback(provider, callback)
	require.NoError(t, err, browser.logs())
	assert.Equal(t, &fs.User{
		Provider: "corp", ProviderID: "user-1", ProviderUsername: "jane",
		ProviderProfileImage: "https://site.local/jane.png",
		Username:             "jane", Email: "jane@site.local", FirstName: "Jane", LastName: "Doe", Active: true,
	}, user)
	assert.Empty(t, browser.cookies["fs_oidc_corp"], "the cookie is removed")

	_, err = browser.signIn(t, provider, idp)
	require.NoError(t, err)
	assert.Equal(t, 1, idp.Requests("/.well-known/openid-configuration"))
	assert.Equal(t, 1, idp.Requests("/keys"))
	for _, form := range idp.TokenForms() {
		assert.NotEmpty(t, form.Get("code_verifier"))
	}
	assert.NotEqual(t, idp.TokenForms()[0].Get("code_verifier"), idp.TokenForms()[1].Get("code_verifier"))
}

func TestOIDCSecureCookie(t *testing.T) {
	t.Parallel()
	idp := oidctest.New(t)
	provider, err := auth.NewOIDCAuthProvider("corp", fs.Map{"type": "oidc", "issuer": idp.URL, "client_id": "id"},
		"https://site.local/app/api/auth/corp/callback", func() string { return oidcKey })
	require.NoError(t, err)
	browser := newOIDCBrowser()
	browser.login(t, provider, idp)
	assert.True(t, browser.written[0].Secure)
	assert.Equal(t, "/app/api/auth/corp/callback", browser.written[0].Path)
}

// TestOIDCRefusesCallbacks has callbacks that do not belong to the login of the browser.
func TestOIDCRefusesCallbacks(t *testing.T) {
	t.Parallel()
	idp := oidctest.New(t)
	provider := newOIDCProvider(t, idp, nil)
	refused := func(t *testing.T, browser *oidcBrowser, callback *url.URL) {
		t.Helper()
		requests := len(idp.TokenForms())
		user, err := browser.callback(provider, callback)
		assert.Nil(t, user)
		assert.ErrorContains(t, err, "[401]")
		assert.Len(t, idp.TokenForms(), requests, "the code must not be used")
	}
	set := func(callback *url.URL, name, value string) *url.URL {
		query := callback.Query()
		query.Set(name, value)
		return &url.URL{RawQuery: query.Encode()}
	}

	t.Run("another browser", func(t *testing.T) {
		callback := newOIDCBrowser().login(t, provider, idp)
		refused(t, newOIDCBrowser(), callback)

		victim := newOIDCBrowser()
		victim.login(t, provider, idp)
		refused(t, victim, callback)
	})
	t.Run("another state", func(t *testing.T) {
		browser := newOIDCBrowser()
		refused(t, browser, set(browser.login(t, provider, idp), "state", "other"))
	})
	t.Run("replayed callback", func(t *testing.T) {
		browser := newOIDCBrowser()
		callback := browser.login(t, provider, idp)
		cookie := browser.cookies["fs_oidc_corp"]
		_, err := browser.callback(provider, callback)
		require.NoError(t, err)
		refused(t, browser, callback)

		// The attacker has a copy of the cookie and a new code.
		browser.cookies["fs_oidc_corp"] = cookie
		refused(t, browser, set(callback, "code", "new"))
	})
	t.Run("changed cookie", func(t *testing.T) {
		browser := newOIDCBrowser()
		callback := browser.login(t, provider, idp)
		browser.cookies["fs_oidc_corp"] = strings.Repeat("ab", 100)
		refused(t, browser, callback)
	})
	t.Run("cookie of another provider", func(t *testing.T) {
		config := fs.Map{"type": "oidc", "issuer": idp.URL, "client_id": oidctest.ClientID}
		other, err := auth.NewOIDCAuthProvider("other", config, oidcCallback, func() string { return oidcKey })
		require.NoError(t, err)
		browser := newOIDCBrowser()
		callback := browser.login(t, other, idp)
		browser.cookies["fs_oidc_corp"] = browser.cookies["fs_oidc_other"]
		refused(t, browser, callback)
	})
	t.Run("expired login", func(t *testing.T) {
		browser := newOIDCBrowser()
		callback := browser.login(t, provider, idp)
		login := map[string]any{}
		require.NoError(t, json.Unmarshal([]byte(utils.Must(utils.Decrypt(browser.cookies["fs_oidc_corp"], oidcKey))), &login))
		login["expires_at"] = time.Now().Add(-time.Second).Unix()
		browser.cookies["fs_oidc_corp"] = utils.Must(utils.Encrypt(string(utils.Must(json.Marshal(login))), oidcKey))
		refused(t, browser, callback)
	})
	t.Run("another value with the same key", func(t *testing.T) {
		browser := newOIDCBrowser()
		callback := browser.login(t, provider, idp)
		data := utils.Must(utils.Decrypt(browser.cookies["fs_oidc_corp"], oidcKey))
		data = strings.ReplaceAll(data, "oidc-login", "something")
		browser.cookies["fs_oidc_corp"] = utils.Must(utils.Encrypt(data, oidcKey))
		refused(t, browser, callback)
	})
	t.Run("issuer of another provider", func(t *testing.T) {
		browser := newOIDCBrowser()
		refused(t, browser, set(browser.login(t, provider, idp), "iss", "https://other.example.com"))
	})
	t.Run("no code", func(t *testing.T) {
		browser := newOIDCBrowser()
		refused(t, browser, set(browser.login(t, provider, idp), "code", ""))
	})
	t.Run("error of the provider", func(t *testing.T) {
		browser := newOIDCBrowser()
		callback := set(browser.login(t, provider, idp), "error", "access_denied")
		refused(t, browser, set(callback, "error_description", "no\nway"))
		assert.Contains(t, browser.logs(), "access_denied")
		assert.Contains(t, browser.logs(), `no\nway`, "a line break could fake a line of the log")
	})
	t.Run("unknown code", func(t *testing.T) {
		browser := newOIDCBrowser()
		user, err := browser.callback(provider, set(browser.login(t, provider, idp), "code", "unknown"))
		assert.Nil(t, user)
		require.ErrorContains(t, err, "[401]")
		assert.NotContains(t, err.Error(), "invalid_grant")
		assert.Contains(t, browser.logs(), "invalid_grant")
	})
}

// TestOIDCIssuerInCallback has a provider that promises to send its issuer.
func TestOIDCIssuerInCallback(t *testing.T) {
	t.Parallel()
	idp := oidctest.New(t)
	idp.Discovery(func(document map[string]any) {
		document["authorization_response_iss_parameter_supported"] = true
	})
	provider := newOIDCProvider(t, idp, nil)
	_, err := newOIDCBrowser().signIn(t, provider, idp)
	assert.ErrorContains(t, err, "[401]")

	browser := newOIDCBrowser()
	callback := browser.login(t, provider, idp)
	callback.RawQuery += "&iss=" + url.QueryEscape(idp.URL)
	_, err = browser.callback(provider, callback)
	assert.NoError(t, err, browser.logs())
}

// TestOIDCClientSecret checks how the secret is sent, and that no log has it.
func TestOIDCClientSecret(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		secret  string
		methods []string
		form    string // the secret in the form
	}{
		"basic by default": {oidctest.ClientSecret, nil, ""},
		"post":             {oidctest.ClientSecret, []string{"client_secret_post"}, oidctest.ClientSecret},
		"both":             {oidctest.ClientSecret, []string{"client_secret_post", "client_secret_basic"}, ""},
		"public client":    {"", nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			idp := oidctest.New(t)
			idp.Discovery(func(document map[string]any) {
				if tt.methods != nil {
					document["token_endpoint_auth_methods_supported"] = tt.methods
				}
			})
			_, err := newOIDCBrowser().signIn(t, newOIDCProvider(t, idp, fs.Map{"client_secret": tt.secret}), idp)
			require.NoError(t, err)
			require.Len(t, idp.TokenForms(), 1)
			assert.Equal(t, tt.form, idp.TokenForms()[0].Get("client_secret"))
		})
	}

	t.Run("wrong secret", func(t *testing.T) {
		idp := oidctest.New(t)
		browser := newOIDCBrowser()
		_, err := browser.signIn(t, newOIDCProvider(t, idp, fs.Map{"client_secret": "wrong-secret"}), idp)
		require.ErrorContains(t, err, "[401]")
		assert.Contains(t, browser.logs(), "invalid_client")
		assert.NotContains(t, browser.logs()+err.Error(), "wrong-secret")
	})
}

func TestOIDCSecretInAnswer(t *testing.T) {
	t.Parallel()
	idp := oidctest.New(t)
	provider := newOIDCProvider(t, idp, nil)
	browser := newOIDCBrowser()
	callback := browser.login(t, provider, idp)
	query := callback.Query()
	query.Set("error", "invalid_client")
	query.Set("error_description", "wrong secret "+oidctest.ClientSecret)
	_, err := browser.callback(provider, &url.URL{RawQuery: query.Encode()})
	require.Error(t, err)
	assert.Contains(t, browser.logs(), "wrong secret [secret]")
	assert.NotContains(t, browser.logs()+err.Error(), oidctest.ClientSecret)
}

// A token endpoint can send the request back. The secret has another form there.
func TestOIDCSecretOfTheRequest(t *testing.T) {
	t.Parallel()
	const secret = `s3cr&t"+/= x`
	forms := []string{secret, url.QueryEscape(secret), "s3cr", base64.StdEncoding.EncodeToString(
		[]byte(oidctest.ClientID + ":" + url.QueryEscape(secret)))}
	for _, method := range []string{"client_secret_post", "client_secret_basic"} {
		for name, text := range map[string]string{
			"standard": `{"error":"invalid_grant","error_description":%s}`, "other": `{"message":%s}`, "no JSON": `<p>%s</p>`,
		} {
			t.Run(method+" "+name, func(t *testing.T) {
				t.Parallel()
				idp := oidctest.New(t)
				idp.Discovery(func(document map[string]any) {
					document["token_endpoint_auth_methods_supported"] = []string{method}
				})
				idp.Intercept(answer("/token", func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					values, _ := url.ParseQuery(string(body))
					sent, _ := json.Marshal(values.Get("client_secret") + " " + r.Header.Get("Authorization") + " " + string(body))
					if name != "no JSON" {
						w.Header().Set("Content-Type", "application/json")
					}
					w.WriteHeader(http.StatusBadRequest)
					_, _ = fmt.Fprintf(w, text, sent)
				}))
				browser := newOIDCBrowser()
				_, err := browser.signIn(t, newOIDCProvider(t, idp, fs.Map{"client_secret": secret}), idp)
				require.ErrorContains(t, err, "[401]")
				assert.Contains(t, browser.logs(), "400 Bad Request")
				if name == "standard" {
					assert.Contains(t, browser.logs(), "invalid_grant")
				}
				for _, form := range forms {
					assert.NotContains(t, browser.logs(), form)
				}
			})
		}
	}
}

// A provider can write the request into its error in any encoding. The log must only have
// parts of the answer in which no secret or token fits.
func TestOIDCLogOfRefusedRequests(t *testing.T) {
	t.Parallel()
	const secret = `s3 cr!t'(x)*/~<&>"%`
	forms := map[string]string{
		"query":     url.QueryEscape(secret),
		"path":      strings.ReplaceAll(url.QueryEscape(secret), "+", "%20"),
		"lower hex": "s3+cr%21t%27%28x%29%2a%2f~%3c%26%3e%22%25",
		"browser":   "s3%20cr!t'(x)*%2F~%3C%26%3E%22%25",
		"base64":    base64.RawURLEncoding.EncodeToString([]byte(secret)),
	}
	login := func(t *testing.T, path string, status int, body string) string {
		t.Helper()
		idp := oidctest.New(t)
		settings := fs.Map{}
		if path == "/token" {
			settings["client_secret"] = secret
		}
		idp.Claims(map[string]any{"email": nil})
		idp.Intercept(answer(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, strings.ReplaceAll(body, "{sent}", r.Header.Get("Authorization")))
		}))
		browser := newOIDCBrowser()
		_, err := browser.signIn(t, newOIDCProvider(t, idp, settings), idp)
		require.ErrorContains(t, err, "[401]")
		return browser.logs()
	}

	for name, form := range forms {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			logs := login(t, "/token", 400, `{"error":"invalid_request","error_description":"bad: client_secret=`+strings.ReplaceAll(form, `"`, "")+`"}`)
			assert.Contains(t, logs, "the token endpoint answered 400 Bad Request: invalid_request")
			assert.NotContains(t, logs, "bad:")
			logs = login(t, "/token", 400, `{"error":"client_secret=`+form+`"}`)
			assert.Contains(t, logs, "the token endpoint answered 400 Bad Request")
			assert.NotContains(t, logs, "client_secret")
			assert.NotContains(t, login(t, "/token", 400, `{"error":"`+form+`"}`), form)
		})
	}
	t.Run("an error with the status of a success", func(t *testing.T) {
		t.Parallel()
		logs := login(t, "/token", 200, `{"error":"invalid_grant","error_description":"{sent}","access_token":"a-token"}`)
		assert.Contains(t, logs, "invalid_grant")
		assert.NotContains(t, logs, "Basic")
		assert.NotContains(t, logs, "a-token")
	})
	for _, status := range []int{401, 403, 500, 599} {
		t.Run(fmt.Sprintf("user info %d", status), func(t *testing.T) {
			t.Parallel()
			logs := login(t, "/userinfo", status, "invalid token: {sent}")
			assert.Contains(t, logs, fmt.Sprintf("the user info endpoint answered %d", status))
			assert.NotContains(t, logs, "invalid token")
			assert.NotContains(t, logs, "Bearer")
		})
	}
}

func TestOIDCLogIsShort(t *testing.T) {
	t.Parallel()
	idp := oidctest.New(t)
	provider := newOIDCProvider(t, idp, nil)
	browser := newOIDCBrowser()
	callback := browser.login(t, provider, idp)
	query := callback.Query()
	query.Set("error", "invalid_request")
	query.Set("error_description", strings.Repeat("long ", 1000))
	_, err := browser.callback(provider, &url.URL{RawQuery: query.Encode()})
	require.Error(t, err)
	assert.Contains(t, browser.logs(), "invalid_request")
	assert.Less(t, len(browser.logs()), 600)
}
