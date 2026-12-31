package entdbadapter

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	atlasMigrate "ariga.io/atlas/sql/migrate"
	"ariga.io/atlas/sql/mysql"
	"ariga.io/atlas/sql/postgres"
	atlasSchema "ariga.io/atlas/sql/schema"
	"ariga.io/atlas/sql/sqlite"
	"entgo.io/ent/dialect"
	dialectSql "entgo.io/ent/dialect/sql"
	entSchema "entgo.io/ent/dialect/sql/schema"
	"github.com/fastschema/fastschema/db"
)

const managedTable = db.ManagedObjectsTable

type managedKind string

const (
	managedIndex      managedKind = "index"
	managedForeignKey managedKind = "fk"
	managedColumn     managedKind = "column"
)

type managedKey struct {
	table string
	kind  managedKind
	name  string
}

// managedObjects are the rows of managedTable. The definition of a column is
// the type that its field declared, which is not always the type it has: a type
// that was changed by hand stays until the field declares another one.
type managedObjects struct {
	config *db.Config
	driver dialect.Driver
	atlas  atlasMigrate.Driver

	// withoutForeignKeys is set if the migration ignores foreign keys.
	withoutForeignKeys bool

	exists bool // the table exists
	broken bool // the table cannot be read, so nothing is known or saved
	stored map[managedKey]string
	rows   map[managedKey]string

	// hasVersions reports whether the schema of a table has versions.
	hasVersions func(table string) bool

	// ignored are tables that get another name with the changes that the diff finds.
	ignored []string

	// Set by the diff of a migration.
	declared map[managedKey]string
	existing map[managedKey]bool // before the migration
	changed  map[managedKey]bool // dropped, or the type is changed
	created  []string            // tables, and columns as "table.column"
	removed  []managedKey        // columns that have lost their field in this migration
}

// loadManagedObjects does not fail if the table is not available: the app may use
// a role that cannot create it. The migration then drops nothing.
func loadManagedObjects(
	ctx context.Context,
	config *db.Config,
	driver dialect.Driver,
	atlasDriver atlasMigrate.Driver,
	withoutForeignKeys bool,
) *managedObjects {
	m := &managedObjects{
		config:             config,
		driver:             driver,
		atlas:              atlasDriver,
		withoutForeignKeys: withoutForeignKeys,
		stored:             map[managedKey]string{},
		declared:           map[managedKey]string{},
		existing:           map[managedKey]bool{},
		changed:            map[managedKey]bool{},
	}

	if err := m.read(ctx); err == nil {
		m.exists = true
	} else if m.exists, m.broken = m.checkTable(ctx); m.broken {
		m.warnf("the migration keeps everything that the schemas do not declare: cannot read %s: %v", managedTable, err)
		m.stored = map[managedKey]string{}
	}
	m.rows = maps.Clone(m.stored)
	m.useStoredNames()

	return m
}

// useStoredNames is for the rows of older versions, which had the names of the schemas.
func (m *managedObjects) useStoredNames() {
	for key, definition := range m.stored {
		stored := key
		stored.table = StoredName(m.driver.Dialect(), key.table)
		if key.kind != managedForeignKey {
			stored.name = StoredName(m.driver.Dialect(), key.name)
		}
		if stored == key {
			continue
		}
		delete(m.rows, key)
		if _, ok := m.rows[stored]; !ok {
			m.rows[stored] = definition
		}
	}
}

func (m *managedObjects) read(ctx context.Context) error {
	query, args := dialectSql.Dialect(m.driver.Dialect()).
		Select("table_name", "kind", "name", "definition").
		From(dialectSql.Table(managedTable)).
		Query()
	rows := &dialectSql.Rows{}
	if err := m.driver.Query(ctx, query, args, rows); err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var key managedKey
		var definition string
		if err := rows.Scan(&key.table, &key.kind, &key.name, &definition); err != nil {
			return err
		}
		m.stored[key] = definition
	}

	return rows.Err()
}

// checkTable tells a missing table from one that cannot be read.
func (m *managedObjects) checkTable(ctx context.Context) (exists, broken bool) {
	current, err := m.atlas.InspectSchema(ctx, "", &atlasSchema.InspectOptions{Tables: []string{managedTable}})
	if err != nil {
		return false, true
	}
	_, exists = current.Table(managedTable)
	return exists, exists
}

