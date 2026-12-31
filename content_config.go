package fastschema

import (
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
)

// prepareContent completes the limits for the versions of records with the environment
// variables.
func (a *App) prepareContent() error {
	if a.config.ContentConfig == nil {
		a.config.ContentConfig = &fs.ContentConfig{}
	}

	config := a.config.ContentConfig
	if config.VersionsKeep == 0 {
		config.VersionsKeep = utils.EnvInt("CONTENT_VERSIONS_KEEP")
	}
	if config.VersionsMaxAge == 0 {
		config.VersionsMaxAge = utils.EnvInt("CONTENT_VERSIONS_MAX_AGE")
	}
	if config.VersionMaxSize == 0 {
		config.VersionMaxSize = utils.EnvInt("CONTENT_VERSION_MAX_SIZE")
	}

	return config.Validate()
}
