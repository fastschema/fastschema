package fastschema

import (
	"context"
	stdsql "database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/schemastore"
	"github.com/fastschema/fastschema/pkg/utils"
	backupservice "github.com/fastschema/fastschema/services/backup"
)

// applyBackupEnv completes the config of the backups with the environment variables.
func (a *App) applyBackupEnv() error {
	if a.config.BackupConfig == nil {
		a.config.BackupConfig = &fs.BackupConfig{}
	}

	config := a.config.BackupConfig
	if strings.ToLower(utils.Env("BACKUP_ENABLED")) == "true" {
		config.Enabled = true
	}
	if config.Dir == "" {
		config.Dir = utils.Env("BACKUP_DIR")
	}
	if value := utils.Env("BACKUP_KEEP"); config.Keep == 0 && value != "" {
		keep, err := strconv.Atoi(value)
		if err != nil || keep < 1 {
			return fmt.Errorf("BACKUP_KEEP must be a number of at least 1, not %q", value)
		}
		config.Keep = keep
	}

	return config.Validate()
}

// prepareBackups also creates the directory. The disks must exist, because a backup must not
// be in one of them.
func (a *App) prepareBackups() error {
	if err := a.applyBackupEnv(); err != nil || !a.config.BackupConfig.Enabled {
		return err
	}

	config := a.config.BackupConfig
	if config.Dir == "" {
		config.Dir = filepath.Join(a.dataDir, "backups")
	} else if !filepath.IsAbs(config.Dir) {
		config.Dir = filepath.Join(a.dir, config.Dir)
	}
	if err := os.MkdirAll(config.Dir, 0700); err != nil {
		return fmt.Errorf("the directory for backups (BACKUP_DIR): %w", err)
	}
	for _, disk := range a.config.StorageConfig.Disks {
		if disk.Driver != "local" {
			continue
		}
		overlaps, err := dirsOverlap(config.Dir, disk.Root)
		if err != nil {
			return fmt.Errorf("the directory for backups (BACKUP_DIR): %w", err)
		}
		if overlaps {
			return fmt.Errorf("the directory for backups %s (BACKUP_DIR) and the root %s of the disk '%s' overlap, so the "+
				"backups could be downloaded like uploaded files. Use another directory", config.Dir, disk.Root, disk.Name)
		}
	}
	if stat, err := os.Stat(config.Dir); err != nil {
		return err
	} else if runtime.GOOS != "windows" && stat.Mode().Perm()&0077 != 0 {
		a.startupMessages = append(a.startupMessages, fmt.Sprintf(
			"Other users of this system can open the directory for backups %s. Run: chmod 700 %s", config.Dir, config.Dir))
	}

	return nil
}

func (a *App) configureBackups() {
	config := a.config.BackupConfig
	if !config.IsEnabled() {
		return
	}

	options := backupservice.Options{
		Dir: config.Dir, Keep: config.Keep, AppVersion: Version, Schemas: a.currentSchemas,
	}
	if a.config.AuditConfig.IsEnabled() {
		options.Record = func(ctx context.Context, action, id string) {
			a.services.Activity().Record(ctx, action, fs.BackupSchema, id)
		}
	}
	a.services.Backup().Configure(options)
}

// BackupRunning reports whether an instance of the app makes a backup now, so that no schema
// can be changed.
func (a *App) BackupRunning(ctx context.Context) bool {
	return a.services != nil && a.services.Backup().Running(ctx)
}

// currentSchemas returns the schema files that the app uses and the client for them, for a
// backup.
func (a *App) currentSchemas() (map[string]json.RawMessage, db.Client, func(ctx context.Context, tx *stdsql.Tx) error, error) {
	a.mu.Lock() // no reload
	defer a.mu.Unlock()

	var set schemastore.Set
	var version int64
	var err error
	if store, ok := a.schemaStore.(*schemastore.Database); ok {
		set, version = store.Current()
	} else if set, err = schemastore.ReadDir(a.schemasDir); err != nil {
		return nil, nil, nil, err
	}

	builder, err := set.Builder(a.SystemSchemas()...)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("the current schemas cannot be read: %w", err)
	}
	if same, err := sameSchemas(builder, a.SchemaBuilder()); err != nil {
		return nil, nil, nil, err
	} else if !same {
		return nil, nil, nil, errors.New("the schema files were changed after the start of the app. Restart it first")
	}
	files, err := set.JSON()
	if err != nil || version == 0 {
		return files, a.DB(), nil, err
	}

	return files, a.DB(), schemastore.VersionCheck(a.DB().Dialect(), version), nil
}