// forget removes what is known about tables, because others get their names.
func (m *managedObjects) forget(tables []string) {
	maps.DeleteFunc(m.rows, func(key managedKey, _ string) bool { return slices.Contains(tables, key.table) })
}

// setAsideColumns gives the removed columns the names that they have got, and keeps them for
// the changes of the tables.
func (m *managedObjects) setAsideColumns(changes *db.Changes, done []*db.RenameItem) {
	changes.RenameFields = slices.DeleteFunc(changes.RenameFields, func(c *db.RenameItem) bool {
		return slices.Contains(changes.RemovedColumns, c)
	})
	for _, c := range changes.RemovedColumns {
		table, name := c.SchemaNamespace, c.From
		for _, item := range done {
			if item.Type == "column" && item.From == c.From && item.SchemaNamespace == table {
				changes.RenameFields, name = slices.Insert(changes.RenameFields, 0, item), item.To
			}
		}
		for _, rename := range changes.RenameTables {
			if rename.From == c.SchemaNamespace {
				table = rename.To
			}
		}
		m.removed = append(m.removed, managedKey{table, managedColumn, name})
	}
}

func nullable(column *atlasSchema.Column) *atlasSchema.Column {
	optional, columnType := *column, *column.Type
	columnType.Null = true
	optional.Type = &columnType

	return &optional
}

// rename follows the renames of a migration. The rows are saved at its end. If that may have
// been done already, a row that has the new name stays.
func (m *managedObjects) rename(changes *db.Changes, saved bool) {
	move := func(isOld, isNew func(managedKey) bool, change func(*managedKey)) {
		moved := map[managedKey]string{}
		for key, definition := range m.rows {
			if saved && isNew(key) {
				return
			}
			if isOld(key) {
				change(&key)
				moved[key] = definition
			}
		}
		maps.DeleteFunc(m.rows, func(key managedKey, _ string) bool { return isOld(key) })
		maps.Copy(m.rows, moved)
	}

	for _, c := range changes.RenameFields {
		is := func(name string) func(managedKey) bool {
			return func(key managedKey) bool { return key == managedKey{c.SchemaNamespace, managedColumn, name} }
		}
		move(is(c.From), is(c.To), func(key *managedKey) { key.name = c.To })
	}
	for _, c := range changes.RenameTables {
		is := func(name string) func(managedKey) bool {
			return func(key managedKey) bool { return key.table == name }
		}
		move(is(c.From), is(c.To), func(key *managedKey) { key.table = c.To })
	}
}

// diff keeps what is not managed. It is added to the desired state instead of
// removed from the changes, because SQLite creates a table again from the desired
// state to change it.
func (m *managedObjects) diff(ctx context.Context) entSchema.DiffHook {
	return func(next entSchema.Differ) entSchema.Differ {
		return entSchema.DiffFunc(func(current, desired *atlasSchema.Schema) ([]atlasSchema.Change, error) {
			current.Tables = slices.DeleteFunc(current.Tables, func(table *atlasSchema.Table) bool {
				return slices.Contains(m.ignored, table.Name)
			})
			if m.driver.Dialect() == dialect.Postgres {
				if err := cutIndexNames(desired.Tables); err != nil {
					return nil, err
				}
			}
			m.collect(current, desired)

			// The columns of removed fields are never dropped.
			for _, to := range desired.Tables {
				from, ok := m.currentTable(current, to.Name)
				if !ok {
					continue
				}
				for _, column := range from.Columns {
					if _, ok := to.Column(column.Name); !ok {
						if column.Default == nil && slices.Contains(m.removed, managedKey{to.Name, managedColumn, column.Name}) {
							column = nullable(column)
						}
						to.Columns = append(to.Columns, column)
					}
				}
			}

			if !m.config.MigrationDropUnmanaged {
				changes, err := next.Diff(current, desired)
				if err != nil {
					return nil, err
				}
				for _, change := range changes {
					if modify, ok := change.(*atlasSchema.ModifyTable); ok {
						m.keep(ctx, current, modify)
					}
				}
			}

			changes, err := next.Diff(current, desired)
			if err != nil {
				return nil, err
			}

			m.created = nil
			for _, change := range changes {
				if add, ok := change.(*atlasSchema.AddTable); ok {
					m.created = append(m.created, add.T.Name)
				}
				modify, ok := change.(*atlasSchema.ModifyTable)
				if !ok {
					continue
				}
				m.collectChanges(modify)
				m.freeKeyNames(current, modify)
				if from, ok := m.currentTable(current, modify.T.Name); ok && m.withoutForeignKeys {
					modify.T.ForeignKeys = from.ForeignKeys
				}
			}

			return changes, nil
		})
	}
}

