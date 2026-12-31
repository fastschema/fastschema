package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"sync"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/utils"
	"golang.org/x/oauth2"
)

// oidcLoginTTL is as long as the state of the auth service is valid.
const oidcLoginTTL = 5 * time.Minute

const oidcLoginPurpose = "oidc-login"

// oidcLogin is a login that was started. The browser keeps it in an encrypted cookie, so
// that only this browser can finish it, on any instance of the app.
type oidcLogin struct {
	Purpose   string `json:"purpose"` // other values are encrypted with the same key
	Provider  string `json:"provider"`
	State     string `json:"state"` // hash of the state
	Nonce     string `json:"nonce"`
	Verifier  string `json:"verifier"`
	ExpiresAt int64  `json:"expires_at"`
}

func (op *OIDCAuthProvider) cookieName() string {
	return "fs_oidc_" + op.name
}

func (op *OIDCAuthProvider) setCookie(c fs.Context, value string, expires time.Time) {
	callback, err := url.Parse(op.redirectURL)
	if err != nil {
		callback = &url.URL{Path: "/"}
	}
	c.Cookie(op.cookieName(), &fs.Cookie{
		Name:     op.cookieName(),
		Value:    value,
		Path:     callback.Path,
		Expires:  expires,
		Secure:   callback.Scheme == "https",
		HTTPOnly: true,
		// Strict cookies are not sent when the provider sends the browser back.
		SameSite: "Lax",
	})
}

// startLogin binds a new nonce and a PKCE verifier to the browser and the state.
func (op *OIDCAuthProvider) startLogin(c fs.Context, state string) (*oidcLogin, error) {
	expires := time.Now().Add(oidcLoginTTL)
	login := &oidcLogin{
		Purpose:   oidcLoginPurpose,
		Provider:  op.name,
		State:     hashState(state),
		Nonce:     utils.RandomString(32),
		Verifier:  oauth2.GenerateVerifier(),
		ExpiresAt: expires.Unix(),
	}
	data, err := json.Marshal(login)
	if err != nil {
		return nil, err
	}
	value, err := utils.Encrypt(string(data), op.key())
	if err != nil {
		return nil, err
	}
	op.setCookie(c, value, expires)

	return login, nil
}

// finishLogin returns the login that this browser started with the state, only once.
func (op *OIDCAuthProvider) finishLogin(c fs.Context) (*oidcLogin, error) {
	invalid := errors.Unauthorized("The login was not started in this browser or took too long. Please try again")
	value := c.Cookie(op.cookieName())
	if value == "" {
		return nil, invalid
	}
	data, err := utils.Decrypt(value, op.key())
	if err != nil {
		return nil, invalid
	}
	login := &oidcLogin{}
	if err := json.Unmarshal([]byte(data), login); err != nil {
		return nil, invalid
	}

	expires := time.Unix(login.ExpiresAt, 0)
	if login.Purpose != oidcLoginPurpose || login.Provider != op.name || time.Now().After(expires) ||
		subtle.ConstantTimeCompare([]byte(login.State), []byte(hashState(c.Arg("state")))) != 1 {
		return nil, invalid
	}
	if !op.finished.add(login.Nonce, expires) {
		return nil, invalid
	}
	op.setCookie(c, "", time.Unix(1, 0))

	return login, nil
}

func hashState(state string) string {
	sum := sha256.Sum256([]byte(state))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// finishedLogins remembers logins until they expire. A copy of the cookie would work
// again otherwise.
type finishedLogins struct {
	mu      sync.Mutex
	expires map[string]time.Time
	cleanAt time.Time
}

// add returns false if the login is already there.
func (f *finishedLogins) add(nonce string, expires time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	if now.After(f.cleanAt) {
		for nonce, expires := range f.expires {
			if now.After(expires) {
				delete(f.expires, nonce)
			}
		}
		f.cleanAt = now.Add(time.Minute)
	}
	if _, ok := f.expires[nonce]; ok {
		return false
	}
	if f.expires == nil {
		f.expires = map[string]time.Time{}
	}
	f.expires[nonce] = expires

	return true
}
