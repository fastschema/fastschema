package entdbadapter

import (
	"context"
	"errors"
	"fmt"
	"slices"

	atlasMigrate "ariga.io/atlas/sql/migrate"
	atlasSchema "ariga.io/atlas/sql/schema"
	"entgo.io/ent/dialect"
	entSchema "entgo.io/ent/dialect/sql/schema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/utils"
)

// finishEarlier continues after a migration that did not end. If all its renames are done, a
// migration with the same changes only has to do the rest. Otherwise the ones that were done
// are undone, and the names are the ones from before. Renames for which that is not clear stay
// as they are and are returned.
func (m *managedObjects) finishEarlier(
	ctx context.Context,
	changes *db.Changes,
	wanted []*entSchema.Table,
) (renamed bool, unclear []*db.RenameItem, err error) {
	if len(changes.Earlier.Planned) == 0 {
		return false, nil, nil
	}
	reader := &renameReader{ctx: ctx, managed: m, wanted: utils.If(changes.Undo, nil, wanted)}
	groups, err := reader.read(changes.Earlier)
	if err != nil {
		return false, nil, err
	}

	complete, mixed := !changes.Undo, false
	for _, g := range groups {
		if g.missing {
			return false, nil, missing(g.items)
		}
		if g.unclear {
			unclear = append(unclear, g.items...)
		}
		complete = complete && g.done == len(g.items)
		mixed = mixed || g.mixed
		for i := range g.items {
			mixed = mixed || isBetween(g.items, i)
		}
	}
	moves, err := m.versionMoves(ctx, changes.Earlier.Planned)
	if err != nil {
		return false, nil, err
	}
	switch names := db.DescribeRenames(unclear); {
	case len(unclear) > 0 && !changes.Undo:
		return false, nil, fmt.Errorf("it is not clear which of its renames were done, or what an older version of the app "+
			"has written after them: %s", names)
	case len(unclear) > 0:
		m.warnf("a change that did not end has planned these renames, and it is not clear whether they were done, or both "+
			"names have content: %s. Nothing of them is renamed, and the old names are used. If the content is under the "+
			"other names, stop the app and exchange them in the database%s", names, moves.describe())
	case complete && mixed:
		m.warnf("the renames of a change that did not end are kept: %s. If an older version of the app was used after "+
			"them, what it has written is under other names", db.DescribeRenames(changes.Earlier.Planned))
	}
	if complete {
		left, err := moves.left(changes.Earlier.Planned, func(from, to string) (bool, error) {
			table := reader.table(from)
			if table == nil || reader.key(from) == reader.key(to) {
				return false, nil
			}
			empty, err := reader.isEmpty(table, nil)
			return !empty, err
		})
		if len(left) > 0 {
			_, err = execInTx(ctx, m.driver, commandsOf(left))
		}
		return err == nil, nil, err
	}

	undo := &undoPlan{
		renameReader: reader, groups: groups, used: map[string]bool{}, moves: moves, undoes: map[atlasSchema.Change]*db.RenameItem{},
	}
	if err := undo.run(changes, unclear); err != nil {
		return false, nil, fmt.Errorf("undoing the renames of a change that did not end: %w", err)
	}

	return false, unclear, nil
}

// missing stops the migration, because it would create an empty table or column.
func missing(items []*db.RenameItem) error {
	return fmt.Errorf("a change that did not end has renamed a %s, but it has neither the old name nor the new one: %s. "+
		"Look for its content in the database and give it the old name", items[0].Type, db.DescribeRenames(items))
}

// undoPlan does what the groups need to get their old names back.
type undoPlan struct {
	*renameReader

	groups  []*renameGroup
	changes []atlasSchema.Change
	used    map[string]bool // names of tables that are set aside
	moves   *versionMoves
	undoes  map[atlasSchema.Change]*db.RenameItem // the renames of tables by the changes that undo them
}

func (u *undoPlan) run(changes *db.Changes, unclear []*db.RenameItem) error {
	// What the change has created with the old names is moved first, while it is still known
	// that all renames are done. A retry can begin here again.
	if err := u.setAsideCreated(); err != nil {
		return err
	}
	if _, err := u.execute(); err != nil {
		return err
	}
	// The groups do not have the tables whose names are the same for this server.
	same := []*atlasMigrate.Change{}
	for _, item := range changes.Earlier.Planned {
		if item.Type == "table" && u.key(item.From) == u.key(item.To) {
			same = append(same, u.moves.moveOnly(item.To, item.From)...)
		}
	}
	if len(same) > 0 {
		if _, err := execInTx(u.ctx, u.managed.driver, commandsOf(same)); err != nil {
			return err
		}
	}

	undone := u.rename(changes.Earlier.Planned)
	if len(undone) > 0 {
		if changes.Renames != nil {
			if err := changes.Renames.Before(db.RenameState{Planned: changes.Earlier.Planned}); err != nil {
				return err
			}
		}
		if untouched, err := u.execute(); err != nil {
			if untouched && changes.Renames != nil {
				err = errors.Join(err, changes.Renames.After(changes.Earlier))
			}
			return err
		}
		for _, item := range undone {
			back := []*db.RenameItem{{From: item.To, To: item.From, SchemaNamespace: item.SchemaNamespace}}
			u.managed.rename(utils.If(item.Type == "table", &db.Changes{RenameTables: back}, &db.Changes{RenameFields: back}), true)
		}
		u.managed.warnf("these renames of a change that did not end were undone: %s", db.DescribeRenames(undone))
	}
	if changes.Renames != nil {
		if err := changes.Renames.After(db.RenameState{Planned: unclear}); err != nil {
			// The row still has the renames, but not that they are done, so nothing is undone twice.
			u.managed.warnf("cannot store that the renames were undone: %v", err)
		}
	}

	return nil
}