// freeKeyNames renames the indexes that MySQL has created for the foreign keys of columns that
// are set aside. For a new key, it creates another one with the same name.
func (m *managedObjects) freeKeyNames(current *atlasSchema.Schema, modify *atlasSchema.ModifyTable) {
	from, ok := m.currentTable(current, modify.T.Name)
	if !ok || m.driver.Dialect() != dialect.MySQL {
		return
	}
	for _, change := range slices.Clone(modify.Changes) {
		add, ok := change.(*atlasSchema.AddForeignKey)
		if !ok {
			continue
		}
		index, ok := from.Index(add.F.Symbol)
		if !ok || index.Parts[0].C == nil || index.Parts[0].C.Name == add.F.Columns[0].Name ||
			m.changed[managedKey{modify.T.Name, managedIndex, index.Name}] {
			continue
		}
		aside := *index
		aside.Name = unusedName(index.Name, "_old_", func(name string) bool { _, ok := from.Index(name); return ok })
		modify.Changes = slices.Insert(modify.Changes, 0, atlasSchema.Change(&atlasSchema.RenameIndex{From: index, To: &aside}))
	}
}

// currentTable also finds the table if MySQL stores its name in lower case.
func (m *managedObjects) currentTable(current *atlasSchema.Schema, name string) (*atlasSchema.Table, bool) {
	if table, ok := current.Table(name); ok {
		return table, true
	}
	if m.driver.Dialect() == dialect.MySQL {
		return current.Table(strings.ToLower(name))
	}
	return nil, false
}

func (m *managedObjects) collect(current, desired *atlasSchema.Schema) {
	for _, to := range desired.Tables {
		for _, index := range to.Indexes {
			m.declared[managedKey{to.Name, managedIndex, index.Name}] = ""
		}
		if !m.withoutForeignKeys {
			for _, key := range to.ForeignKeys {
				m.declared[managedKey{to.Name, managedForeignKey, key.Symbol}] = ""
			}
		}
		for _, column := range to.Columns {
			m.declared[managedKey{to.Name, managedColumn, column.Name}] = m.columnDefinition(column)
		}

		from, ok := m.currentTable(current, to.Name)
		if !ok {
			continue
		}
		for _, index := range from.Indexes {
			m.existing[managedKey{to.Name, managedIndex, index.Name}] = true
		}
		for _, key := range from.ForeignKeys {
			m.existing[managedKey{to.Name, managedForeignKey, key.Symbol}] = true
		}
		for _, column := range from.Columns {
			m.existing[managedKey{to.Name, managedColumn, column.Name}] = true
		}
	}
}

func (m *managedObjects) collectChanges(modify *atlasSchema.ModifyTable) {
	for _, change := range modify.Changes {
		switch change := change.(type) {
		case *atlasSchema.AddColumn:
			m.created = append(m.created, modify.T.Name+"."+change.C.Name)
		case *atlasSchema.DropIndex:
			m.changed[managedKey{modify.T.Name, managedIndex, change.I.Name}] = true
		case *atlasSchema.DropForeignKey:
			m.changed[managedKey{modify.T.Name, managedForeignKey, change.F.Symbol}] = true
		case *atlasSchema.ModifyColumn:
			if changesType(change) {
				m.changed[managedKey{modify.T.Name, managedColumn, change.To.Name}] = true
			}
		}
	}
}

// changesType reports if the values of the column are stored in another way.
func changesType(change *atlasSchema.ModifyColumn) bool {
	return change.Change.Is(atlasSchema.ChangeType) ||
		change.Change.Is(atlasSchema.ChangeCharset) ||
		change.Change.Is(atlasSchema.ChangeCollate)
}

