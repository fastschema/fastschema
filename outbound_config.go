package fastschema

import (
	"fmt"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/outbound"
)

// prepareOutbound creates the client for requests to addresses that are not trusted.
// It runs before the plugins, so that they can not change its config.
func (a *App) prepareOutbound() error {
	if a.config.OutboundConfig == nil {
		a.config.OutboundConfig = &fs.OutboundConfig{
			AllowedNetworks: splitCSVEnv("OUTBOUND_ALLOWED_NETWORKS"),
		}
	}

	networks, err := outbound.ParseNetworks(a.config.OutboundConfig.AllowedNetworks)
	if err != nil {
		return fmt.Errorf("outbound_config.allowed_networks (OUTBOUND_ALLOWED_NETWORKS): %w", err)
	}

	a.outboundClient = outbound.New(outbound.Config{AllowedNetworks: networks})
	return nil
}

// OutboundClient returns the client for requests to addresses that are not trusted.
func (a *App) OutboundClient() *outbound.Client {
	return a.outboundClient
}
