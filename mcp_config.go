package fastschema

import (
	"strings"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/pkg/utils"
	mcpservice "github.com/fastschema/fastschema/services/mcp"
)

// prepareMCP completes the config of the server for AI clients with the environment
// variables.
func (a *App) prepareMCP() {
	if a.config.MCPConfig == nil {
		a.config.MCPConfig = &fs.MCPConfig{}
	}

	config := a.config.MCPConfig
	if strings.ToLower(utils.Env("MCP_ENABLED")) == "true" {
		config.Enabled = true
	}
	if config.Enabled && a.config.AuthConfig.APIKey.IsDisabled() {
		a.startupMessages = append(
			a.startupMessages,
			"MCP is on, but no client can use it because API keys are turned off with AUTH_API_KEY_DISABLED",
		)
	}
}

func (a *App) configureMCP() {
	a.services.MCP().Configure(mcpservice.Options{
		Name:          a.config.AppName,
		APIPath:       "/" + strings.Trim(a.config.APIBaseName, "/"),
		OriginAllowed: a.isMCPOrigin,
	})
}

// isMCPOrigin reports whether a page may use MCP. The host of the request does not count:
// after a DNS rebinding, it is the host of the attacker, like the origin.
func (a *App) isMCPOrigin(header string) bool {
	if a.cors.Names(header) {
		return true
	}

	for _, url := range []string{a.config.BaseURL, a.config.DashURL} {
		if restfulresolver.HasOrigin(url, header) {
			return true
		}
	}

	return false
}