// columnDefinition is the declared type of the column.
func (m *managedObjects) columnDefinition(column *atlasSchema.Column) string {
	format := map[string]func(atlasSchema.Type) (string, error){
		dialect.MySQL:    mysql.FormatType,
		dialect.Postgres: postgres.FormatType,
		dialect.SQLite:   sqlite.FormatType,
	}[m.driver.Dialect()]

	definition, err := format(column.Type.Type)
	if err != nil {
		definition = column.Type.Raw
	}
	for _, attr := range column.Attrs {
		if collation, ok := attr.(*atlasSchema.Collation); ok {
			definition += " collate " + collation.V
		}
	}

	return definition
}

// keep adds what the changes would remove without being managed to the table.
func (m *managedObjects) keep(ctx context.Context, current *atlasSchema.Schema, modify *atlasSchema.ModifyTable) {
	to := modify.T
	from, ok := m.currentTable(current, to.Name)
	if !ok {
		return
	}

	// What is found the first time may be left over from an older version.
	// Later, only a new field for an existing column is worth a warning.
	known := false
	for key := range m.rows {
		known = known || key.table == to.Name
	}
	managed := func(kind managedKind, name string) bool {
		_, ok := m.rows[managedKey{to.Name, kind, name}]
		return ok
	}
	report := func(what, name string, change atlasSchema.Change) {
		if !known {
			m.warnf("%s %s of table %s is not declared by the schemas and is kept%s", what, name, to.Name,
				m.statement(ctx, "To drop it", from, change))
		}
	}

	for _, change := range modify.Changes {
		switch change := change.(type) {
		case *atlasSchema.DropIndex:
			// MySQL creates an index with the name of the foreign key.
			if managed(managedIndex, change.I.Name) || managed(managedForeignKey, change.I.Name) {
				continue
			}
			report("index", change.I.Name, change)
			index := *change.I
			index.Table = to
			index.Parts = make([]*atlasSchema.IndexPart, len(change.I.Parts))
			for i, part := range change.I.Parts {
				copied := *part
				if part.C != nil {
					copied.C = columnOf(to, part.C)
				}
				index.Parts[i] = &copied
			}
			to.Indexes = append(to.Indexes, &index)
		case *atlasSchema.DropForeignKey:
			if managed(managedForeignKey, change.F.Symbol) {
				continue
			}
			report("foreign key", change.F.Symbol, change)
			key := *change.F
			key.Table = to
			key.Columns = make([]*atlasSchema.Column, len(change.F.Columns))
			for i, column := range change.F.Columns {
				key.Columns[i] = columnOf(to, column)
			}
			to.ForeignKeys = append(to.ForeignKeys, &key)
		case *atlasSchema.DropCheck:
			// The schemas have no checks, so none is managed.
			report("check", change.C.Name, change)
			to.Attrs = append(to.Attrs, change.C)
		case *atlasSchema.ModifyColumn:
			if changesType(change) {
				m.keepType(ctx, from, to, change)
			}
		}
	}
}

func (m *managedObjects) keepType(ctx context.Context, from, to *atlasSchema.Table, change *atlasSchema.ModifyColumn) {
	key := managedKey{to.Name, managedColumn, change.To.Name}
	definition, known := m.rows[key]
	if known && definition != m.declared[key] {
		return
	}

	if !known {
		m.warnf("column %s of table %s has the type %s instead of %s and is kept%s", change.To.Name, to.Name,
			m.columnDefinition(change.From), m.declared[key], m.statement(ctx, "To change it", from, change))
	}

	columnType := *change.From.Type
	columnType.Null = change.To.Type.Null
	change.To.Type = &columnType

	attrs := []atlasSchema.Attr{}
	for _, attr := range change.To.Attrs {
		if !isCharset(attr) {
			attrs = append(attrs, attr)
		}
	}
	for _, attr := range change.From.Attrs {
		if isCharset(attr) {
			attrs = append(attrs, attr)
		}
	}
	change.To.Attrs = attrs
}

func isCharset(attr atlasSchema.Attr) bool {
	switch attr.(type) {
	case *atlasSchema.Charset, *atlasSchema.Collation:
		return true
	}
	return false
}

func columnOf(table *atlasSchema.Table, column *atlasSchema.Column) *atlasSchema.Column {
	if found, ok := table.Column(column.Name); ok {
		return found
	}
	return column
}

