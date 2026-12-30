package entdbadapter

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	atlasMigrate "ariga.io/atlas/sql/migrate"
	atlasSchema "ariga.io/atlas/sql/schema"
	"entgo.io/ent/dialect"
	entSql "entgo.io/ent/dialect/sql"
	entSchema "entgo.io/ent/dialect/sql/schema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/require"
)

// This file goes through all states that a change with renames can leave. The code of the
// migration runs with a small database in memory. From each state, everything that can happen
// next is done, with a failure at every step, until there are no new states. So there are also
// failures during the undo, and during the undo of that.

// content has the tables with their columns, and what the columns contain. "" is empty.
type content map[string]map[string]string

func (c content) clone() content {
	copied := content{}
	for name, columns := range c {
		copied[name] = maps.Clone(columns)
	}
	return copied
}

func (c content) String() string {
	parts := []string{}
	for _, table := range slices.Sorted(maps.Keys(c)) {
		for _, column := range slices.Sorted(maps.Keys(c[table])) {
			parts = append(parts, table+"."+column+"="+c[table][column])
		}
	}
	return strings.Join(parts, " ")
}

func (c content) exec(statement string) error {
	part := strings.Split(statement, "|")
	table := c[part[1]]
	switch part[0] {
	case "rename table":
		if table == nil || c[part[2]] != nil {
			return errors.New("no such table, or it exists")
		}
		c[part[2]] = table
		delete(c, part[1])
	case "rename column":
		value, ok := table[part[2]]
		if _, exists := table[part[3]]; !ok || exists {
			return errors.New("no such column, or it exists")
		}
		table[part[3]] = value
		delete(table, part[2])
	case "add table":
		c[part[1]] = map[string]string{}
	case "add column":
		table[part[2]] = ""
	default:
		return errors.New("unknown statement")
	}
	return nil
}

// PostgreSQL cuts the names.
func (c content) execWithShortNames(statement string) error {
	part := strings.Split(statement, "|")
	for i := range part {
		part[i] = part[i][:min(len(part[i]), maxNameLength)]
	}
	_, exists := c[part[1]]
	if part[0] == "add column" {
		_, exists = c[part[1]][part[2]]
	}
	if exists && strings.HasPrefix(part[0], "add") {
		return errors.New("it exists")
	}
	return c.exec(strings.Join(part, "|"))
}

type fault int

const (
	refused     fault = iota // not executed
	executed                 // the connection is lost before the answer
	killed                   // the process, after the statement
	notExecuted              // the connection is lost before the statement
	contextEnds              // after the statement
	faults
)

var errKilled = errors.New("killed")

// run is a migration with its faults.
type run struct {
	world  *world
	faults map[int]fault // by the number of the step
	steps  int
	cancel context.CancelFunc
	dead   bool      // the connection
	open   *memoryTx // it was given up, but not rolled back
}

// step does something in the database or the store with the next fault.
func (r *run) step(ctx context.Context, do func() error) error {
	found, ok := r.faults[r.steps]
	r.steps++
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !ok {
		return do()
	}
	switch found {
	case contextEnds:
		defer r.cancel()
		return do()
	case killed:
		_ = do()
		panic(errKilled)
	case executed:
		_ = do()
	}
	return fmt.Errorf("fault %d", found)
}

// query is a step of the connection.
func (r *run) query(ctx context.Context, do func() error) error {
	if r.dead {
		return errors.New("the connection is lost")
	}
	found, ok := r.faults[r.steps]
	r.dead = ok && (found == notExecuted || found == executed)
	return r.step(ctx, do)
}

// memoryDriver is a server. MySQL commits every statement at once.
type memoryDriver struct {
	dialect.Driver
	*run
}

func (d memoryDriver) Dialect() string { return d.world.dialect }

var quoted = regexp.MustCompile("[`\"]([^`\"]+)[`\"]")

