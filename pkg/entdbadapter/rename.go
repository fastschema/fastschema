package entdbadapter

import (
	"context"
	"errors"
	"fmt"
	"slices"

	atlasMigrate "ariga.io/atlas/sql/migrate"
	atlasSchema "ariga.io/atlas/sql/schema"
	"entgo.io/ent/dialect"
	entSql "entgo.io/ent/dialect/sql"
	entSchema "entgo.io/ent/dialect/sql/schema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/utils"
)

// orderRenames returns the changes with every rename after the one that frees its new name.
// The columns of a circle, such as two that exchange their names, need another name between.
// The removed columns whose names are needed are the first ones, without a new name.
func orderRenames(changes *db.Changes) *db.Changes {
	order := func(items []*db.RenameItem, breakCircles bool) []*db.RenameItem {
		waiting, ordered := slices.Clone(items), []*db.RenameItem{}
		frees := func(item *db.RenameItem) int {
			return slices.IndexFunc(waiting, func(other *db.RenameItem) bool {
				return other != item && other.From == item.To && other.From != other.To && other.SchemaNamespace == item.SchemaNamespace
			})
		}
		for len(waiting) > 0 {
			next := slices.IndexFunc(waiting, func(item *db.RenameItem) bool { return frees(item) < 0 })
			if next >= 0 {
				ordered = append(ordered, waiting[next])
				waiting = slices.Delete(waiting, next, next+1)
				continue
			}
			if !breakCircles {
				return append(ordered, waiting...)
			}
			next = frees(waiting[0])
			aside, last := *waiting[next], *waiting[next]
			aside.To = unusedName(aside.From, "__renaming_", func(name string) bool {
				return slices.ContainsFunc(slices.Concat(items, ordered), func(other *db.RenameItem) bool {
					return other.SchemaNamespace == aside.SchemaNamespace && (other.From == name || other.To == name)
				})
			})
			last.From = aside.To
			ordered, waiting[next] = append(ordered, &aside), &last
		}
		return ordered
	}

	sorted := *changes
	taken := utils.Filter(changes.RemovedColumns, func(c *db.RenameItem) bool {
		return slices.ContainsFunc(changes.RenameFields, func(other *db.RenameItem) bool {
			return other.To == c.From && other.SchemaNamespace == c.SchemaNamespace
		})
	})
	sorted.RenameFields = order(slices.Concat(taken, changes.RenameFields), true)
	sorted.RenameTables = order(changes.RenameTables, false)

	return &sorted
}

// isBetween reports whether the new name is only needed until a later rename of a circle.
func isBetween(items []*db.RenameItem, at int) bool {
	return items[at].From != items[at].To && slices.ContainsFunc(items[at+1:], func(later *db.RenameItem) bool {
		return later.From == items[at].To && later.From != later.To && later.SchemaNamespace == items[at].SchemaNamespace
	})
}

// storedNames returns the changes with the names as PostgreSQL stores them. It cuts long ones,
// and only with these names, the database can tell later what was done.
func storedNames(changes *db.Changes) *db.Changes {
	cut := func(items []*db.RenameItem) []*db.RenameItem {
		return utils.Map(items, func(item *db.RenameItem) *db.RenameItem {
			stored := *item
			stored.From, stored.To, stored.SchemaNamespace = cutName(item.From), cutName(item.To), cutName(item.SchemaNamespace)
			return &stored
		})
	}
	stored := *changes
	stored.RenameTables, stored.RenameFields = cut(changes.RenameTables), cut(changes.RenameFields)
	stored.RemovedColumns = cut(changes.RemovedColumns)
	stored.RemovedJunctions = utils.Map(changes.RemovedJunctions, cutName)

	return &stored
}

func cutName(name string) string { return shortName(name, "") }

// StoredName returns the name that the database has for a table or a column of a schema.
func StoredName(dialectName, name string) string {
	return utils.If(dialectName == dialect.Postgres, cutName(name), name)
}

// IsCut reports whether the database stores a table or a column with a shorter name.
func IsCut(dialectName, name string) bool {
	return StoredName(dialectName, name) != name
}

// checkNames refuses names of the schemas that are the same after PostgreSQL has cut them.
func checkNames(tables []*entSchema.Table) error {
	names := map[string]string{}
	check := func(table, name string) error {
		key := table + "." + cutName(name)
		if other, ok := names[key]; ok && other != name {
			return fmt.Errorf("PostgreSQL cuts names to %d bytes, and then %q and %q are the same", maxNameLength, other, name)
		}
		names[key] = name
		return nil
	}
	for _, table := range tables {
		if err := check("", table.Name); err != nil {
			return err
		}
		for _, column := range table.Columns {
			if err := check(table.Name, column.Name); err != nil {
				return err
			}
		}
	}

	return nil
}

