package entdbadapter

import (
	"context"
	"slices"
	"strings"

	atlasMigrate "ariga.io/atlas/sql/migrate"
	atlasSchema "ariga.io/atlas/sql/schema"
	"entgo.io/ent/dialect"
	entSql "entgo.io/ent/dialect/sql"
	entSchema "entgo.io/ent/dialect/sql/schema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/utils"
)

// renameGroup are renames of tables, or of columns of one table, that use the names of each
// other: a chain or a circle. They are done in this order and undone in the opposite one.
type renameGroup struct {
	items   []*db.RenameItem
	done    int      // how many of them are in the database
	created []string // old names that exist again, although all renames are done
	missing bool     // a name is neither the old one nor the new one
	unclear bool     // the database cannot tell what was done
	mixed   bool     // it can have content that was written after the renames with the old names
}

// find decides from the names in the database what was done. After every rename there are
// other names, only a circle has the same ones at its begin and at its end. If a name was used
// again, it needs to be known that all renames are done.
func (g *renameGroup) find(renamed bool, exists func(name string) bool) {
	names, before := []string{}, 0 // the first ones are from before the renames
	for _, item := range g.items {
		if !slices.Contains(names, item.From) {
			names = slices.Insert(names, before, item.From)
			before++
		}
		if !slices.Contains(names, item.To) {
			names = append(names, item.To)
		}
	}
	found := utils.Filter(names, exists)

	now, possible := slices.Clone(names[:before]), []int{}
	for i := 0; ; i++ {
		if len(now) == len(found) && !slices.ContainsFunc(now, func(name string) bool { return !slices.Contains(found, name) }) {
			possible = append(possible, i)
		}
		if i == len(g.items) {
			break
		}
		if at := slices.Index(now, g.items[i].From); at >= 0 {
			now[at] = g.items[i].To
		}
	}

	switch {
	case renamed && !slices.ContainsFunc(now, func(name string) bool { return !exists(name) }):
		g.done = len(g.items)
		g.created = utils.Filter(found, func(name string) bool { return !slices.Contains(now, name) })
	case len(possible) == 1:
		g.done = possible[0]
	case len(found) < before:
		g.missing = true
	default:
		g.unclear = true
	}
}

func (g *renameGroup) isTable() bool { return g.items[0].Type == "table" }

// groupRenames keeps the order of the renames.
func groupRenames(items []*db.RenameItem) []*renameGroup {
	groups := []*renameGroup{}
	for _, item := range items {
		group := &renameGroup{}
		groups = slices.DeleteFunc(groups, func(other *renameGroup) bool {
			connected := slices.ContainsFunc(other.items, func(before *db.RenameItem) bool {
				return before.Type == item.Type && before.SchemaNamespace == item.SchemaNamespace &&
					(before.From == item.From || before.From == item.To || before.To == item.From || before.To == item.To)
			})
			if connected {
				group.items = append(group.items, other.items...)
			}
			return connected
		})
		group.items = append(group.items, item)
		slices.SortStableFunc(group.items, func(a, b *db.RenameItem) int { return slices.Index(items, a) - slices.Index(items, b) })
		groups = append(groups, group)
	}

	return groups
}

// renameReader reads what an earlier migration has left.
type renameReader struct {
	ctx     context.Context
	managed *managedObjects
	anyCase bool // the server finds a table by its name in any case
	tables  map[string]*atlasSchema.Table
	wanted  []*entSchema.Table // the ones of the new schemas, nil if the renames are undone
}

// read returns the groups with what was done of them.
func (r *renameReader) read(state db.RenameState) ([]*renameGroup, error) {
	if err := r.readCase(); err != nil {
		return nil, err
	}
	// Where Notes and notes are the same table, such a rename changes nothing.
	items := utils.Filter(state.Planned, func(item *db.RenameItem) bool {
		return item.Type != "table" || r.key(item.From) != r.key(item.To)
	})
	if err := r.inspect(items); err != nil {
		return nil, err
	}

	groups := groupRenames(items)
	tables := utils.Filter(groups, func(g *renameGroup) bool { return g.isTable() })
	for _, g := range tables {
		g.find(state.Renamed, func(name string) bool { return r.table(name) != nil })
		if err := r.checkCreated(g, nil); err != nil {
			return nil, err
		}
	}
	for _, g := range groups {
		if g.isTable() {
			continue
		}
		name, unclear := nameNow(tables, g.items[0].SchemaNamespace)
		table := r.table(name)
		if unclear || table == nil {
			g.unclear = unclear // Without a table, there is no column to undo.
			continue
		}
		g.find(state.Renamed, func(name string) bool {
			_, ok := table.Column(name)
			return ok
		})
		if err := r.checkCreated(g, table); err != nil {
			return nil, err
		}
	}

	return groups, nil
}

