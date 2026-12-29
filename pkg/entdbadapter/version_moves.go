package entdbadapter

import (
	"context"
	"fmt"
	"strings"

	atlasMigrate "ariga.io/atlas/sql/migrate"
	atlasSchema "ariga.io/atlas/sql/schema"
	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
)

// The versions of records are found by the table of the record. When a table gets another
// name, the statements in this file take them along. They are part of the plan of the
// renames, so they are undone with it and are in the migration files for other databases.

// versionMoves adds these statements to a plan.
type versionMoves struct {
	dialect string
	tables  map[string]bool // the tables that have versions
	// always is true for the tables of schemas with versions. This database may have none
	// yet, but the one that gets the migration file.
	always func(table string) bool
}

// loadVersionMoves returns nil if the database has no table for versions.
func loadVersionMoves(ctx context.Context, driver dialect.Driver, names []string) (*versionMoves, error) {
	if len(names) == 0 {
		return nil, nil
	}
	if ok, err := tableExists(ctx, driver, fs.ContentVersionTable); err != nil || !ok {
		return nil, err
	}

	moves := &versionMoves{dialect: driver.Dialect(), tables: map[string]bool{}, always: func(string) bool { return false }}
	for _, name := range utils.Unique(names) {
		build := sql.Dialect(driver.Dialect())
		query, args := build.Select("number").From(build.Table(fs.ContentVersionTable)).Where(sql.EQ("table_name", name)).Limit(1).Query()
		found := []int{}
		if err := scanColumn(ctx, driver, query, args, &found); err != nil {
			return nil, fmt.Errorf("looking for the versions of %s: %w", name, err)
		}
		moves.tables[name] = len(found) > 0
	}

	return moves, nil
}

func tableExists(ctx context.Context, driver dialect.Driver, name string) (bool, error) {
	count := []int{}
	err := scanColumn(ctx, driver, hasTableQueries[driver.Dialect()], []any{name}, &count)

	return len(count) == 1 && count[0] > 0, err
}

func scanColumn(ctx context.Context, driver dialect.Driver, query string, args []any, values *[]int) error {
	rows := &sql.Rows{}
	if err := driver.Query(ctx, query, args, rows); err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	return sql.ScanSlice(rows, values)
}

// add puts the statements next to the renames of the tables.
func (m *versionMoves) add(plan *atlasMigrate.Plan) {
	if m == nil || plan == nil {
		return
	}

	changes := make([]*atlasMigrate.Change, 0, len(plan.Changes))
	for _, change := range plan.Changes {
		rename, ok := change.Source.(*atlasSchema.RenameTable)
		if !ok {
			changes = append(changes, change)
			continue
		}

		from, to := rename.From.Name, rename.To.Name
		if !m.tables[from] && !m.tables[to] && !m.always(to) {
			changes = append(changes, change)
			continue
		}
		// They belong to another table that had this name. MySQL also finds the versions of
		// this one if only the case is different.
		if !strings.EqualFold(from, to) {
			changes = append(changes, &atlasMigrate.Change{
				Cmd:     fmt.Sprintf("DELETE FROM %s WHERE %s = %s", m.name(fs.ContentVersionTable), m.name("table_name"), m.text(to)),
				Comment: fmt.Sprintf("delete the versions of a former table %q", to),
			})
		}
		changes = append(changes, change, m.move(from, to))
		m.tables[to], m.tables[from] = m.tables[from], false
	}
	plan.Changes = changes
}

// back is add for the undo of renames. The versions go first: MySQL commits them together with
// the rename, so an undo that stops leaves nothing to guess for the next one. If they still
// have the old name, the migration has stopped before it moved them.
func (m *versionMoves) back(plan *atlasMigrate.Plan) {
	changes := make([]*atlasMigrate.Change, 0, len(plan.Changes))
	for _, change := range plan.Changes {
		if rename, ok := change.Source.(*atlasSchema.RenameTable); ok {
			from, to := rename.From.Name, rename.To.Name
			if m.tables[from] && (!m.tables[to] || strings.EqualFold(from, to)) {
				changes = append(changes, m.move(from, to))
				m.tables[to], m.tables[from] = true, false
			}
		}
		changes = append(changes, change)
	}
	plan.Changes = changes
}

