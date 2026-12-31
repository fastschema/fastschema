package backup

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	dialectsql "entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
)

// CheckEmpty returns an error if the database has a table. That of a restore does not count
// if it is marked by the caller.
func CheckEmpty(ctx context.Context, client db.Client, marked bool) error {
	tables, err := databaseTables(ctx, client.DB(), client.Dialect())
	if err != nil {
		return err
	}
	if marked {
		delete(tables, entdbadapter.RestoreTable)
	} else if tables[entdbadapter.RestoreTable] != nil {
		return entdbadapter.ErrIncompleteRestore
	}
	if len(tables) > 0 {
		names := []string{}
		for _, name := range slices.Sorted(maps.Keys(tables)) {
			names = append(names, tables[name].name)
		}
		if len(names) > 5 {
			names = append(names[:5], "...")
		}
		return fmt.Errorf("the database is not empty, it has the tables %s. A backup can only be restored into a new database",
			strings.Join(names, ", "))
	}

	return nil
}

// Files returns the number of the records of uploaded files for each disk. The content of
// these files is not in a backup.
func Files(ctx context.Context, client db.Client) (map[string]int64, error) {
	files, err := client.SchemaBuilder().Schema("file")
	if err != nil {
		return nil, err
	}
	query, _ := dialectsql.Dialect(client.Dialect()).Select("disk", dialectsql.Count("*")).
		From(dialectsql.Table(files.Namespace)).GroupBy("disk").Query()
	rows, err := client.DB().QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	disks := map[string]int64{}
	for rows.Next() {
		var disk string
		var count int64
		if err := rows.Scan(&disk, &count); err != nil {
			return nil, err
		}
		disks[disk] = count
	}

	return disks, rows.Err()
}

// TurnWebhooksOff prevents that a copy of an app sends messages to the receivers of the
// original. It returns how many webhooks were on.
func TurnWebhooksOff(ctx context.Context, client db.Client) (int64, error) {
	query, args := dialectsql.Dialect(client.Dialect()).Update(fs.WebhookTable).
		Set("active", false).Set("disabled_reason", "Turned off by the restore of a backup").
		Where(dialectsql.EQ("active", true)).Query()
	result, err := client.DB().ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}

	return result.RowsAffected()
}