// statement returns the end of a warning with the statement for the change, or
// nothing if it takes more than one.
func (m *managedObjects) statement(
	ctx context.Context,
	purpose string,
	table *atlasSchema.Table,
	change atlasSchema.Change,
) string {
	plan, err := m.atlas.PlanChanges(ctx, "", []atlasSchema.Change{
		&atlasSchema.ModifyTable{T: table, Changes: []atlasSchema.Change{change}},
	}, func(options *atlasMigrate.PlanOptions) { options.SchemaQualifier = new(string) })
	if err != nil || len(plan.Changes) != 1 {
		return ""
	}
	return fmt.Sprintf(". %s, run: %s", purpose, plan.Changes[0].Cmd)
}

// save records the result of the diff. If its changes are only written to a file,
// applied is false: what they change stays as it was recorded.
//
// The migration is already done, so an error is only logged. The next migration
// then keeps what this one created.
func (m *managedObjects) save(ctx context.Context, applied bool) {
	if m.broken {
		return
	}

	tables := map[string]bool{}
	for key := range m.declared {
		tables[key.table] = true
	}
	for key := range m.rows {
		if _, declared := m.declared[key]; declared || !tables[key.table] {
			continue
		}
		// The column of a removed field stays, its type is needed if the field
		// is added again.
		if !m.existing[key] || applied && m.changed[key] {
			delete(m.rows, key)
		}
	}
	for key, definition := range m.declared {
		if _, known := m.rows[key]; known && !applied && m.changed[key] {
			continue
		}
		m.rows[key] = definition
	}

	if maps.Equal(m.rows, m.stored) {
		return
	}
	if err := m.write(ctx); err != nil {
		m.warnf("the next migration keeps what this one created: cannot write %s: %v", managedTable, err)
	}
}

func (m *managedObjects) write(ctx context.Context) error {
	if !m.exists {
		statement := "CREATE TABLE IF NOT EXISTS " + managedTable + ` (
			table_name varchar(191) NOT NULL,
			kind varchar(16) NOT NULL,
			name varchar(191) NOT NULL,
			definition text NOT NULL,
			PRIMARY KEY (table_name, kind, name)
		)`
		if m.driver.Dialect() == dialect.MySQL {
			statement += " CHARACTER SET utf8mb4 COLLATE utf8mb4_bin"
		}
		if err := m.driver.Exec(ctx, statement, []any{}, nil); err != nil {
			return err
		}
	}

	tx, err := m.driver.Tx(ctx)
	if err != nil {
		return err
	}
	if err := m.writeRows(ctx, tx); err != nil {
		return errors.Join(err, tx.Rollback())
	}

	return tx.Commit()
}

func (m *managedObjects) writeRows(ctx context.Context, tx dialect.Tx) error {
	builder := dialectSql.Dialect(m.driver.Dialect())
	for key := range m.stored {
		if _, ok := m.rows[key]; ok {
			continue
		}
		query, args := builder.Delete(managedTable).Where(dialectSql.And(
			dialectSql.EQ("table_name", key.table),
			dialectSql.EQ("kind", string(key.kind)),
			dialectSql.EQ("name", key.name),
		)).Query()
		if err := tx.Exec(ctx, query, args, nil); err != nil {
			return err
		}
	}

	const batchSize = 200
	insert, count := (*dialectSql.InsertBuilder)(nil), 0
	flush := func() error {
		if count == 0 {
			return nil
		}
		// Another instance may have started at the same time.
		query, args := insert.OnConflict(
			dialectSql.ConflictColumns("table_name", "kind", "name"),
			dialectSql.ResolveWithNewValues(),
		).Query()
		count = 0
		return tx.Exec(ctx, query, args, nil)
	}
	for key, definition := range m.rows {
		if stored, ok := m.stored[key]; ok && stored == definition {
			continue
		}
		if count == 0 {
			insert = builder.Insert(managedTable).Columns("table_name", "kind", "name", "definition")
		}
		insert.Values(key.table, string(key.kind), key.name, definition)
		if count++; count == batchSize {
			if err := flush(); err != nil {
				return err
			}
		}
	}

	return flush()
}

func (m *managedObjects) warnf(format string, args ...any) {
	if m.config.Logger != nil {
		m.config.Logger.Warn("migration: " + fmt.Sprintf(format, args...))
	}
}