// useStoredNames gives the tables of the migration the names that PostgreSQL stores, because it
// finds the existing ones only with these. The columns are copies, so the queries do not change.
func (d *Adapter) useStoredNames() error {
	if d.driver.Dialect() != dialect.Postgres {
		return nil
	}
	if err := checkNames(d.tables); err != nil {
		return err
	}

	copies := map[*entSchema.Column]*entSchema.Column{}
	cut := func(columns []*entSchema.Column) {
		for i, column := range columns {
			if column == nil || !IsCut(dialect.Postgres, column.Name) {
				continue
			}
			if copies[column] == nil {
				stored := *column
				stored.Name = cutName(column.Name)
				copies[column] = &stored
			}
			columns[i] = copies[column]
		}
	}
	tables := slices.Clone(d.tables)
	for _, models := range d.sharedJunctions {
		tables = append(tables, utils.Map(models, func(m *Model) *entSchema.Table { return m.entTable })...)
	}
	for _, table := range tables {
		table.Name = cutName(table.Name)
		cut(table.Columns)
		cut(table.PrimaryKey)
		for _, index := range table.Indexes {
			cut(index.Columns)
		}
		for _, key := range table.ForeignKeys {
			key.RefTable.Name = cutName(key.RefTable.Name)
			cut(key.Columns)
			cut(key.RefColumns)
		}
	}

	return nil
}

// cutIndexNames gives the indexes the names that PostgreSQL stores. The one of a unique column gets
// its name only with the migration. PostgreSQL has the same names for tables and indexes.
func cutIndexNames(tables []*atlasSchema.Table) error {
	names := map[string]string{}
	for _, table := range tables {
		names[table.Name] = table.Name
	}
	for _, table := range tables {
		for _, index := range table.Indexes {
			name := index.Name
			index.Name = cutName(name)
			if other, ok := names[index.Name]; ok && other != name {
				return fmt.Errorf("PostgreSQL cuts names to %d bytes, and then the index %q of the table %q and %q are the same",
					maxNameLength, name, table.Name, other)
			}
			names[index.Name] = name
		}
	}

	return nil
}

// renameChanges refuses what the database would refuse, because MySQL cannot undo the
// statements before that at once, and renameGroup relies on it.
func renameChanges(
	ctx context.Context,
	managed *managedObjects,
	changes *db.Changes,
	first ...atlasSchema.Change,
) ([]atlasSchema.Change, error) {
	names := []string{}
	for _, c := range changes.RenameFields {
		names = append(names, c.SchemaNamespace)
	}
	for _, c := range changes.RenameTables {
		names = append(names, c.From, c.To)
	}
	if len(names) == 0 {
		return first, nil
	}

	current, err := inspectTables(ctx, managed.atlas, names)
	if err != nil {
		return nil, err
	}

	plan := slices.Clone(first)
	used, unused := map[string]bool{}, map[string]bool{} // by the renames of the plan
	for _, item := range renamesOf(first) {
		used[item.To], unused[item.From] = true, true
	}

	for i, c := range changes.RenameFields {
		between := isBetween(changes.RenameFields, i)
		table, ok := current.Table(c.SchemaNamespace)
		if !ok {
			return nil, fmt.Errorf("rename_column: table %s not found", c.SchemaNamespace)
		}

		from, ok := table.Column(c.From)
		if slices.Contains(changes.RemovedColumns, c) {
			if _, known := managed.rows[managedKey{table.Name, managedColumn, c.From}]; !ok || !known {
				continue // It never was the column of a field, so it can be the renamed one.
			}
			aside := *c
			aside.To = unusedColumnName(table, c.From, used)
			c = &aside
			managed.warnf("column %s of table %s has the content of a removed field and is renamed to %s", c.From, table.Name, c.To)
		}

		if _, ok := table.Column(c.To); ok && !unused[table.Name+"."+c.To] {
			if between {
				return nil, fmt.Errorf("rename_column: column %s.%s is left over from another change", c.SchemaNamespace, c.To)
			}
			continue
		}
		if !ok || unused[table.Name+"."+c.From] {
			return nil, fmt.Errorf("rename_column: column %s.%s not found", c.SchemaNamespace, c.From)
		}
		if used[table.Name+"."+c.To] {
			return nil, fmt.Errorf("rename_column: two columns of %s are renamed to %s", c.SchemaNamespace, c.To)
		}
		used[table.Name+"."+c.To], unused[table.Name+"."+c.From] = true, true

		to := *from
		to.Name = c.To
		if between {
			table.Columns = append(table.Columns, &to) // for the last rename of the circle
		}
		plan = append(plan, &atlasSchema.ModifyTable{
			T:       table,
			Changes: []atlasSchema.Change{&atlasSchema.RenameColumn{From: from, To: &to}},
		})
	}

	for _, c := range changes.RenameTables {
		table, ok := current.Table(c.From)
		_, exists := current.Table(c.To)
		if !ok || unused[c.From] {
			return nil, fmt.Errorf("table %s not found", c.From)
		}
		if c.From == c.To {
			continue
		}
		if exists && !unused[c.To] || used[c.To] {
			return nil, fmt.Errorf("table %s cannot be renamed to %s, which exists", c.From, c.To)
		}
		used[c.To], unused[c.From] = true, true

		plan = append(plan, &atlasSchema.RenameTable{
			From: table,
			To:   cloneMigrateTableWithNewName(table, c.To),
		})
	}

	return plan, nil
}

