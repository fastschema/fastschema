package entdbadapter

import (
	"context"
	"fmt"
	"slices"
	"strings"

	atlasMigrate "ariga.io/atlas/sql/migrate"
	atlasSchema "ariga.io/atlas/sql/schema"
	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/utils"
)

// undoRenames goes back to the names from before an earlier migration that did not end. The
// renames are the ones that it has planned, in their order.
func undoRenames(ctx context.Context, driver dialect.Driver, managed *managedObjects, planned []*db.RenameItem) error {
	if len(planned) == 0 {
		return nil
	}

	undo := &undoPlan{ctx: ctx, managed: managed, dialect: driver.Dialect()}
	if err := undo.make(planned); err != nil {
		return err
	}
	plan, err := undo.plan(driver)
	if err != nil || plan == nil {
		return err
	}
	if err := applyPlan(ctx, driver, plan); err != nil {
		return fmt.Errorf("undoing the renames of a change that did not end: %w", err)
	}
	for _, item := range undo.done {
		back := []*db.RenameItem{{From: item.To, To: item.From, SchemaNamespace: item.SchemaNamespace}}
		if item.Type == "table" {
			managed.rename(&db.Changes{RenameTables: back})
		} else {
			managed.rename(&db.Changes{RenameFields: back})
		}
	}
	managed.warnf("these renames of a change that did not end were undone: %s", db.DescribeRenames(undo.done))

	return nil
}

// undoPlan finds out what was done: every rename was planned when its new name was not used,
// and a rename is only done after the ones before it.
type undoPlan struct {
	ctx     context.Context
	managed *managedObjects
	dialect string
	tables  map[string]*atlasSchema.Table // as they are after the changes
	changes []atlasSchema.Change
	done    []*db.RenameItem
	planned []*db.RenameItem
}

func (u *undoPlan) make(planned []*db.RenameItem) error {
	u.planned = planned
	names := []string{}
	for _, item := range planned {
		if item.Type == "table" {
			names = append(names, item.From, item.To)
		} else {
			names = append(names, item.SchemaNamespace)
		}
	}
	current, err := u.managed.atlas.InspectSchema(u.ctx, "", &atlasSchema.InspectOptions{Tables: utils.Unique(names)})
	if err != nil {
		return err
	}
	u.tables = map[string]*atlasSchema.Table{}
	for _, table := range current.Tables {
		u.tables[table.Name] = table
	}

	doneTables := 0
	for _, item := range planned {
		if item.Type != "table" {
			continue
		}
		if u.table(item.To) == nil {
			break
		}
		doneTables++
	}

	skip := len(utils.Filter(planned, func(item *db.RenameItem) bool { return item.Type == "table" })) - doneTables
	for _, item := range slices.Backward(planned) {
		switch {
		case item.Type != "table":
			u.column(item)
		case skip > 0:
			skip--
		default:
			if err := u.renameTable(item); err != nil {
				return err
			}
		}
	}

	return nil
}

// plan returns the statements, or nil if there is nothing to undo.
func (u *undoPlan) plan(driver dialect.Driver) (plan *atlasMigrate.Plan, err error) {
	names, notDone := []string{}, []*db.RenameItem{}
	for _, change := range renamesOf(u.changes) {
		if change.Type == "table" {
			names = append(names, change.From, change.To)
		}
	}
	for _, item := range u.planned {
		// The way back can also have stopped before the statement for the versions.
		if item.Type == "table" && !slices.Contains(u.done, item) && u.table(item.From) != nil && u.table(item.To) == nil {
			notDone = append(notDone, &db.RenameItem{From: item.To, To: item.From})
			names = append(names, item.From, item.To)
		}
	}
	moves, err := loadVersionMoves(u.ctx, driver, names)
	if err != nil {
		return nil, err
	}
	if len(u.changes) > 0 {
		if plan, err = planChanges(u.ctx, u.managed.atlas, u.changes); err != nil {
			return nil, err
		}
	}
	if moves != nil {
		moves.undo = true
	}
	moves.add(plan)

	return moves.finish(plan, notDone), nil
}

// table also finds a name that MySQL stores in lower case.
func (u *undoPlan) table(name string) *atlasSchema.Table {
	if table, ok := u.tables[name]; ok || u.dialect != dialect.MySQL {
		return table
	}

	return u.tables[strings.ToLower(name)]
}

func (u *undoPlan) renameTable(item *db.RenameItem) error {
	table := u.table(item.To)
	// The migration can have created an empty table with the old name.
	if created := u.table(item.From); created != nil && created != table {
		name, err := unusedTableName(u.ctx, u.managed.atlas, item.From)
		if err != nil {
			return err
		}
		u.managed.warnf("table %s was created by a change that did not end and is renamed to %s", created.Name, name)
		u.changes = append(u.changes, setAsideTable(u.dialect, created, name)...)
		delete(u.tables, created.Name)
	}

	back := cloneMigrateTableWithNewName(table, item.From)
	u.changes = append(u.changes, &atlasSchema.RenameTable{From: table, To: back})
	delete(u.tables, table.Name)
	u.tables[item.From] = back
	u.done = append(u.done, item)

	return nil
}

func (u *undoPlan) column(item *db.RenameItem) {
	table := u.table(item.SchemaNamespace)
	if table == nil {
		return
	}
	column, ok := table.Column(item.To)
	if !ok {
		return
	}

	// The migration can have added a new column with the old name. The app may have written
	// to it since then, so it is not dropped.
	if created, ok := table.Column(item.From); ok {
		name := unusedColumnName(table, item.From)
		u.managed.warnf("column %s of table %s was added by a change that did not end and is renamed to %s",
			item.From, table.Name, name)
		if u.dialect != dialect.SQLite && !created.Type.Null {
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
