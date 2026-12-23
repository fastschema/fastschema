package toolservice

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	atlasMigrate "ariga.io/atlas/sql/migrate"
	"ariga.io/atlas/sql/mysql"
	"ariga.io/atlas/sql/postgres"
	"ariga.io/atlas/sql/sqlite"
	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/utils"
)

func MigrationNew(c context.Context, client db.Client, name string) (*fs.MigrationFile, error) {
	version := entdbadapter.NextMigrationVersion(client.Config().MigrationDir)
	mf := &fs.MigrationFile{
		Version: version,
		Name:    SanitizeMigrationName(name),
		UpSQL:   "-- Write your UP migration SQL here\n",
		DownSQL: "-- Write your DOWN migration SQL here\n",
	}

	if err := WriteMigrationFiles(client.Config().MigrationDir, mf); err != nil {
		return nil, err
	}

	fmt.Printf("Created migration files:\n")
	fmt.Printf("  UP:   %s\n", mf.UpFile)
	fmt.Printf("  DOWN: %s\n", mf.DownFile)
	return mf, nil
}

func MigrationGenerate(c context.Context, client db.Client, name string) error {
	before, err := LoadMigrationFiles(client.Config().MigrationDir)
	if err != nil {
		return fmt.Errorf("failed to load migration files: %w", err)
	}

	if err := client.GenerateMigrationFiles(c, name); err != nil {
		return err
	}

	// Find the generated one: The latest migration file
	files, err := LoadMigrationFiles(client.Config().MigrationDir)
	if err != nil {
		return fmt.Errorf("failed to reload migration files: %w", err)
	}

	if len(files) == len(before) {
		fmt.Println("The database already matches the schemas, no migration was generated")
		return nil
	}

	mf := files[len(files)-1]
	fmt.Printf("Generated migration files:\n")
	fmt.Printf("  UP:   %s\n", mf.UpFile)
	fmt.Printf("  DOWN: %s\n", mf.DownFile)
	return nil
}

