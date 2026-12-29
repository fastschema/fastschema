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
	names := []string{}
	for _, c := range changes.RenameFields {
		names = append(names, c.SchemaNamespace)
	}
	for _, c := range changes.RenameTables {
		names = append(names, c.From)
		if changes.Resumed || changes.Undo {
			names = append(names, c.To)
		}
	}
	if len(names) == 0 && len(first) == 0 {
		return nil, nil
	}

	current := &atlasSchema.Schema{}
	if len(names) > 0 {
		var err error
		current, err = migrateDriver.InspectSchema(ctx, "", &atlasSchema.InspectOptions{Tables: utils.Unique(names)})
		if err != nil {
			return nil, err
		}
	}

	plan := first
	for _, c := range changes.RenameFields {
		table, ok := current.Table(c.SchemaNamespace)
		if changes.Undo || !ok && changes.Resumed {
			if renamed, found := renamedTable(current, changes, c.SchemaNamespace); found {
				table, ok = renamed, true
			}
		}
		if !ok && changes.Undo {
			continue
		}
		if !ok {
			return nil, fmt.Errorf("rename_column: table %s not found", c.SchemaNamespace)
		}

		if _, ok := table.Column(c.To); ok {
			continue
		}

		from, ok := table.Column(c.From)
		if !ok && changes.Undo {
			continue
		}
		if !ok {
			return nil, fmt.Errorf("rename_column: column %s.%s not found", c.SchemaNamespace, c.From)
		}

		to := *from
		to.Name = c.To
		plan = append(plan, &atlasSchema.ModifyTable{
			T:       table,
			Changes: []atlasSchema.Change{&atlasSchema.RenameColumn{From: from, To: &to}},
		})
	}

	for _, c := range changes.RenameTables {
		table, ok := current.Table(c.From)
		if changes.Undo || !ok && changes.Resumed {
			if _, ok := current.Table(c.To); ok {
				continue
			}
		}
		if !ok && changes.Undo {
			continue
		}
		if !ok {
			return nil, fmt.Errorf("table %s not found", c.From)
		}

		plan = append(plan, &atlasSchema.RenameTable{
			From: table,
			To:   cloneMigrateTableWithNewName(table, c.To),
		})
	}

	if len(plan) == 0 {
		return nil, nil
	}

	// The schema has the name of the database, which must not be part of the
	// migration files.
	return migrateDriver.PlanChanges(ctx, "renames", plan, func(options *atlasMigrate.PlanOptions) {
		options.SchemaQualifier = new(string)
	})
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