// nameNow returns the name that the renames have given to a table until now.
func nameNow(tables []*renameGroup, name string) (now string, unclear bool) {
	now = name
	for _, g := range tables {
		for i, item := range g.items {
			unclear = unclear || g.unclear && (item.From == name || item.To == name)
			if i < g.done && item.From == now {
				now = item.To
			}
		}
	}

	return now, unclear
}

// checkCreated looks at the old names that exist again. If it was not the change that wants
// them, another version of the app has used them, or somebody else. It is only clear which one
// has the content if the created one is empty.
func (r *renameReader) checkCreated(g *renameGroup, table *atlasSchema.Table) error {
	for _, name := range g.created {
		created, column := table, (*atlasSchema.Column)(nil)
		if table == nil {
			created = r.table(name)
		} else {
			column, _ = table.Column(name)
		}
		empty, err := r.isEmpty(created, column)
		if err != nil {
			return err
		}
		wanted := slices.ContainsFunc(r.wanted, func(wanted *entSchema.Table) bool {
			return r.key(wanted.Name) == r.key(created.Name) && (column == nil || wanted.HasColumn(name))
		})
		g.mixed = g.mixed || !empty || !wanted
		g.unclear = g.unclear || !empty && !wanted
	}

	return nil
}

// readCase asks MySQL whether Notes and notes are the same table.
func (r *renameReader) readCase() error {
	if r.managed.driver.Dialect() != dialect.MySQL {
		return nil
	}
	rows := &entSql.Rows{}
	if err := r.managed.driver.Query(r.ctx, "SELECT @@lower_case_table_names", []any{}, rows); err != nil {
		return err
	}
	defer rows.Close()
	mode, err := entSql.ScanInt(rows)
	r.anyCase = mode != 0

	return err
}

func (r *renameReader) key(name string) string {
	return utils.If(r.anyCase, strings.ToLower(name), name)
}

func (r *renameReader) inspect(items []*db.RenameItem) error {
	names := []string{}
	for _, item := range items {
		for _, name := range utils.If(item.Type == "table", []string{item.From, item.To}, []string{item.SchemaNamespace}) {
			names = append(names, name, r.key(name))
		}
	}
	r.tables = map[string]*atlasSchema.Table{}
	if len(names) == 0 {
		return nil
	}
	current, err := inspectTables(r.ctx, r.managed.atlas, names)
	if err != nil {
		return err
	}
	for _, table := range current.Tables {
		r.tables[r.key(table.Name)] = table
	}

	return nil
}

// inspectTables returns the tables with these names. MariaDB only finds one of two names that
// differ in case if both are in one query.
func inspectTables(ctx context.Context, driver atlasMigrate.Driver, names []string) (*atlasSchema.Schema, error) {
	query, other := []string{}, []string{}
	for _, name := range utils.Unique(names) {
		if slices.ContainsFunc(query, func(first string) bool { return strings.EqualFold(first, name) }) {
			other = append(other, name)
		} else {
			query = append(query, name)
		}
	}
	found, err := driver.InspectSchema(ctx, "", &atlasSchema.InspectOptions{Tables: query})
	if err != nil || len(other) == 0 {
		return found, err
	}
	rest, err := inspectTables(ctx, driver, other)
	if err != nil {
		return nil, err
	}
	for _, table := range rest.Tables {
		if _, ok := found.Table(table.Name); !ok {
			found.Tables = append(found.Tables, table)
		}
	}

	return found, nil
}

func (r *renameReader) table(name string) *atlasSchema.Table { return r.tables[r.key(name)] }

// isEmpty reports whether a table has no records, or a column only what the database has
// filled in when the column was added.
func (r *renameReader) isEmpty(table *atlasSchema.Table, column *atlasSchema.Column) (bool, error) {
	dialectName := r.managed.driver.Dialect()
	builder := entSql.Dialect(dialectName)
	query := builder.Select().AppendSelectExpr(entSql.Expr("1")).From(builder.Table(table.Name)).Limit(1)
	if column != nil {
		query.Where(entSql.P(func(b *entSql.Builder) {
			b.Ident(column.Name).WriteString(" IS NOT NULL")
			if dialectName != dialect.MySQL {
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
	if err := r.managed.driver.Query(r.ctx, text, args, rows); err != nil {
		return false, err
	}
	defer rows.Close()
	found := rows.Next()

	return !found, rows.Err()
}