// MigrationUp applies the pending migrations, or the first count of them.
//
// If fake is true, they are only recorded as applied. This is for a database that
// already has their changes. The files of automatic migrations are always only
// recorded if the app migrates automatically: it did so when it was started.
func MigrationUp(c context.Context, client db.Client, count int, fake ...bool) ([]*fs.MigrationFile, error) {
	_, pending, err := MigrationStatus(c, client)
	if err != nil {
		return nil, err
	}

	if len(pending) == 0 {
		return []*fs.MigrationFile{}, nil
	}

	if count > 0 && count < len(pending) {
		pending = pending[:count]
	}

	// Read all migration SQL files before starting transaction
	statements := make([][]string, len(pending))
	for i, mf := range pending {
		if err := ReadMigrationSQL(mf); err != nil {
			return nil, fmt.Errorf("failed to read migration %s: %w", mf.Version, err)
		}

		if len(fake) > 0 && fake[0] || isAutoMigration(client, mf) {
			continue
		}

		if statements[i], err = splitStatements(client.Dialect(), mf.UpSQL); err != nil {
			return nil, fmt.Errorf("failed to read migration %s: %w", mf.Version, err)
		}
	}

	// Execute all migrations within a single transaction
	err = withMigrationTx(c, client, statements, func(tx db.Client) error {
		for i, mf := range pending {
			if err := checkCopies(c, tx, mf, statements[i]); err != nil {
				return fmt.Errorf("failed to apply migration %s: %w", mf.Version, err)
			}

			if err := executeMigration(c, statements[i], tx); err != nil {
				return fmt.Errorf("failed to apply migration %s: %w", mf.Version, err)
			}

			if err := RecordAppliedMigration(c, tx, mf); err != nil {
				return fmt.Errorf("failed to record migration %s: %w", mf.Version, err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	now := time.Now()
	fmt.Printf("Applied %d migration(s):\n", len(pending))
	for i, mf := range pending {
		mf.AppliedAt = &now
		note := utils.If(statements[i] == nil, " (only recorded)", "")
		fmt.Printf("  - %s_%s%s\n", mf.Version, mf.Name, note)
	}

	return pending, nil
}

// isAutoMigration reports if the app applied the changes of the file itself.
func isAutoMigration(client db.Client, mf *fs.MigrationFile) bool {
	return client.Config().MigrationMode != "manual" && mf.Name == entdbadapter.AutoMigrationName
}

func withMigrationTx(
	c context.Context,
	client db.Client,
	migrations [][]string,
	fn func(tx db.Client) error,
) error {
	adapter, ok := client.(*entdbadapter.Adapter)
	if !ok {
		return db.WithTx(client, c, fn)
	}

	disableForeignKeys := false
	for _, statements := range migrations {
		disableForeignKeys = disableForeignKeys || slices.ContainsFunc(statements, foreignKeysOff.MatchString)
	}

	return adapter.WithMigrationTx(c, disableForeignKeys, fn)
}

var foreignKeysOff = regexp.MustCompile(`(?i)^PRAGMA\s+foreign_keys\s*=\s*(off|0|false|no)\b`)

func MigrationDown(c context.Context, client db.Client, count int) ([]*fs.MigrationFile, error) {
	appliedMigs, _, err := MigrationStatus(c, client)
	if err != nil {
		return nil, err
	}

	if len(appliedMigs) == 0 {
		return []*fs.MigrationFile{}, nil
	}

	if count <= 0 {
		count = 1
	}

	if count > len(appliedMigs) {
		count = len(appliedMigs)
	}

	// Get the migrations to roll back (from newest to oldest)
	toRollback := make([]*fs.MigrationFile, 0, count)
	for i := len(appliedMigs) - 1; i >= len(appliedMigs)-count; i-- {
		toRollback = append(toRollback, appliedMigs[i])
	}

	// Read all migration SQL files and validate before starting transaction
	statements := make([][]string, len(toRollback))
	for i, mf := range toRollback {
		if isAutoMigration(client, mf) {
			return nil, fmt.Errorf(
				"migration %s was applied by the app, which would do it again: change the schemas or use the manual migration mode",
				mf.Version,
			)
		}

		if err := ReadMigrationSQL(mf); err != nil {
			return nil, fmt.Errorf("failed to read migration %s: %w", mf.Version, err)
		}

		if strings.TrimSpace(mf.DownSQL) == "" {
			return nil, fmt.Errorf("migration %s has no down script", mf.Version)
		}

		if statements[i], err = splitStatements(client.Dialect(), mf.DownSQL); err != nil {
			return nil, fmt.Errorf("failed to read migration %s: %w", mf.Version, err)
		}
	}

	rolledBack := make([]*fs.MigrationFile, 0, count)

	// Execute all rollbacks within a single transaction
	err = withMigrationTx(c, client, statements, func(tx db.Client) error {
		for i, mf := range toRollback {
			if err := executeMigration(c, statements[i], tx); err != nil {
				return fmt.Errorf("failed to rollback migration %s: %w", mf.Version, err)
			}

			if err := RemoveAppliedMigration(c, tx, mf.Version); err != nil {
				return fmt.Errorf("failed to remove migration record %s: %w", mf.Version, err)
			}

			mf.AppliedAt = nil
			rolledBack = append(rolledBack, mf)
		}
		return nil
	})

	if err != nil {
		return nil, err
	}

	if len(rolledBack) == 0 {
		fmt.Println("No migrations to roll back")
		return nil, nil
	}

	fmt.Printf("Rolled back %d migration(s):\n", len(rolledBack))
	for _, mf := range rolledBack {
		fmt.Printf("  - %s_%s\n", mf.Version, mf.Name)
	}
	return rolledBack, nil
}

func MigrationStatus(c context.Context, client db.Client) (applied, pending []*fs.MigrationFile, err error) {
	allFiles, err := LoadMigrationFiles(client.Config().MigrationDir)
	if err != nil {
		return nil, nil, err
	}

	appliedMap, err := GetAppliedMigrations(c, client)
	if err != nil {
		return nil, nil, err
	}

	applied = make([]*fs.MigrationFile, 0)
	pending = make([]*fs.MigrationFile, 0)

	for _, mf := range allFiles {
		if dbMig, ok := appliedMap[mf.Version]; ok {
			mf.AppliedAt = &dbMig.AppliedAt
			applied = append(applied, mf)
		} else {
			pending = append(pending, mf)
		}
	}

	fmt.Printf("Migration Status:\n\n")

	if len(applied) > 0 {
		fmt.Printf("Applied (%d):\n", len(applied))
		for _, mf := range applied {
			fmt.Printf("  - %s_%s (applied: %s)\n",
				mf.Version, mf.Name,
				mf.AppliedAt.Format("2006-01-02 15:04:05"))
		}
	} else {
		fmt.Println("Applied (0): none")
	}

	fmt.Println()

	if len(pending) > 0 {
		fmt.Printf("Pending (%d):\n", len(pending))
		for _, mf := range pending {
			fmt.Printf("  ○ %s_%s\n", mf.Version, mf.Name)
		}
	} else {
		fmt.Println("Pending (0): none")
	}

	return applied, pending, nil
}

// GenerateVersion creates a timestamp-based version string. It is in UTC and
// differs from the versions of the files that the process has generated.
func GenerateVersion() string {
	return entdbadapter.NextMigrationVersion("")
}

// ParseMigrationFilename extracts version and name from filename
// Expected format: {version}_{name}.up.sql or {version}_{name}.down.sql
func ParseMigrationFilename(filename string) (version, name, direction string, err error) {
	base := filepath.Base(filename)

	re := regexp.MustCompile(`^(\d+)_(.+)\.(up|down)\.sql$`)
	matches := re.FindStringSubmatch(base)
	if len(matches) != 4 {
		return "", "", "", fmt.Errorf("invalid migration filename: %s", base)
	}

	return matches[1], matches[2], matches[3], nil
}

// LoadMigrationFiles loads all migration files from directory
func LoadMigrationFiles(dir string) ([]*fs.MigrationFile, error) {
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return []*fs.MigrationFile{}, nil
	}

	files, err := filepath.Glob(filepath.Join(dir, "*.up.sql"))
	if err != nil {
		return nil, fmt.Errorf("failed to read migration directory: %w", err)
	}

	migrations := make(map[string]*fs.MigrationFile)
	for _, upFile := range files {
		version, name, _, err := ParseMigrationFilename(upFile)
		if err != nil {
			fmt.Printf("Skipping invalid migration file: %s\n", upFile)
			continue
		}

		if other, ok := migrations[version]; ok {
			return nil, fmt.Errorf("the migrations %s and %s have the same version %s", other.Name, name, version)
		}

		downFile := strings.TrimSuffix(upFile, ".up.sql") + ".down.sql"
		migrations[version] = &fs.MigrationFile{
			Version:  version,
			Name:     name,
			UpFile:   upFile,
			DownFile: downFile,
		}
	}

	// Sort by version
	result := make([]*fs.MigrationFile, 0, len(migrations))
	for _, m := range migrations {
		result = append(result, m)
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].Version < result[j].Version
	})

	return result, nil
}

// WriteMigrationFiles writes up/down SQL files to the migration directory
func WriteMigrationFiles(dir string, mf *fs.MigrationFile) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("failed to create migration directory: %w", err)
	}

	baseName := fmt.Sprintf("%s_%s", mf.Version, mf.Name)
	upPath := filepath.Join(dir, baseName+".up.sql")
	downPath := filepath.Join(dir, baseName+".down.sql")

	if err := os.WriteFile(upPath, []byte(mf.UpSQL), 0600); err != nil {
		return fmt.Errorf("failed to write up migration: %w", err)
	}

	if err := os.WriteFile(downPath, []byte(mf.DownSQL), 0600); err != nil {
		return fmt.Errorf("failed to write down migration: %w", err)
	}

	mf.UpFile = upPath
	mf.DownFile = downPath

	return nil
}