func (d memoryDriver) Query(ctx context.Context, query string, args, v any) error {
	return d.query(ctx, func() error {
		rows := &memoryRows{}
		v.(*entSql.Rows).ColumnScanner = rows
		values, _ := args.([]any)
		if strings.Contains(query, "lower_case_table_names") || slices.Contains(values, any(fs.BackupTable)) {
			rows.left = 1 // The value is 0. No table for backups exists.
			return nil
		}
		if d.world.histories != nil && rows.find(query, args, d.world.histories) {
			return nil
		}
		names := quoted.FindAllStringSubmatch(query, 2)
		if len(names) == 0 {
			return nil // SELECT 1
		}
		table := d.world.tables[names[0][1]]
		for column, value := range table {
			if value != "" && (len(names) == 1 || names[1][1] == column) {
				rows.left = 1
			}
		}
		return nil
	})
}

type memoryRows struct {
	entSql.ColumnScanner
	left  int
	count int // the value, if it is scanned as a number
}

func (r *memoryRows) Next() bool { r.left--; return r.left >= 0 }
func (r *memoryRows) Scan(v ...any) error {
	if number, ok := v[0].(*int); ok {
		*number = r.count
	}
	return nil
}
func (r *memoryRows) Columns() ([]string, error) { return []string{"value"}, nil }
func (r *memoryRows) Close() error               { return nil }
func (r *memoryRows) Err() error                 { return nil }

func (d memoryDriver) Tx(ctx context.Context) (dialect.Tx, error) {
	if ctx.Err() != nil || d.dead {
		return nil, errors.New("no transaction")
	}
	return beginTx(ctx, func(ctx context.Context) (dialect.Tx, error) {
		tables := d.world.tables.clone()
		if d.open != nil {
			tables = d.open.tables // PostgreSQL has only a warning for this BEGIN.
		}
		found := maps.Clone(d.world.histories)
		if d.open != nil {
			found = d.open.histories
		}
		return &memoryTx{memoryDriver: d, ctx: ctx, tables: tables, histories: found}, nil
	})
}

type memoryTx struct {
	memoryDriver
	ctx       context.Context
	tables    content
	histories histories
}

func (tx *memoryTx) Exec(ctx context.Context, statement string, _, _ any) error {
	return tx.query(ctx, func() error {
		if ok, err := tx.histories.exec(statement); ok {
			return err
		}
		if tx.Dialect() == dialect.MySQL {
			tx.world.histories = maps.Clone(tx.histories) // This statement commits the ones before it.
			return tx.world.tables.exec(statement)
		}
		return tx.tables.execWithShortNames(statement)
	})
}

// Commit does nothing if the context has ended, as in database/sql. The rollback comes later.
func (tx *memoryTx) Commit() error {
	if tx.ctx.Err() != nil && tx.Dialect() != dialect.MySQL {
		tx.open = tx
	}
	return tx.query(tx.ctx, func() error {
		tx.world.histories = maps.Clone(tx.histories)
		if tx.Dialect() != dialect.MySQL {
			tx.world.tables = tx.tables
		}
		return nil
	})
}

func (tx *memoryTx) Rollback() error {
	if tx.ctx.Err() != nil || tx.dead {
		return sql.ErrTxDone
	}
	return nil
}

// memoryAtlas knows the statements of the renames.
type memoryAtlas struct {
	atlasMigrate.Driver
	memoryDriver
}

func (a memoryAtlas) InspectSchema(ctx context.Context, _ string, options *atlasSchema.InspectOptions) (*atlasSchema.Schema, error) {
	found := &atlasSchema.Schema{}
	return found, a.query(ctx, func() error {
		for _, name := range slices.Sorted(maps.Keys(a.world.tables)) {
			// MariaDB only looks for the first one of names that differ in case.
			first := slices.IndexFunc(options.Tables, func(other string) bool {
				return other == name || a.world.server == "mariadb" && strings.EqualFold(other, name)
			})
			if first < 0 || options.Tables[first] != name {
				continue
			}
			table := &atlasSchema.Table{Name: name}
			for _, column := range slices.Sorted(maps.Keys(a.world.tables[name])) {
				table.Columns = append(table.Columns, &atlasSchema.Column{Name: column, Type: &atlasSchema.ColumnType{Null: true}})
			}
			found.Tables = append(found.Tables, table)
		}
		return nil
	})
}