// renamesOf returns the renames of a plan in their order.
func renamesOf(plan []atlasSchema.Change) []*db.RenameItem {
	items := []*db.RenameItem{}
	for _, change := range plan {
		switch change := change.(type) {
		case *atlasSchema.RenameTable:
			items = append(items, &db.RenameItem{Type: "table", From: change.From.Name, To: change.To.Name})
		case *atlasSchema.ModifyTable:
			for _, c := range change.Changes {
				if rename, ok := c.(*atlasSchema.RenameColumn); ok {
					items = append(items, &db.RenameItem{
						Type: "column", From: rename.From.Name, To: rename.To.Name, SchemaNamespace: change.T.Name,
					})
				}
			}
		}
	}

	return items
}

// warnLeft is for a store that does not keep the renames.
func (m *managedObjects) warnLeft(renames []*db.RenameItem, moves *versionMoves) {
	m.warnf("a change has failed, and it is not known whether its renames were undone: %s. The content can be "+
		"under the new names, next to empty tables and columns with the old ones. Compare them in the database, and "+
		"rename the ones with the content back before you restart the app%s", db.DescribeRenames(renames), moves.describeBack(renames))
}

// applyPlan executes the plan in a transaction. After an error, it reports whether a part of
// the plan can still be in the database.
func applyPlan(ctx context.Context, driver dialect.Driver, plan *atlasMigrate.Plan) (left bool, err error) {
	done, err := execInTx(ctx, driver, commandsOf(plan.Changes))
	if err == nil {
		return false, nil
	}
	if driver.Dialect() != dialect.MySQL {
		return done == len(plan.Changes) && !isAlive(ctx, driver), err
	}

	// MySQL commits every change of a table at once. If the connection still works, see isAlive.
	if e := revertPlan(ctx, driver, &atlasMigrate.Plan{Changes: plan.Changes[:done]}); e != nil {
		return true, errors.Join(err, e)
	}

	return false, err
}

// revertPlan undoes a plan that was applied.
func revertPlan(ctx context.Context, driver dialect.Driver, plan *atlasMigrate.Plan) error {
	statements := []string{}
	for _, change := range slices.Backward(plan.Changes) {
		reverse, err := change.ReverseStmts()
		if err != nil {
			return err
		}
		statements = append(statements, reverse...)
	}
	_, err := execInTx(context.WithoutCancel(ctx), driver, statements)

	return err
}

// isAlive reports whether the connection still works after a statement or a commit has failed.
// Then it was not executed. Only if the connection is lost, the answer can be lost too.
func isAlive(ctx context.Context, driver dialect.Driver) bool {
	rows := &entSql.Rows{}
	if err := driver.Query(context.WithoutCancel(ctx), "SELECT 1", []any{}, rows); err != nil {
		return false
	}

	return rows.Close() == nil
}

func commandsOf(changes []*atlasMigrate.Change) []string {
	return utils.Map(changes, func(c *atlasMigrate.Change) string { return c.Cmd })
}

// execInTx also returns how many statements succeeded. If these are all, the error is the one
// of the commit.
func execInTx(ctx context.Context, driver dialect.Driver, statements []string) (int, error) {
	tx, err := driver.Tx(ctx)
	if err != nil {
		return 0, err
	}

	for i, statement := range statements {
		if err := tx.Exec(ctx, statement, []any{}, nil); err != nil {
			return i, errors.Join(fmt.Errorf("%s: %w", statement, err), tx.Rollback())
		}
	}

	return len(statements), tx.Commit()
}