// ReadMigrationSQL reads the SQL content from migration files
func ReadMigrationSQL(mf *fs.MigrationFile) error {
	if mf.UpFile != "" {
		content, err := os.ReadFile(mf.UpFile)
		if err != nil {
			return fmt.Errorf("failed to read up migration: %w", err)
		}
		mf.UpSQL = string(content)
	}

	if mf.DownFile != "" {
		if _, err := os.Stat(mf.DownFile); err == nil {
			content, err := os.ReadFile(mf.DownFile)
			if err != nil {
				return fmt.Errorf("failed to read down migration: %w", err)
			}
			mf.DownSQL = string(content)
		}
	}

	return nil
}

// GetAppliedMigrations retrieves applied migrations from the database
func GetAppliedMigrations(ctx context.Context, client db.Client) (map[string]*fs.Migration, error) {
	model, err := client.Model("migration")
	if err != nil {
		return nil, fmt.Errorf("migration model not found: %w", err)
	}

	result := make(map[string]*fs.Migration)
	if adapter, ok := client.(*entdbadapter.Adapter); ok {
		// The first migration of an empty database creates the table.
		exists, err := adapter.HasTable(ctx, model.Schema().Namespace)
		if err != nil || !exists {
			return result, err
		}
	}

	entities, err := model.Query().Get(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query migrations: %w", err)
	}

	for _, e := range entities {
		version, _ := e.Get("version").(string)
		name, _ := e.Get("name").(string)
		appliedAt, _ := e.Get("applied_at").(time.Time)

		id, _ := e.ID().(uint64)
		result[version] = &fs.Migration{
			ID:        id,
			Version:   version,
			Name:      name,
			AppliedAt: appliedAt,
		}
	}

	return result, nil
}