func (a memoryAtlas) PlanChanges(
	_ context.Context, _ string, changes []atlasSchema.Change, _ ...atlasMigrate.PlanOption,
) (*atlasMigrate.Plan, error) {
	plan := &atlasMigrate.Plan{}
	for _, change := range changes {
		for _, item := range renamesOf([]atlasSchema.Change{change}) {
			text := func(from, to string) string {
				if item.Type == "table" {
					return "rename table|" + from + "|" + to
				}
				return "rename column|" + item.SchemaNamespace + "|" + from + "|" + to
			}
			plan.Changes = append(plan.Changes, &atlasMigrate.Change{
				Cmd: text(item.From, item.To), Reverse: text(item.To, item.From), Source: change,
			})
		}
	}
	return plan, nil
}

// changeCase is a change of the schemas.
type changeCase struct {
	name     string
	changes  db.Changes
	old      map[string][]string // the columns of the tables
	left     []string            // columns of n without a field
	new      map[string][]string
	newNames map[string]string // of the columns, with their tables
	circle   bool
	tooLong  bool // PostgreSQL cannot create it, because it exists with a shorter name
	reuse    bool // of old names
}

// world is a state: the database, the row of the change and the process.
type world struct {
	server  string // mysql, mariadb or postgres
	dialect string
	tables  content
	// histories is nil if the database has no table for versions.
	histories histories

	row     db.RenameState
	ended   bool   // the row is not pending anymore
	process string // stopped, changing, interrupted, abandoned, old or new: the last two use these schemas
	memory  db.RenameState

	rough bool // a process or a connection has ended, or the store or the undo of a circle has failed
	older bool // an older version of the app has used the database

	log  []string // of the last migration, not a part of the state
	path []string
}

func (w *world) key() string {
	return fmt.Sprint(w.tables, "|", w.histories, describe(w.row), w.ended, "|", w.process, describe(w.memory), w.rough, w.older)
}

func describe(state db.RenameState) string {
	return fmt.Sprint(db.DescribeRenames(state.Planned), state.Renamed)
}

func (w *world) clone(step string) *world {
	next := *w
	next.tables, next.log, next.path = w.tables.clone(), nil, append(slices.Clone(w.path), step)
	next.histories = maps.Clone(w.histories)
	return &next
}

// memoryStore is the row of the change. It is stored with other connections.
type memoryStore struct{ *run }

func (s memoryStore) Before(state db.RenameState) error { return s.keep(state, false) }
func (s memoryStore) After(state db.RenameState) error  { return s.keep(state, true) }

func (s memoryStore) keep(state db.RenameState, reached bool) error {
	if reached {
		s.world.memory = state
	}
	err := s.step(context.Background(), func() error {
		s.world.row = state
		return nil
	})
	if err == nil {
		s.world.memory = state
	}
	return err
}

// migrate does the migration that the process needs now.
func (w *world) migrate(c *changeCase, stored bool, found map[int]fault) (r *run, err error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r = &run{world: w, faults: found, cancel: cancel}
	log := logger.CreateMockLogger(true)
	defer func() {
		for _, message := range log.Messages {
			w.log = append(w.log, message.String())
		}
		if caught := recover(); caught == errKilled {
			err = errKilled
		} else if caught != nil {
			panic(caught)
		}
	}()

	changes, columns := c.changes, c.new
	if stored {
		changes.Renames, changes.Earlier, changes.Undo = memoryStore{r}, w.memory, w.process == "abandoned"
	}
	if changes.Undo {
		changes, columns = db.Changes{Renames: changes.Renames, Earlier: changes.Earlier, Undo: true}, c.old
	}
	driver := memoryDriver{run: r}
	managed := &managedObjects{
		config: &db.Config{Logger: log}, driver: driver, atlas: memoryAtlas{memoryDriver: driver}, rows: c.rows(),
	}
	tables := []*entSchema.Table{}
	for name := range columns {
		table := entSchema.NewTable(name)
		for _, column := range columns[name] {
			table.AddColumn(&entSchema.Column{Name: column})
		}
		tables = append(tables, table)
	}
	junctions := func(changes *db.Changes) (plan []atlasSchema.Change, names []string, err error) {
		for _, name := range changes.RemovedJunctions {
			if w.tables[name] != nil {
				aside, err := unusedTableName(ctx, managed.atlas, name, map[string]bool{})
				if err != nil {
					return nil, nil, err
				}
				plan = append(plan, setAsideTable(w.dialect, &atlasSchema.Table{Name: name}, aside)...)
				names = append(names, name)
			}
		}
		return plan, names, nil
	}

	return r, managed.renameAndCreate(ctx, &changes, tables, junctions, func([]*atlasMigrate.Change) error {
		_, err := execInTx(ctx, driver, w.create(columns))
		return err
	})
}