// left returns the statement for the rename after which an interrupted migration has stopped.
// Nothing came after it, so no table has the old name.
func (m *versionMoves) left(renames []*db.RenameItem, exists func(table string) (bool, error)) ([]*atlasMigrate.Change, error) {
	changes := []*atlasMigrate.Change{}
	for _, item := range renames {
		if !m.tables[item.From] || m.tables[item.To] {
			continue
		}
		if ok, err := exists(item.From); err != nil {
			return nil, err
		} else if ok {
			continue
		}
		changes = append(changes, m.move(item.From, item.To))
		m.tables[item.To], m.tables[item.From] = true, false
	}

	return changes, nil
}

func (m *versionMoves) move(from, to string) *atlasMigrate.Change {
	statement := func(from, to string) string {
		column := m.name("table_name")
		return fmt.Sprintf("UPDATE %s SET %s = %s WHERE %s = %s", m.name(fs.ContentVersionTable), column, m.text(to), column, m.text(from))
	}

	return &atlasMigrate.Change{
		Cmd:     statement(from, to),
		Comment: fmt.Sprintf("keep the versions of the records of %q", to),
		Reverse: statement(to, from),
	}
}

func (m *versionMoves) name(name string) string {
	if m.dialect == dialect.MySQL {
		return "`" + strings.ReplaceAll(name, "`", "``") + "`"
	}

	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// text returns a string literal, because migration files have no arguments.
func (m *versionMoves) text(value string) string {
	if m.dialect == dialect.MySQL {
		value = strings.ReplaceAll(value, `\`, `\\`)
	}

	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

func tableNames(renames []*db.RenameItem) []string {
	names := []string{}
	for _, item := range renames {
		names = append(names, item.From, item.To)
	}

	return names
}

// moveVersions completes the plan of the renames, which can be nil.
func (d *Adapter) moveVersions(
	ctx context.Context,
	driver dialect.Driver,
	plan *atlasMigrate.Plan,
	changes *db.Changes,
) (*atlasMigrate.Plan, error) {
	moves, err := loadVersionMoves(ctx, driver, tableNames(changes.RenameTables))
	if err != nil || moves == nil {
		return plan, err
	}
	moves.always = func(table string) bool {
		for _, s := range d.schemaBuilder.Schemas() {
			if s.Namespace == table && s.Versions != nil {
				return true
			}
		}
		return false
	}
	left := []*atlasMigrate.Change{}
	if changes.Resumed {
		if left, err = moves.left(changes.RenameTables, func(table string) (bool, error) {
			return tableExists(ctx, driver, table)
		}); err != nil {
			return nil, err
		}
	}
	moves.add(plan)
	if len(left) > 0 {
		if plan == nil {
			plan = &atlasMigrate.Plan{Name: AutoMigrationName, Reversible: true}
		}
		plan.Changes = append(left, plan.Changes...)
	}

	return plan, nil
}

// moveVersionsBack completes the plan of an undo. It only follows the renames of the plan: a
// table that the undo leaves alone keeps its versions.
func moveVersionsBack(ctx context.Context, driver dialect.Driver, plan *atlasMigrate.Plan) error {
	names := []string{}
	for _, change := range plan.Changes {
		if rename, ok := change.Source.(*atlasSchema.RenameTable); ok {
			names = append(names, rename.From.Name, rename.To.Name)
		}
	}
	moves, err := loadVersionMoves(ctx, driver, names)
	if err != nil || moves == nil {
		return err
	}
	moves.back(plan)

	return nil
}