// RecordAppliedMigration marks a migration as applied in the database
func RecordAppliedMigration(ctx context.Context, client db.Client, mf *fs.MigrationFile) error {
	model, err := client.Model("migration")
	if err != nil {
		return fmt.Errorf("migration model not found: %w", err)
	}

	_, err = model.CreateFromJSON(ctx, fmt.Sprintf(
		`{"version": "%s", "name": "%s", "applied_at": "%s"}`,
		mf.Version, mf.Name, time.Now().UTC().Format("2006-01-02 15:04:05"),
	))
	if err != nil {
		return fmt.Errorf("failed to record migration: %w", err)
	}

	return nil
}

// RemoveAppliedMigration removes a migration record from the database
func RemoveAppliedMigration(ctx context.Context, client db.Client, version string) error {
	model, err := client.Model("migration")
	if err != nil {
		return fmt.Errorf("migration model not found: %w", err)
	}

	_, err = model.Mutation().Where(db.EQ("version", version)).Delete(ctx)
	if err != nil {
		return fmt.Errorf("failed to remove migration record: %w", err)
	}

	return nil
}

// executeMigration runs the statements of the migration
func executeMigration(ctx context.Context, statements []string, client db.Client) error {
	for _, stmt := range statements {
		if _, err := client.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("failed to execute SQL: %w\nStatement: %s", err, stmt)
		}
	}

	return nil
}

var copyRows = regexp.MustCompile("^INSERT INTO `new_([^`]+)` \\(([^)]*)\\) SELECT ")

// checkCopies finds automatic migrations that a SQLite database already has. The
// statements for other databases fail then, but SQLite would copy the table again
// without its latest columns.
func checkCopies(ctx context.Context, tx db.Client, mf *fs.MigrationFile, statements []string) error {
	if tx.Dialect() != dialect.SQLite || mf.Name != entdbadapter.AutoMigrationName {
		return nil
	}

	for _, stmt := range statements {
		matches := copyRows.FindStringSubmatch(stmt)
		if matches == nil {
			continue
		}

		columns, err := tx.Query(ctx, "SELECT name FROM pragma_table_info(?)", matches[1])
		if err != nil {
			return err
		}
		for _, column := range columns {
			if name := column.GetString("name"); !strings.Contains(matches[2], "`"+name+"`") {
				return fmt.Errorf(
					"the values of the column %s.%s would be lost, use --fake if the database already has the changes",
					matches[1], name,
				)
			}
		}
	}

	return nil
}

// splitStatements returns the statements without the comments before them. It
// knows the strings, comments and blocks of the dialect.
func splitStatements(dialectName, content string) ([]string, error) {
	scan := atlasMigrate.Stmts
	switch dialectName {
	case dialect.MySQL:
		scan = (&mysql.Driver{}).ScanStmts
	case dialect.Postgres:
		scan = (&postgres.Driver{}).ScanStmts
	case dialect.SQLite:
		scan = (&sqlite.Driver{}).ScanStmts
	}

	scanned, err := scan(content)
	if err != nil {
		return nil, err
	}

	statements := make([]string, 0, len(scanned))
	for _, stmt := range scanned {
		if text := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(stmt.Text), ";")); text != "" {
			statements = append(statements, text)
		}
	}

	return statements, nil
}

// SplitSQLStatements splits SQL content by semicolons. Content that cannot be
// split is returned as one statement.
func SplitSQLStatements(content string) []string {
	statements, err := splitStatements("", content)
	if err != nil {
		return []string{content}
	}

	return statements
}

// SanitizeMigrationName converts a name to a valid migration filename component
func SanitizeMigrationName(name string) string {
	// Replace spaces and special characters with underscores
	name = strings.ToLower(name)
	name = strings.ReplaceAll(name, " ", "_")
	name = strings.ReplaceAll(name, "-", "_")

	// Remove any non-alphanumeric characters except underscores
	var result strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			result.WriteRune(r)
		}
	}

	// Trim leading/trailing underscores
	return strings.Trim(result.String(), "_")
}