// create returns the statements for what the schemas need. It never deletes something.
func (w *world) create(columns map[string][]string) (statements []string) {
	for _, table := range slices.Sorted(maps.Keys(columns)) {
		if w.tables[table] == nil {
			statements = append(statements, "add table|"+table)
		}
		for _, column := range columns[table] {
			if _, ok := w.tables[table][column]; !ok {
				statements = append(statements, "add column|"+table+"|"+column)
			}
		}
	}
	return statements
}

// useOlderVersion starts an app that knows nothing of the change. What it writes to a table
// that has the content of another one now cannot be told apart, so it does not do that.
func (w *world) useOlderVersion(c *changeCase, writes bool) *world {
	next := w.clone(utils.If(writes, "older version writes", "older version"))
	next.older = true
	for _, statement := range next.create(c.old) {
		_ = next.tables.exec(statement)
		part := strings.Split(statement, "|")
		if !writes || part[0] != "add column" {
			continue
		}
		foreign := w.tables[part[1]] != nil && slices.ContainsFunc(c.changes.RenameTables, func(item *db.RenameItem) bool {
			return item.To == part[1]
		})
		if !foreign {
			next.tables[part[1]][part[2]] = "later " + part[1] + "." + part[2]
		}
	}
	return next
}

// check returns what is wrong with the content that an app shows.
func (w *world) check(c *changeCase, before *world, original content) string {
	messages := strings.Join(w.log, "\n")
	for _, table := range slices.Sorted(maps.Keys(original)) {
		for _, column := range slices.Sorted(maps.Keys(original[table])) {
			for _, value := range []string{original[table][column], "later " + table + "." + column} {
				if value == "" {
					continue
				}
				place := w.place(value)
				if place == "" {
					if strings.HasPrefix(value, "later") && before.place(value) == "" {
						continue
					}
					return value + " is lost"
				}
				if w.process != "old" && w.process != "new" {
					continue
				}
				expected := table + "." + column
				if name, ok := c.newNames[expected]; ok && w.process == "new" {
					expected = name
				}
				if place == expected || strings.HasPrefix(value, "later") && w.process == "new" && c.has(place) {
					continue
				}
				name := place[strings.Index(place, ".")+1:]
				switch {
				case !w.older && !c.circle || !w.rough:
					return value + " is in " + place + ", although the names show what was done"
				case before.place(value) != place && table+before.place(value)[strings.Index(before.place(value), "."):] != place:
					return value + " was moved to " + place
				case !strings.Contains(messages, name) && !strings.Contains(messages, strings.Split(place, ".")[0]+" "):
					return "nobody says that " + value + " is in " + place
				}
			}
		}
	}
	return ""
}

func (c *changeCase) remove(column string) {
	if !slices.ContainsFunc(c.changes.RemovedColumns, func(item *db.RenameItem) bool { return item.From == column }) {
		c.changes.RemovedColumns = append(c.changes.RemovedColumns, &db.RenameItem{Type: "column", From: column, SchemaNamespace: "n"})
	}
}

// rows are written at the end of a migration, so they are the ones from before the change.
func (c *changeCase) rows() map[managedKey]string {
	rows := map[managedKey]string{}
	for table, columns := range c.old {
		for _, column := range columns {
			rows[managedKey{table, managedColumn, column}] = ""
		}
	}
	for _, column := range c.left {
		rows[managedKey{"n", managedColumn, column}] = ""
	}
	return rows
}

func (c *changeCase) has(place string) bool {
	table, column, _ := strings.Cut(place, ".")
	return slices.Contains(c.new[table], column)
}

func (w *world) place(value string) string {
	for table, columns := range w.tables {
		for column, found := range columns {
			if found == value {
				return table + "." + column
			}
		}
	}
	return ""
}

