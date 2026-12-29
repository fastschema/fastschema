package entdbadapter

import (
	"context"
	"fmt"
	"slices"
	"strings"

	atlasMigrate "ariga.io/atlas/sql/migrate"
	atlasSchema "ariga.io/atlas/sql/schema"
	"entgo.io/ent/dialect"
	entSql "entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/utils"
)

// undoRenames goes back to the names from before an earlier migration that did not end.
func undoRenames(ctx context.Context, driver dialect.Driver, managed *managedObjects, changes *db.Changes) error {
	if len(changes.Undo) == 0 {
		return nil
	}

	undo := &undoPlan{ctx: ctx, driver: driver, managed: managed, all: changes.AllRenamed}
	if err := undo.readCase(); err != nil {
		return err
	}
	if err := undo.make(changes.Undo); err != nil {
		return err
	}
	if len(undo.changes) > 0 {
		plan, err := planChanges(ctx, managed.atlas, undo.changes)
		if err != nil {
			return err
		}
		if err := applyPlan(ctx, driver, plan); err != nil {
			return fmt.Errorf("undoing the renames of a change that did not end: %w", err)
		}
		for _, item := range undo.done {
			back := []*db.RenameItem{{From: item.To, To: item.From, SchemaNamespace: item.SchemaNamespace}}
			managed.rename(utils.If(item.Type == "table", &db.Changes{RenameTables: back}, &db.Changes{RenameFields: back}))
		}
		managed.warnf("these renames of a change that did not end were undone: %s", db.DescribeRenames(undo.done))
	}
	if changes.Renames == nil {
		return nil
	}

	return changes.Renames.Undone(slices.DeleteFunc(slices.Clone(changes.Undo), func(item *db.RenameItem) bool {
		return slices.Contains(undo.unclear, item)
	}))
}

// undoPlan finds out what was done: every rename was planned when its new name was not used,
// and a rename is only done after the ones before it. If both names exist, it does nothing,
// unless it is clear that the change has made an empty one with the old name.
type undoPlan struct {
	ctx      context.Context
	driver   dialect.Driver
	managed  *managedObjects
	all      bool                          // all renames were done, see db.Changes
	anyCase  bool                          // the server finds a table by its name in any case
	tables   map[string]*atlasSchema.Table // as they are after the changes
	existing map[string]string             // the names in the database of tables that the changes rename
	changes  []atlasSchema.Change
	done     []*db.RenameItem
	unclear  []*db.RenameItem
}

// readCase asks MySQL whether Notes and notes are the same table.
func (u *undoPlan) readCase() error {
	if u.driver.Dialect() != dialect.MySQL {
		return nil
	}
	rows := &entSql.Rows{}
	if err := u.driver.Query(u.ctx, "SELECT @@lower_case_table_names", []any{}, rows); err != nil {
		return err
	}
	defer rows.Close()
	mode, err := entSql.ScanInt(rows)
	u.anyCase = mode != 0

	return err
}

func (u *undoPlan) make(planned []*db.RenameItem) error {
	names := []string{}
	for _, item := range planned {
		tables := utils.If(item.Type == "table", []string{item.From, item.To}, []string{item.SchemaNamespace})
		names = append(names, tables...)
		if u.anyCase {
			names = append(names, utils.Map(tables, strings.ToLower)...)
		}
	}
	current, err := u.managed.atlas.InspectSchema(u.ctx, "", &atlasSchema.InspectOptions{Tables: utils.Unique(names)})
	if err != nil {
		return err
	}
	u.tables, u.existing = map[string]*atlasSchema.Table{}, map[string]string{}
	for _, table := range current.Tables {
		u.tables[table.Name] = table
	}

	for i, item := range slices.Backward(planned) {
		done := u.isDone(planned, i)
		switch {
		case done && !u.has(item, item.To), !done && isBetween(item.From) && !u.has(item, item.From):
			u.managed.unclearCircle(item)
			u.unclear = append(u.unclear, item)
		case done && item.Type == "table":
			err = u.renameTable(item)
		case done:
			err = u.column(item)
		case u.has(item, item.From) || u.has(item, item.To):
		case item.Type == "table" || u.table(item.SchemaNamespace) != nil:
			err = missing(u.driver.Dialect(), item)
		}
		if err != nil {
			return err
		}
	}

	return nil
}

// isDone also looks at the rename that has made the new name free, because the column or
// table with the new name can still be the one from before.
func (u *undoPlan) isDone(planned []*db.RenameItem, i int) bool {
	item := planned[i]
	if u.all && isBetween(item.To) {
		return true
	}
	free := slices.IndexFunc(planned[:i], func(before *db.RenameItem) bool {
		return before.Type == item.Type && before.SchemaNamespace == item.SchemaNamespace && before.From == item.To
	})

	return u.has(item, item.To) && (free < 0 || u.isDone(planned, free))
}

func (u *undoPlan) has(item *db.RenameItem, name string) bool {
	if item.Type == "table" {
		return u.table(name) != nil
	}
	table := u.table(item.SchemaNamespace)
	if table == nil {
		return false
	}
	_, ok := table.Column(name)

	return ok
}

func (u *undoPlan) table(name string) *atlasSchema.Table {
	if table, ok := u.tables[name]; ok || !u.anyCase {
		return table
	}
	for existing, table := range u.tables {
		if strings.EqualFold(existing, name) {
			return table
		}
	}

	return nil
}

// missing stops the migration, because it would create an empty table or column.
func missing(dialectName string, item *db.RenameItem) error {
	cut := ""
	if dialectName == dialect.Postgres && len(item.To) > maxNameLength {
		cut = fmt.Sprintf(" PostgreSQL cuts the new name to %q.", strings.ToValidUTF8(item.To[:maxNameLength], ""))
	}

	return fmt.Errorf("a change that did not end has renamed a %s, but it has neither the old name nor the new one: %s.%s "+
		"Look for its content in the database and give it the old name", item.Type, db.DescribeRenames([]*db.RenameItem{item}), cut)
}

