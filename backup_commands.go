package fastschema

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/backup"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/schemastore"
	"github.com/fastschema/fastschema/plugins"
	backupservice "github.com/fastschema/fastschema/services/backup"
)

// BackupSummary describes a backup that was made or verified.
type BackupSummary struct {
	Info     *backup.Info
	Manifest *backup.Manifest
	Size     int64 // of a new file, in bytes
}

// Rows returns the number of rows of all tables.
func (s *BackupSummary) Rows() (rows int64) {
	for _, table := range s.Manifest.Tables {
		rows += table.Rows
	}

	return rows
}

// CreateBackup writes a backup of the database to a new file. It does not start the app, and
// a server of the app can run. The database must have the current schemas.
func CreateBackup(ctx context.Context, config *fs.Config, file, passphrase string) (_ *BackupSummary, err error) {
	if err := backup.CheckPassphrase(passphrase); err != nil {
		return nil, err
	}
	a, err := readForBackup(config)
	if err != nil {
		return nil, err
	}
	if err := a.checkDatabaseFile(); err != nil {
		return nil, err
	}

	set, version, err := a.storedSchemas(ctx)
	if err != nil {
		return nil, err
	}
	builder, err := set.Builder(a.SystemSchemas()...)
	if err != nil {
		return nil, err
	}
	options := backup.Options{Passphrase: passphrase, AppVersion: Version}
	if options.Schemas, err = set.JSON(); err != nil {
		return nil, err
	}

	client, err := entdbadapter.Connect(a.config.DBConfig, builder)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, client.Close()) }()
	if version > 0 {
		options.Check = schemastore.VersionCheck(client.Dialect(), version)
	}

	summary := &BackupSummary{}
	err = backupservice.RunCommand(ctx, client, func(ctx context.Context, report func(backup.Progress)) (err error) {
		options.Progress = report
		summary.Info, summary.Manifest, summary.Size, err = backup.CreateFile(ctx, file, client, options)
		return err
	})
	if err != nil {
		return nil, err
	}

	return summary, nil
}

// VerifyBackup reads a whole backup and checks that it is complete and unchanged. It needs
// no app and no database.
func VerifyBackup(file, passphrase string) (_ *BackupSummary, err error) {
	content, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer content.Close()

	summary := &BackupSummary{}
	if summary.Info, summary.Manifest, err = backup.Verify(content, passphrase); err != nil {
		return nil, err
	}

	return summary, checkBackupVersion(summary.Info)
}

// readForBackup reads the configuration, with the schemas of the plugins.
func readForBackup(config *fs.Config) (*App, error) {
	a, err := readForSchemas(config)
	if err != nil {
		return nil, err
	}
	if err := a.applyBackupEnv(); err != nil {
		return nil, err
	}
	if a.config.Hooks == nil {
		a.config.Hooks = &fs.Hooks{}
	}
	if a.config.Hooks.DBHooks == nil {
		a.config.Hooks.DBHooks = &db.Hooks{}
	}
	manager, err := plugins.NewManager(a, a.pluginsDir, nil)
	if err != nil {
		return nil, err
	}

	return a, manager.Config()
}

// checkDatabaseFile returns an error if the database is a file that does not exist.
func (a *App) checkDatabaseFile() error {
	config := a.config.DBConfig
	if config.Driver != "sqlite" || strings.Contains(config.Name, ":memory:") {
		return nil
	}
	if _, err := os.Stat(config.Name); errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("the database %s does not exist", config.Name)
	}

	return nil
}

// storedSchemas returns the current schemas without starting the app. The version is 0 if
// they are in files.
func (a *App) storedSchemas(ctx context.Context) (schemastore.Set, int64, error) {
	if !a.config.SchemaConfig.InDatabase() {
		set, err := schemastore.ReadDir(a.schemasDir)
		return set, 0, err
	}
	client, err := connectForSchemas(a.config.DBConfig)
	if err != nil {
		return nil, 0, err
	}
	defer closeClient(client)

	return schemastore.ReadVersion(ctx, client, 0)
}

func readBackupInfo(file, passphrase string) (*backup.Info, error) {
	content, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer content.Close()
	info, err := backup.ReadInfo(content, passphrase)
	if err != nil {
		return nil, err
	}

	return info, checkBackupVersion(info)
}

// checkBackupVersion refuses the backup of a newer app, which can have tables and columns
// that this one does not know. A development version has no number.
func checkBackupVersion(info *backup.Info) error {
	from, to := versionNumbers(info.AppVersion), versionNumbers(Version)
	if to == [3]int{} || slices.Compare(from[:], to[:]) <= 0 {
		return nil
	}

	return fmt.Errorf("the backup is from FastSchema %s, but this is %s. Use the same or a newer version", info.AppVersion, Version)
}

// versionNumbers returns the numbers of a version such as v1.2.3-beta.
func versionNumbers(version string) (numbers [3]int) {
	version, _, _ = strings.Cut(strings.TrimPrefix(version, "v"), "-")
	for i, part := range strings.SplitN(version, ".", 3) {
		numbers[i], _ = strconv.Atoi(part)
	}

	return numbers
}
