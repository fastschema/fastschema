package fastschema

import (
	"fmt"
	"strconv"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
)

// prepareSchemas completes the config of the schemas with the environment variables. It
// runs before the plugins, because the commands for the schemas do not run them.
func (a *App) prepareSchemas() error {
	if a.config.SchemaConfig == nil {
		a.config.SchemaConfig = &fs.SchemaConfig{}
	}

	config := a.config.SchemaConfig
	if config.Store == "" {
		config.Store = utils.Env("SCHEMA_STORE", fs.SchemaStoreFiles)
	}
	if value := utils.Env("SCHEMA_KEEP_VERSIONS"); config.KeepVersions == 0 && value != "" {
		versions, err := strconv.Atoi(value)
		if err != nil || versions < 1 {
			return fmt.Errorf("SCHEMA_KEEP_VERSIONS must be a number of at least 1, not %q", value)
		}
		config.KeepVersions = versions
	}

	return config.Validate()
}
