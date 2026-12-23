package entdbadapter

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"

	atlasMigrate "ariga.io/atlas/sql/migrate"
	"entgo.io/ent/dialect"
)

// sqliteTriggers are the statements of the triggers of each table.
//
// To change a column, SQLite needs a new table that replaces the old one. That
// drops the triggers of the table, and renaming the new table fails if there are
// views or triggers of other tables that use it.
type sqliteTriggers map[string][]sqliteTrigger

type sqliteTrigger struct{ name, statement string }

// loadTriggers returns nil for other databases.
func loadTriggers(ctx context.Context, dialectName string, conn *sql.Conn) (sqliteTriggers, error) {
	if dialectName != dialect.SQLite {
		return nil, nil
	}

	rows, err := conn.QueryContext(ctx, "SELECT tbl_name, name, sql FROM sqlite_master WHERE type = 'trigger' ORDER BY rowid")
	if err != nil {
		return nil, fmt.Errorf("reading the triggers: %w", err)
	}
	defer rows.Close()

	triggers := sqliteTriggers{}
	for rows.Next() {
		var table string
		var trigger sqliteTrigger
		if err := rows.Scan(&table, &trigger.name, &trigger.statement); err != nil {
			return nil, err
		}
		triggers[table] = append(triggers[table], trigger)
	}

	return triggers, rows.Err()
}

var dropTable = regexp.MustCompile("^DROP TABLE `([^`]+)`$")

// keep changes a plan that replaces tables so that nothing else is lost.
func (t sqliteTriggers) keep(plan *atlasMigrate.Plan) {
	if t == nil {
		return
	}

	replaced, triggers := false, []*atlasMigrate.Change{}
	for _, change := range plan.Changes {
		matches := dropTable.FindStringSubmatch(change.Cmd)
		if matches == nil {
			continue
		}
		replaced = true
		for _, trigger := range t[matches[1]] {
			triggers = append(triggers, &atlasMigrate.Change{
				Cmd:     trigger.statement,
				Comment: fmt.Sprintf("create trigger %q again", trigger.name),
			})
		}
	}
	if !replaced {
		return
	}

	changes := []*atlasMigrate.Change{{
		Cmd:     "PRAGMA legacy_alter_table = on",
		Comment: "do not check views and triggers while a table is replaced",
	}}
	changes = append(changes, plan.Changes...)
	changes = append(changes, triggers...)
	changes = append(changes, &atlasMigrate.Change{
		Cmd:     "PRAGMA legacy_alter_table = off",
		Comment: "check views and triggers again",
	})
	plan.Changes = changes
}

// releaseMigrationConn returns the connection to the pool. A plan that failed may
// have left the setting of sqliteTriggers.keep.
func releaseMigrationConn(ctx context.Context, dialectName string, conn *sql.Conn) {
	if dialectName == dialect.SQLite {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), "PRAGMA legacy_alter_table = off")
	}
	_ = conn.Close()
}
