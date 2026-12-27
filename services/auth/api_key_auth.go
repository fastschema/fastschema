package authservice

import (
	"crypto/subtle"
	"strings"
	"sync"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/apikey"
	"github.com/fastschema/fastschema/pkg/auditlog"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/relationaccess"
	"github.com/google/uuid"
)

const localAPIKey = "api_key"

// All refused keys get the same answer, which must not tell if a key ever existed.
func invalidAPIKey() error {
	return errors.Unauthorized("The API key is not valid")
}

// apiKeyToken returns the API key that the client sends in one of the headers for
// tokens. Keys in cookies and URLs are ignored: browsers send cookies with requests of
// other sites, and URLs are written to logs.
func apiKeyToken(c fs.Context) string {
	if token := strings.TrimSpace(c.Header("X-Auth-Token")); apikey.Is(token) {
		return token
	}

	authorization := strings.TrimSpace(c.Header("Authorization"))
	if scheme, token, ok := strings.Cut(authorization, " "); ok && strings.EqualFold(scheme, "Bearer") {
		authorization = strings.TrimSpace(token)
	} else if apikey.Is(authorization) {
		// Without the scheme it is a mistake. The request must not continue as a guest.
		return apikey.Prefix
	}
	if apikey.Is(authorization) {
		return authorization
	}

	for protocol := range strings.SplitSeq(c.Header("Sec-WebSocket-Protocol"), ",") {
		if protocol = strings.TrimSpace(protocol); apikey.Is(protocol) {
			return protocol
		}
	}

	return ""
}

// useAPIKey authenticates a request with a key. Nothing else counts then, such as a
// cookie, and a request with a refused key ends here.
func (as *AuthService) useAPIKey(c fs.Context, token string) error {
	key, ok := apikey.Parse(token)
	if !ok {
		as.logRefusedAPIKey(c, "malformed")
		return invalidAPIKey()
	}

	user, state, err := as.checkAPIKey(c, key)
	if err != nil {
		return err
	}

	// The address belongs to the request, which ends before the use is stored.
	as.apiKeyUses.record(state, strings.Clone(c.IP()), c.Logger())
	c.Local("user", user)
	c.Local(localAPIKey, key)
	auditlog.WithActor(c, auditlog.ActorFromRequest(c))

	return c.Next()
}

// checkAPIKey returns the user of a key with its current roles.
func (as *AuthService) checkAPIKey(c fs.Context, key apikey.Key) (*fs.User, apiKeyState, error) {
	if as.apiKeyConfig().IsDisabled() {
		return nil, apiKeyState{}, invalidAPIKey()
	}

	state, ok, err := as.apiKeys.find(c, key.ID, as.tokenCheckTTL())
	if err != nil {
		if allowed, _ := as.apiKeyLog.allow(); allowed {
			c.Logger().Errorf("failed to check API key: %v", err)
		}
		return nil, apiKeyState{}, errors.InternalServerError("failed to check API key")
	}

	reason := ""
	switch {
	case !ok:
		reason = "unknown, expired or revoked"
	case subtle.ConstantTimeCompare([]byte(state.hash), []byte(key.Hash)) != 1:
		reason = "wrong secret"
	case !time.Now().Before(state.expiresAt):
		reason = "expired"
	}
	if reason != "" {
		as.logRefusedAPIKey(c, reason, key.ID)
		return nil, apiKeyState{}, invalidAPIKey()
	}

	return fs.NewAPIKeyUser(state.id, key.ID, state.creatorID, as.GetRolesFromIDs(state.roleIDs)), state, nil
}

// keepAPIKeyAuthorized is keepAuthorized for a websocket that was opened with a key.
func (as *AuthService) keepAPIKeyAuthorized(c fs.Context, key apikey.Key) {
	relationaccess.SetReauthorize(c, func() error {
		user, _, err := as.checkAPIKey(c, key)
		if err != nil {
			return err
		}
		c.Local("user", user)

		return as.authorize(c)
	})
}

// isAuthRoute reports whether a resource belongs to the routes of CreateResource. They
// are for the accounts of people.
func (as *AuthService) isAuthRoute(resourceID string) bool {
	for _, group := range as.authGroups {
		if strings.HasPrefix(resourceID, group+".") {
			return true
		}
	}

	return false
}

func (as *AuthService) apiKeyConfig() *fs.APIKeyConfig {
	if config := as.AppConfig(); config != nil && config.AuthConfig != nil {
		return config.AuthConfig.APIKey
	}

	return nil
}

// forgetAPIKeys makes changes of the stored keys effective at once on this instance.
func (as *AuthService) forgetAPIKeys(ids ...uuid.UUID) {
	as.apiKeys.forget(ids...)
	as.apiKeyUses.forget(ids...)
}

func (as *AuthService) logRefusedAPIKey(c fs.Context, reason string, keyID ...string) {
	allowed, skipped := as.apiKeyLog.allow()
	if !allowed {
		return
	}

	details := map[string]any{"reason": reason, "ip": strings.Clone(c.IP())}
	if len(keyID) > 0 {
		details["key_id"] = keyID[0]
	}
	if skipped > 0 {
		details["not_logged"] = skipped
	}
	c.Logger().Warn("refused an API key", details)
}

const refusedAPIKeysPerMinute = 10

// logLimit keeps requests of strangers from filling the log.
type logLimit struct {
	mu      sync.Mutex
	since   time.Time
	written int
	skipped int
}

// allow also returns how many messages were left out before.
func (l *logLimit) allow() (allowed bool, skipped int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now := time.Now(); now.Sub(l.since) >= time.Minute {
		l.since, l.written = now, 0
	}
	if l.written >= refusedAPIKeysPerMinute {
		l.skipped++
		return false, 0
	}

	l.written++
	skipped, l.skipped = l.skipped, 0

	return true, skipped
}