func (u *undoPlan) keepBoth(kind string, item *db.RenameItem) {
	u.managed.warnf("a change that did not end has planned to rename a %s, but both names exist: %s. It is not clear which "+
		"one has the content, so nothing is renamed, and the one with the old name is used. If the other one has the content, "+
		"stop the app and exchange them in the database", kind, db.DescribeRenames([]*db.RenameItem{item}))
	u.unclear = append(u.unclear, item)
}

func (u *undoPlan) renameTable(item *db.RenameItem) error {
	table, created := u.table(item.To), u.table(item.From)
	if created == table {
		return nil // The names differ only in case, which this server ignores.
	}
	if created != nil {
		if empty, err := u.isEmpty(created, nil); err != nil {
			return err
		} else if !empty {
			u.keepBoth("table", item)
			return nil
		}
		name, err := unusedTableName(u.ctx, u.managed.atlas, item.From)
		if err != nil {
			return err
		}
		u.managed.warnf("table %s was created by a change that did not end and is renamed to %s", created.Name, name)
		u.changes = append(u.changes, setAsideTable(u.driver.Dialect(), created, name)...)
		delete(u.tables, created.Name)
	}

	back := cloneMigrateTableWithNewName(table, item.From)
	u.changes = append(u.changes, &atlasSchema.RenameTable{From: table, To: back})
	delete(u.tables, table.Name)
	u.tables[item.From], u.existing[item.From] = back, table.Name
	u.done = append(u.done, item)

	return nil
}

func (u *undoPlan) column(item *db.RenameItem) error {
	table := u.table(item.SchemaNamespace)
	column, _ := table.Column(item.To)
	if created, ok := table.Column(item.From); ok {
		if empty, err := u.isEmpty(table, created); err != nil {
			return err
		} else if !empty {
			u.keepBoth("column", item)
			return nil
		}
		name := unusedColumnName(table, item.From)
		u.managed.warnf("column %s of table %s was added by a change that did not end and is renamed to %s",
			item.From, table.Name, name)
		if u.driver.Dialect() != dialect.SQLite && !created.Type.Null {
			// Nothing writes to it anymore.
			optional, columnType := *created, *created.Type
			columnType.Null = true
			optional.Type = &columnType
			u.modify(table, &atlasSchema.ModifyColumn{From: created, To: &optional, Change: atlasSchema.ChangeNull})
			created = u.replace(table, created, &optional)
		}
		u.renameColumn(table, created, name)
	}
	u.renameColumn(table, column, item.From)
	u.done = append(u.done, item)

	return nil
}

// isEmpty reports whether a table has no records, or a column only what the database has
// filled in when the column was added. Nothing is empty if it is not from the change.
func (u *undoPlan) isEmpty(table *atlasSchema.Table, column *atlasSchema.Column) (bool, error) {
	if !u.all {
		return false, nil
	}

	name := utils.If(u.existing[table.Name] == "", table.Name, u.existing[table.Name])
	builder := entSql.Dialect(u.driver.Dialect())
	query := builder.Select().AppendSelectExpr(entSql.Expr("1")).From(builder.Table(name)).Limit(1)
	if column != nil {
		query.Where(entSql.P(func(b *entSql.Builder) {
			b.Ident(column.Name).WriteString(" IS NOT NULL")
			if u.driver.Dialect() != dialect.MySQL {
				return
			}
			if _, ok := column.Default.(*atlasSchema.Literal); ok {
				b.WriteString(" AND NOT (").Ident(column.Name).WriteString(" <=> DEFAULT(").Ident(column.Name).WriteString("))")
			} else if column.Default == nil && !column.Type.Null {
				b.WriteString(" AND CAST(").Ident(column.Name).WriteString(" AS CHAR) NOT IN ('', '0')")
			}
		}))
	}
	text, args := query.Query()
	rows := &entSql.Rows{}
	if err := u.driver.Query(u.ctx, text, args, rows); err != nil {
		return false, err
	}
	defer rows.Close()
	found := rows.Next()

	return !found, rows.Err()
}

func (u *undoPlan) renameColumn(table *atlasSchema.Table, column *atlasSchema.Column, name string) {
	renamed := *column
	renamed.Name = name
	u.modify(table, &atlasSchema.RenameColumn{From: column, To: &renamed})
	u.replace(table, column, &renamed)
}

func (u *undoPlan) modify(table *atlasSchema.Table, change atlasSchema.Change) {
	u.changes = append(u.changes, &atlasSchema.ModifyTable{T: table, Changes: []atlasSchema.Change{change}})
}

func (u *undoPlan) replace(table *atlasSchema.Table, old, column *atlasSchema.Column) *atlasSchema.Column {
	table.Columns[slices.Index(table.Columns, old)] = column
	return column
}

func unusedColumnName(table *atlasSchema.Table, name string) string {
	for i := 1; ; i++ {
		candidate := shortName(name, fmt.Sprintf("_old_%d", i))
		if _, ok := table.Column(candidate); !ok {
			return candidate
		}
	}
}

// planChanges returns the statements. The schema has the name of the database, which must
// not be part of the migration files.
func planChanges(ctx context.Context, driver atlasMigrate.Driver, changes []atlasSchema.Change) (*atlasMigrate.Plan, error) {
	return driver.PlanChanges(ctx, "renames", changes, func(options *atlasMigrate.PlanOptions) {
		options.SchemaQualifier = new(string)
	})
}