// next returns the state after a migration of the process.
func (w *world) next(c *changeCase, found map[int]fault) (*world, *run, error) {
	next := w.clone(fmt.Sprint(w.process, " ", found))
	r, err := next.migrate(c, true, found)
	for _, f := range found {
		next.rough = next.rough || f != refused && f != contextEnds
	}
	switch {
	case errors.Is(err, errKilled):
		next.process, next.memory = "stopped", db.RenameState{}
	case err != nil:
		next.process = "abandoned"
	default:
		next.process, next.ended = utils.If(w.process == "abandoned", "old", "new"), true
		next.row, next.memory = db.RenameState{}, db.RenameState{}
	}
	next.rough = next.rough || c.circle && (len(found) > 1 || err != nil && w.process == "abandoned" && len(c.changes.RenameTables) > 0)
	next.forgetEmpty()
	if next.row.Renamed != next.memory.Renamed || len(next.row.Planned) != len(next.memory.Planned) {
		next.rough = true // The store has failed.
	}
	return next, r, err
}

// forgetEmpty removes what was set aside, so that the number of states has an end.
func (w *world) forgetEmpty() {
	known := describe(w.row) + describe(w.memory)
	isOld := func(name string) bool { return strings.Contains(name, "_old_") && !strings.Contains(known, name) }
	for table, columns := range w.tables {
		maps.DeleteFunc(columns, func(name, value string) bool { return isOld(name) && value == "" })
		if isOld(table) && strings.Join(slices.Collect(maps.Values(columns)), "") == "" {
			delete(w.tables, table)
		}
	}
}

// states calls the function for every state that the change can reach from the first one.
func states(t *testing.T, c *changeCase, first *world, pairs bool, visit func(before, after *world, err error)) {
	seen, waiting := map[string]bool{first.key(): true}, []*world{first}
	visited, current := map[string]bool{}, "" // the steps from the current state
	add := func(before, after *world, err error) {
		key := after.key()
		step := key + strings.Join(after.log, "\n")
		if from := before.key(); from != current {
			visited, current = map[string]bool{}, from
		}
		if visited[step] {
			return
		}
		visited[step] = true
		visit(before, after, err)
		if !seen[key] {
			seen[key] = true
			waiting = append(waiting, after)
		}
	}
	for count := 0; len(waiting) > 0 && !t.Failed(); count++ {
		require.Less(t, count, 3000, "the states have no end: %s", waiting[0].key())
		w := waiting[0]
		waiting = waiting[1:]
		switch w.process {
		case "old", "new":
			continue
		case "stopped":
			start := w.clone("start")
			start.process, start.memory = "interrupted", w.row
			add(w, start, nil)
			add(w, w.useOlderVersion(c, false), nil)
			add(w, w.useOlderVersion(c, true), nil)
			continue
		}
		stop := w.clone("stop")
		stop.process, stop.memory, stop.rough = "stopped", db.RenameState{}, true
		add(w, stop, nil)

		after, r, err := w.next(c, nil)
		add(w, after, err)
		steps := r.steps
		for step := range steps {
			for kind := range faults {
				after, r, err := w.next(c, map[int]fault{step: kind})
				add(w, after, err)
				if !pairs {
					continue
				}
				for second := step + 1; second < r.steps; second++ {
					for other := range notExecuted { // The others lead to the same states.
						after, _, err := w.next(c, map[int]fault{step: kind, second: other})
						add(w, after, err)
					}
				}
			}
		}
	}
}