// execute does the changes until now. After an error, it reports whether the database is
// surely as before.
func (u *undoPlan) execute() (untouched bool, err error) {
	if len(u.changes) == 0 {
		return true, nil
	}
	plan, err := planChanges(u.ctx, u.managed.atlas, u.changes)
	u.changes = nil
	if err != nil {
		return true, err
	}
	u.moves.back(plan, u.undoes)
	driver, statements := u.managed.driver, commandsOf(plan.Changes)
	done, err := execInTx(u.ctx, driver, statements)
	if err == nil {
		return false, nil
	}
	if driver.Dialect() == dialect.MySQL {
		return done == 0 && isAlive(u.ctx, driver), err // The names show what was done.
	}

	return done < len(statements) || isAlive(u.ctx, driver), err
}

func (u *undoPlan) setAsideCreated() error {
	for _, g := range u.groups {
		if g.unclear {
			continue
		}
		for _, name := range g.created {
			if g.isTable() {
				table := u.table(name)
				aside, err := unusedTableName(u.ctx, u.managed.atlas, name, u.used)
				if err != nil {
					return err
				}
				u.managed.warnf("table %s was created by a change that did not end and is renamed to %s", table.Name, aside)
				changes := setAsideTable(u.managed.driver.Dialect(), table, aside)
				u.changes = append(u.changes, changes...)
				u.ownVersions(g, name, aside, changes)
				delete(u.tables, u.key(name))
				continue
			}

			now, _ := nameNow(utils.Filter(u.groups, func(g *renameGroup) bool { return g.isTable() }), g.items[0].SchemaNamespace)
			table := u.table(now)
			created, _ := table.Column(name)
			aside := unusedColumnName(table, name, nil)
			u.managed.warnf("column %s of table %s was added by a change that did not end and is renamed to %s", name, table.Name, aside)
			if u.managed.driver.Dialect() != dialect.SQLite && !created.Type.Null {
				// Nothing writes to it anymore.
				optional := nullable(created)
				u.modify(table, &atlasSchema.ModifyColumn{From: created, To: optional, Change: atlasSchema.ChangeNull})
				created = u.replace(table, created, optional)
			}
			u.renameColumn(table, created, aside)
		}
	}

	return nil
}

// ownVersions takes the versions of a created table along, if the ones of the table that had its
// name before are under the new name.
func (u *undoPlan) ownVersions(g *renameGroup, name, aside string, changes []atlasSchema.Change) {
	for _, item := range g.items {
		if u.moves == nil || item.From != name || !u.moves.tables[item.To] {
			continue
		}
		for _, change := range changes {
			if _, ok := change.(*atlasSchema.RenameTable); ok {
				u.undoes[change] = &db.RenameItem{Type: "table", From: aside, To: name}
			}
		}
	}
}

// rename undoes the last rename first, so the tables have their old names before the columns.
func (u *undoPlan) rename(planned []*db.RenameItem) (undone []*db.RenameItem) {
	for _, item := range slices.Backward(planned) {
		if !slices.ContainsFunc(u.groups, func(g *renameGroup) bool {
			return !g.unclear && slices.Contains(g.items[:g.done], item)
		}) {
			continue
		}
		undone = append(undone, item)
		if item.Type != "table" {
			table := u.table(item.SchemaNamespace)
			column, _ := table.Column(item.To)
			u.renameColumn(table, column, item.From)
			continue
		}
		table := u.table(item.To)
		back := cloneMigrateTableWithNewName(table, item.From)
		change := &atlasSchema.RenameTable{From: table, To: back}
		u.changes = append(u.changes, change)
		if u.moves != nil {
			u.undoes[change] = item
		}
		delete(u.tables, u.key(item.To))
		u.tables[u.key(item.From)] = back
	}

	return undone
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

func unusedColumnName(table *atlasSchema.Table, name string, used map[string]bool) string {
	return unusedName(name, "_old_", func(candidate string) bool {
		_, ok := table.Column(candidate)
		return ok || used[table.Name+"."+candidate]
	})
}

func unusedName(name, suffix string, isUsed func(string) bool) string {
	for i := 1; ; i++ {
		if candidate := shortName(name, fmt.Sprintf("%s%d", suffix, i)); !isUsed(candidate) {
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
