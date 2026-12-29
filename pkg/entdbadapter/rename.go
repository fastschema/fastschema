package entdbadapter

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	atlasMigrate "ariga.io/atlas/sql/migrate"
	atlasSchema "ariga.io/atlas/sql/schema"
	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/utils"
)

// planRenames returns the plan that applies the first changes, and then renames
// columns and tables. It is nil if there is nothing to do. A column that already has
// the new name is skipped.
func planRenames(
	ctx context.Context,
	managed *managedObjects,
	changes *db.Changes,
	first ...atlasSchema.Change,
) (*atlasMigrate.Plan, error) {
	plan, err := renameChanges(ctx, managed, changes, first...)
	if err != nil || len(plan) == 0 {
		return nil, err
	}

	return planChanges(ctx, managed.atlas, plan)
}

// orderRenames returns the changes with every rename after the one that frees its new name.
// The columns of a circle, such as two that exchange their names, need another name between.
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
			aside.To = shortName(aside.From, betweenSuffix)
			last.From = aside.To
			ordered, waiting[next] = append(ordered, &aside), &last
		}
		return ordered
	}

	sorted := *changes
	sorted.RenameFields, sorted.RenameTables = order(changes.RenameFields, true), order(changes.RenameTables, false)

	return &sorted
}

const betweenSuffix = "__renaming"

func isBetween(name string) bool { return strings.HasSuffix(name, betweenSuffix) }

// renameChanges refuses what the database would refuse, because MySQL cannot undo the
// statements before that at once, and undoRenames relies on it.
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

	current, err := managed.atlas.InspectSchema(ctx, "", &atlasSchema.InspectOptions{Tables: utils.Unique(names)})
	if err != nil {
		return nil, err
	}

	plan := slices.Clone(first)
	used, unused := map[string]bool{}, map[string]bool{} // by the renames of the plan
	for _, item := range renamesOf(first) {
		used[item.To], unused[item.From] = true, true
	}

	for _, c := range changes.RenameFields {
		table, ok := current.Table(c.SchemaNamespace)
		if !ok && changes.Resumed {
			table, ok = renamedTable(current, changes, c.SchemaNamespace)
		}
		if !ok {
			return nil, fmt.Errorf("rename_column: table %s not found", c.SchemaNamespace)
		}

		if _, ok := table.Column(c.To); ok && !unused[table.Name+"."+c.To] {
			if isBetween(c.To) && !changes.Resumed {
				return nil, fmt.Errorf("rename_column: column %s.%s is left over from another change", c.SchemaNamespace, c.To)
			}
			continue
		}
		if isBetween(c.To) && changes.Resumed {
			if !changes.AllRenamed {
				managed.unclearCircle(c)
			}
			continue
		}

		from, ok := table.Column(c.From)
		if !ok || unused[table.Name+"."+c.From] {
			return nil, fmt.Errorf("rename_column: column %s.%s not found", c.SchemaNamespace, c.From)
		}
		if used[table.Name+"."+c.To] {
			return nil, fmt.Errorf("rename_column: two columns of %s are renamed to %s", c.SchemaNamespace, c.To)
		}
		used[table.Name+"."+c.To], unused[table.Name+"."+c.From] = true, true

		to := *from
		to.Name = c.To
		if isBetween(c.To) {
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
		if !ok && exists && changes.Resumed {
			continue
		}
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

func (m *managedObjects) unclearCircle(item *db.RenameItem) {
	m.warnf("a change that did not end has planned to exchange the names of columns of table %s, and it is not clear whether "+
		"it has: %s. Nothing is renamed. If the content is under the wrong names, stop the app and exchange them in the database",
		item.SchemaNamespace, db.DescribeRenames([]*db.RenameItem{item}))
}

// renamedTable finds a table that an interrupted migration has renamed.
func renamedTable(current *atlasSchema.Schema, changes *db.Changes, name string) (*atlasSchema.Table, bool) {
	for _, c := range changes.RenameTables {
		if c.From == name {
			return current.Table(c.To)
		}
	}

	return nil, false
}

// errRenamesLeft is part of the error if it is not known whether renames are in the database.
var errRenamesLeft = errors.New("the renames of the change can still be in the database")

// failed tells what became of the renames of a migration that has failed with the error.
func (m *managedObjects) failed(changes *db.Changes, renames []*db.RenameItem, err error) error {
	switch {
	case changes.Renames == nil && errors.Is(err, errRenamesLeft):
		m.warnf("a change has failed, and it is not known whether its renames were undone: %s. The content can be "+
			"under the new names, next to empty tables and columns with the old ones. Compare them in the database, and "+
			"rename the ones with the content back before you restart the app", db.DescribeRenames(renames))
	case changes.Renames != nil && !errors.Is(err, errRenamesLeft):
		return errors.Join(err, changes.Renames.Undone(renames))
	}

	return err
}

// applyPlan executes the plan in a transaction.
func applyPlan(ctx context.Context, driver dialect.Driver, plan *atlasMigrate.Plan) error {
	statements := []string{}
	for _, c := range plan.Changes {
		statements = append(statements, c.Cmd)
	}

	done, err := execInTx(ctx, driver, statements)
	if err != nil && done > 0 && driver.Dialect() == dialect.MySQL && !errors.Is(err, errRenamesLeft) {
		// MySQL commits every change of a table at once.
		return errors.Join(err, revertPlan(ctx, driver, &atlasMigrate.Plan{Changes: plan.Changes[:done]}))
	}

	return err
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

	if _, err := execInTx(context.WithoutCancel(ctx), driver, statements); err != nil {
		return errors.Join(err, errRenamesLeft)
	}

	return nil
}

// execInTx also returns how many statements succeeded.
func execInTx(ctx context.Context, driver dialect.Driver, statements []string) (int, error) {
	tx, err := driver.Tx(ctx)
	if err != nil {
		return 0, err
	}

	for i, statement := range statements {
		if err := tx.Exec(ctx, statement, []any{}, nil); err != nil {
			err = fmt.Errorf("%s: %w", statement, err)
			undone := tx.Rollback()
			if undone != nil && driver.Dialect() == dialect.MySQL {
				// Without a connection, the statement can have been executed.
				undone = errors.Join(undone, errRenamesLeft)
			}
			return i, errors.Join(err, undone)
		}
	}
	if err := tx.Commit(); err != nil {
		return len(statements), errors.Join(err, errRenamesLeft)
	}

	return len(statements), nil
}