// changeCases returns the changes with up to three renames: chains, circles and others, also
// with new fields and tables that have the old names.
func changeCases() []*changeCase {
	cases := []*changeCase{}
	add := func(fields, tables, junction, reuse string) *changeCase {
		c := &changeCase{
			name: strings.Join([]string{fields, tables, junction, reuse}, ","), old: map[string][]string{}, new: map[string][]string{},
			newNames: map[string]string{},
		}
		c.changes = db.Changes{RenameFields: renames(fields), RenameTables: renames(tables)}
		newName := func(items []*db.RenameItem, name string) string {
			for _, item := range items {
				if item.From == name {
					return item.To
				}
			}
			return name
		}
		for _, item := range c.changes.RenameFields {
			item.Type, item.SchemaNamespace = "column", "n"
		}
		for _, item := range c.changes.RenameTables {
			item.Type = "table"
		}
		// The table Archive is not the one with the name archive.
		for _, table := range []string{"n", "m", "o", "archive"} {
			if table != "n" && !strings.Contains(strings.ToLower(tables), table) {
				continue
			}
			for _, column := range utils.If(table == "n", []string{"a", "b", "c"}, []string{"a"}) {
				renamed := utils.If(table == "n", newName(c.changes.RenameFields, column), column)
				c.old[table] = append(c.old[table], column)
				c.new[newName(c.changes.RenameTables, table)] = append(c.new[newName(c.changes.RenameTables, table)], renamed)
				c.newNames[table+"."+column] = newName(c.changes.RenameTables, table) + "." + renamed
			}
		}
		if junction != "" {
			c.old[junction] = []string{"a"}
			c.newNames[junction+".a"] = junction + "_old_1.a"
			c.changes.RemovedJunctions = []string{junction}
		}
		for _, name := range strings.Fields(reuse) {
			if table, column, ok := strings.Cut(name, "."); ok {
				c.new[table] = append(c.new[table], column)
			} else {
				c.new[name] = []string{"a"}
			}
		}
		for _, item := range c.changes.RenameFields {
			if !slices.Contains(c.old["n"], item.To) { // The service does not know whether there is a column.
				c.remove(item.To)
			}
		}
		c.reuse = reuse != ""
		c.circle = strings.Contains(fields, ">a")
		cases = append(cases, c)
		return c
	}
	// The fields of these columns are removed in the change, or with a - they were removed earlier.
	remove := func(removed, fields, tables, reuse string) {
		c := add(fields, tables, "", reuse)
		c.name += ",without " + removed
		now, _, _ := strings.Cut(c.newNames["n.a"], ".")
		for _, name := range strings.Fields(removed) {
			column, left := strings.CutPrefix(name, "-")
			if left {
				c.old["n"] = slices.DeleteFunc(c.old["n"], func(other string) bool { return other == column })
				c.left = append(c.left, column)
			}
			c.newNames["n."+column] = now + "." + column
			taken := slices.ContainsFunc(c.changes.RenameFields, func(item *db.RenameItem) bool { return item.To == column })
			if taken {
				c.newNames["n."+column] += utils.If(strings.Contains(removed, column+"_old_1"), "_old_2", "_old_1")
			}
			if taken || !left {
				c.remove(column)
			}
		}
	}

	for _, reuse := range []string{"", "n.a"} {
		add("a>x", "", "", reuse)
		add("a>x b>y", "", "", reuse)
		add("a>b b>x", "", "", reuse)
		add("a>x b>y c>z", "", "", reuse)
		add("a>b b>x c>z", "", "", reuse)
		add("a>b b>c c>x", "", "", reuse)
		add("a>x", "m>p", "", reuse)
	}
	add("a>x", "m>p", "", "n.a m")
	add("a>b b>a", "", "", "")
	add("a>b b>a c>x", "", "", "")
	add("a>b b>a c>x", "", "", "n.c")
	add("a>b b>a", "n>p", "", "")
	add("a>b b>a", "n>p", "", "n")
	add("a>b b>c c>a", "", "", "")
	for _, reuse := range []string{"", "n"} {
		add("", "n>p", "", reuse)
		add("", "n>Archive", "", reuse)
		add("", "n>N", "", reuse)
		add("a>x", "n>p", "", reuse)
		add("a>b b>x", "n>p", "", reuse)
		add("", "n>m m>p", "", reuse)
		add("a>x", "n>m m>p", "", reuse)
		add("", "n>m m>o o>p", "", reuse)
		add("", "n>p m>q o>r", "", reuse)
	}
	for _, removed := range []string{"b", "-b", "-b -b_old_1"} {
		remove(removed, "a>b", "", "")
		remove(removed, "a>b c>x", "", "")
	}
	for _, removed := range []string{"c", "-c", "-c -c_old_1"} {
		remove(removed, "a>b b>c", "", "")
	}
	remove("b c", "a>b", "n>p", "")
	remove("-b", "a>b", "n>p", "")
	remove("-b", "a>b", "", "n.a")
	remove("-c", "a>b b>c", "", "n.a")
	remove("-d", "a>b b>a c>d", "", "")
	for _, long := range []string{strings.Repeat("x", 70), strings.Repeat("\u1ed3", 25)} {
		add("a>"+long, "", "", "").tooLong = true
		add("", "n>"+long, "", "").tooLong = true
	}
	add("", "", "links", "")
	add("", "", "links", "links")
	add("", "n>links", "links", "")
	add("a>x", "n>links", "links", "n")
	add("a>b b>a", "n>links", "links", "")

	return cases
}

