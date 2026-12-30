package entdbadapter

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	atlasMigrate "ariga.io/atlas/sql/migrate"
	atlasSchema "ariga.io/atlas/sql/schema"
	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
)

// The versions of records are found by the table of the record, see StoredName. When a table gets another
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

// tableHasVersions reports whether the schema of a table has versions.
func tableHasVersions(dialect string, schemas []*schema.Schema, table string) bool {
	return slices.ContainsFunc(schemas, func(s *schema.Schema) bool {
		return s.Versions != nil && StoredName(dialect, s.Namespace) == table
	})
}

// versionMoves returns nil if the database has no table for versions, or if no table is renamed.
func (m *managedObjects) versionMoves(ctx context.Context, renames []*db.RenameItem) (*versionMoves, error) {
	names, driver := []string{}, m.driver
	for _, item := range renames {
		if item.Type == "table" {
			names = append(names, item.From, item.To)
		}
	}
	if len(names) == 0 {
		return nil, nil
	}
	if ok, err := tableExists(ctx, driver, fs.ContentVersionTable); err != nil || !ok {
		return nil, err
	}

	moves := &versionMoves{dialect: driver.Dialect(), tables: map[string]bool{}, always: m.hasVersions}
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
		if !m.tables[from] && !m.tables[to] && (m.always == nil || !m.always(to)) {
			changes = append(changes, change)
			continue
		}
		// They belong to another table that had this name.
		changes = append(changes, &atlasMigrate.Change{
			Cmd:     fmt.Sprintf("DELETE FROM %s WHERE %s = %s", m.name(fs.ContentVersionTable), m.name("table_name"), m.text(to)),
			Comment: fmt.Sprintf("delete the versions of a former table %q", to),
		})
		changes = append(changes, change, m.move(from, to))
		m.tables[to], m.tables[from] = m.tables[from], false
	}
	plan.Changes = changes
}

// back is add for the undo of renames. The versions go first: MySQL commits them right before it
// runs the rename. If the undo stops there, or MySQL refuses the rename, they have their name back
// and the table does not, and the next undo only has to rename the table. If they still have the
// old name, the migration has stopped before it moved them. The items are the renames by the
// changes that undo them.
func (m *versionMoves) back(plan *atlasMigrate.Plan, items map[atlasSchema.Change]*db.RenameItem) {
	if m == nil {
		return
	}

	changes := make([]*atlasMigrate.Change, 0, len(plan.Changes))
	for _, change := range plan.Changes {
		if item, ok := items[change.Source]; ok {
			changes = append(changes, m.moveOnly(item.To, item.From)...)
		}
		changes = append(changes, change)
	}
	plan.Changes = changes
}

// moveOnly returns the statement if the versions are not moved yet.
func (m *versionMoves) moveOnly(from, to string) []*atlasMigrate.Change {
	if m == nil || !m.tables[from] || m.tables[to] {
		return nil
	}
	m.tables[to], m.tables[from] = true, false

	return []*atlasMigrate.Change{m.move(from, to)}
}

// left returns the statement for the rename after which an interrupted migration has stopped,
// although all renames are done. The ones before it in a chain have their versions. A table
// with the old name that has records was used by an older version of the app.
func (m *versionMoves) left(
	renames []*db.RenameItem, isUsed func(from, to string) (bool, error),
) (changes []*atlasMigrate.Change, err error) {
	for _, item := range renames {
		if item.Type != "table" || slices.ContainsFunc(renames, func(later *db.RenameItem) bool {
			return later.Type == "table" && later.To == item.From
		}) {
			continue
		}
		change := m.moveOnly(item.From, item.To)
		if len(change) == 0 {
			continue
		}
		if used, err := isUsed(item.From, item.To); err != nil {
			return nil, err
		} else if !used {
			changes = append(changes, change...)
		}
	}

	return changes, nil
}

// describe says for a warning where the versions are, if the tables that it names have some.
func (m *versionMoves) describe() string {
	if m == nil {
		return ""
	}
	names := slices.Sorted(maps.Keys(m.tables))
	names = slices.DeleteFunc(names, func(name string) bool { return !m.tables[name] })
	if len(names) == 0 {
		return ""
	}

	return fmt.Sprintf(". The versions of the records belong to the name of the table, in the column table_name of %s, which has: %s",
		fs.ContentVersionTable, strings.Join(names, ", "))
}

// describeBack says for a warning what to do with the versions if somebody undoes the renames.
func (m *versionMoves) describeBack(renames []*db.RenameItem) string {
	if m == nil {
		return ""
	}
	tables := utils.Filter(renames, func(item *db.RenameItem) bool {
		return item.Type == "table" && (m.tables[item.From] || m.tables[item.To])
	})
	if len(tables) == 0 {
		return ""
	}

	return fmt.Sprintf(". The versions of the records belong to the name of the table. So the column table_name of %s "+
		"must have the old name too, also if only the versions have the new one: %s", fs.ContentVersionTable, db.DescribeRenames(tables))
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
