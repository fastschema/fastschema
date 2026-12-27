package fastschema

import (
	"fmt"
	"strconv"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
)

// applyLinkLifetime completes the storage config with the lifetime of the links to private
// files from the environment.
func (a *App) applyLinkLifetime() error {
	config := a.config.StorageConfig
	if value := utils.Env("STORAGE_LINK_LIFETIME"); value != "" && config.LinkLifetime == 0 {
		seconds, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("STORAGE_LINK_LIFETIME must be a number of seconds: %q", value)
		}
		config.LinkLifetime = seconds
	}

	if config.LinkLifetime < 0 || config.LinkLifetime > fs.MaxLinkLifetime {
		return fmt.Errorf(
			"link_lifetime of the storage (STORAGE_LINK_LIFETIME) must be between 1 and %d seconds, or 0 for the default",
			fs.MaxLinkLifetime,
		)
	}

	return nil
}

// FileURL returns the address of a file. For a file of a private disk, it is a link that
// works for StorageConfig.LinkLifetime, and that everyone who has it can open. The file
// needs its ID, disk and path. With download, a browser saves a private file.
func (a *App) FileURL(file *fs.File, download bool) (string, error) {
	return a.services.File().URL(file, download)
}