func (c *changeCase) first(server, empty string) (*world, content) {
	w := &world{server: server, dialect: utils.If(server == dialect.Postgres, server, dialect.MySQL), tables: content{}, process: "changing"}
	for table, columns := range c.old {
		w.tables[table] = map[string]string{}
		for _, column := range columns {
			w.tables[table][column] = utils.If(column == empty || table == empty, "", table+"."+column+" ")
		}
	}
	for _, column := range c.left {
		w.tables["n"][column] = utils.If(column == empty || empty == "n", "", "n."+column+" ")
	}
	return w, w.tables.clone()
}

func eachFirst(t *testing.T, visit func(t *testing.T, c *changeCase, first *world, original content)) {
	for _, server := range []string{"mysql", "mariadb", "postgres"} {
		for _, c := range changeCases() {
			if server == "mariadb" && !strings.ContainsAny(c.name, "AN") {
				continue // It is like MySQL.
			}
			for _, empty := range []string{"-", "a", "b", "n"} {
				t.Run(server+"/"+c.name+"/"+empty, func(t *testing.T) {
					t.Parallel()
					first, original := c.first(server, empty)
					visit(t, c, first, original)
				})
			}
		}
	}
}

// What an app shows is always the content of its fields. Otherwise nothing was moved, and the
// log names the tables and columns. This needs that the renames are in the version.
func TestEveryStateOfARename(t *testing.T) {
	eachFirst(t, func(t *testing.T, c *changeCase, first *world, original content) {
		states(t, c, first, !testing.Short(), func(before, after *world, err error) {
			if problem := after.check(c, before, original); problem != "" {
				require.Fail(t, problem, "%s\nbefore: %s\nafter:  %s\n%v\n%s",
					strings.Join(after.path, "\n"), before.key(), after.key(), err, strings.Join(after.log, "\n"))
			}
			if after.process == "old" && !after.older && (!c.circle || !after.rough) {
				again := after.clone("sent again")
				again.process, again.ended = "changing", false
				again, _, err := again.next(c, nil)
				require.Equal(t, c.tooLong && again.dialect == dialect.Postgres, err != nil, err)
				again.rough = false
				require.Empty(t, again.check(c, after, original), "%s\n%s", after.path, again.key())
			}
		})
	})
}

// The files do not keep the renames, so the migration undoes them itself.
func TestEveryFailureWithFiles(t *testing.T) {
	eachFirst(t, func(t *testing.T, c *changeCase, first *world, original content) {
		check := func(found map[int]fault) *run {
			after := first.clone(fmt.Sprint(found))
			r, err := after.migrate(c, false, found)
			if err == nil || errors.Is(err, errKilled) {
				return r // The next start says what is missing, see ExplainStart.
			}
			after.process, after.older = "old", true
			// MySQL cannot give a name back that the change has used again.
			after.rough = len(found) > 1 || len(found) == 1 && c.tooLong || c.reuse && first.dialect == dialect.MySQL
			for _, f := range found {
				after.rough = after.rough || f != refused && f != contextEnds
			}
			before := after.clone("")
			require.Empty(t, after.check(c, before, original), "%v\n%s\n%v\n%s", found, after.key(), err, after.log)
			return r
		}
		for step := range check(nil).steps {
			for kind := range faults {
				for second, r := step+1, check(map[int]fault{step: kind}); second < r.steps; second++ {
					for other := range notExecuted {
						check(map[int]fault{step: kind, second: other})
					}
				}
			}
		}
	})
}
