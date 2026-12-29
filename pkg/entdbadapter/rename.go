package entdbadapter

import (
	"context"
	"errors"
	"fmt"
	"slices"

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
	migrateDriver atlasMigrate.Driver,
	changes *db.Changes,
	first ...atlasSchema.Change,
) (*atlasMigrate.Plan, error) {
	plan, err := renameChanges(ctx, migrateDriver, changes, first...)
	if err != nil || len(plan) == 0 {
		return nil, err
	}

	return planChanges(ctx, migrateDriver, plan)
}

// renameChanges refuses what the database would refuse, because MySQL cannot undo the
// statements before that at once, and undoRenames relies on it.
func renameChanges(
	ctx context.Context,
	migrateDriver atlasMigrate.Driver,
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

	current, err := migrateDriver.InspectSchema(ctx, "", &atlasSchema.InspectOptions{Tables: utils.Unique(names)})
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

		if _, ok := table.Column(c.To); ok {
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

// renamedTable finds a table that an interrupted migration has renamed.
func renamedTable(current *atlasSchema.Schema, changes *db.Changes, name string) (*atlasSchema.Table, bool) {
	for _, c := range changes.RenameTables {
		if c.From == name {
			return current.Table(c.To)
		}
	}

	return nil, false
}

// applyPlan executes the plan in a transaction.
func applyPlan(ctx context.Context, driver dialect.Driver, plan *atlasMigrate.Plan) error {
	statements := []string{}
	for _, c := range plan.Changes {
		statements = append(statements, c.Cmd)
	}

	done, err := execInTx(ctx, driver, statements)
	if err != nil && done > 0 && driver.Dialect() == dialect.MySQL {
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

	_, err := execInTx(context.WithoutCancel(ctx), driver, statements)
	return err
}

// execInTx also returns how many statements succeeded.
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
