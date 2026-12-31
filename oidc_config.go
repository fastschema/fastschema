package fastschema

import (
	"fmt"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/auth"
	"github.com/fastschema/fastschema/pkg/utils"
)

// createAuthProvider creates an enabled provider from its entry in the config. The names
// of the providers with OpenID Connect are only known to this app, so they are not
// registered for the whole process like the others.
func (a *App) createAuthProvider(name string) (fs.AuthProvider, error) {
	config := a.authProviderConfig(name)
	redirectURL := fmt.Sprintf("%s/%s/auth/%s/callback", a.config.BaseURL, a.config.APIBaseName, name)
	if auth.IsOIDCConfig(config) {
		return auth.NewOIDCAuthProvider(name, config, redirectURL, a.Key)
	}

	if !utils.Contains(fs.AuthProviders(), name) {
		return nil, fmt.Errorf("auth provider %s is not found", name)
	}

	return fs.CreateAuthProvider(name, config, redirectURL)
}
