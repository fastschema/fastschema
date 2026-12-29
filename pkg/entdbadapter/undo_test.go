package entdbadapter

import (
	"errors"
	"strings"
	"testing"

	atlasSchema "ariga.io/atlas/sql/schema"
	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tables are what is left of a migration that did not end.
func TestUndoRenames(t *testing.T) {
	table := func(from, to string) *db.RenameItem { return &db.RenameItem{Type: "table", From: from, To: to} }
	column := func(table, from, to string) *db.RenameItem {
		return &db.RenameItem{Type: "column", SchemaNamespace: table, From: from, To: to}
	}
	chain := []*db.RenameItem{column("n", "b", "c"), column("n", "a", "b")}
	circle := []*db.RenameItem{column("n", "a", "a__renaming"), column("n", "b", "a"), column("n", "a__renaming", "b")}
	noteToMemo := []*db.RenameItem{column("notes", "title", "headline"), table("notes", "memos")}

	for _, tt := range []struct {
		name     string
		exists   []string // tables with their columns
		records  []string // the tables that have one
		planned  []*db.RenameItem
		part     bool // it is not known whether all renames were done
		anyCase  bool
		expected []string
		err      string
		unclear  string
	}{
		{name: "no renames", exists: []string{"memos (headline)"}},
		{name: "nothing was done", exists: []string{"notes (title)"}, planned: noteToMemo},
		{name: "everything is gone", planned: noteToMemo, err: "table memos (before: notes)"},
		{name: "a column is gone", exists: []string{"notes (body)"}, planned: noteToMemo, err: "column headline of notes (before: title)"},
		{
			name: "one was done", exists: []string{"notes (headline)"}, planned: noteToMemo,
			expected: []string{"ALTER TABLE `notes` RENAME COLUMN `headline` TO `title`"},
		},
		{
			name: "all were done", exists: []string{"memos (headline)"}, planned: noteToMemo,
			expected: []string{
				"ALTER TABLE `memos` RENAME TO `notes`",
				"ALTER TABLE `notes` RENAME COLUMN `headline` TO `title`",
			},
		},
		{
			name: "the old names are used again", exists: []string{"memos (headline, title)", "notes (x)"}, planned: noteToMemo,
			expected: []string{
				"ALTER TABLE `memos` RENAME COLUMN `title` TO `title_old_1`",
				"ALTER TABLE `notes` RENAME TO `notes_old_1`",
				"ALTER TABLE `memos` RENAME TO `notes`",
				"ALTER TABLE `notes` RENAME COLUMN `headline` TO `title`",
			},
		},
		{
			name: "the old names were used before", exists: []string{"memos (headline, title)", "notes (title)"},
			planned: noteToMemo, part: true, unclear: db.DescribeRenames(noteToMemo),
		},
		{
			name: "the old table has records", exists: []string{"memos (headline)", "notes (title)"}, records: []string{"notes"},
			planned: noteToMemo, unclear: db.DescribeRenames(noteToMemo),
		},
		{
			name: "the old column has values", exists: []string{"notes (title, headline)"}, records: []string{"notes"},
			planned: noteToMemo, unclear: "column headline of notes (before: title)",
		},
		{
			name: "another table differs in case", exists: []string{"notes (title)", "MEMOS (x)"}, planned: noteToMemo,
		},
		{
			// lower_case_table_names is 1: the server stores Memos as memos.
			name: "names in lower case", exists: []string{"memos (title)"}, anyCase: true,
			planned:  []*db.RenameItem{table("Notes", "Memos")},
			expected: []string{"ALTER TABLE `memos` RENAME TO `Notes`"},
		},
		{
			name: "only the case differs, and it does not matter", exists: []string{"notes (title)"}, anyCase: true,
			planned: []*db.RenameItem{table("notes", "Notes")},
		},
		{
			name: "only the case differs, nothing was done", exists: []string{"notes (title)"},
			planned: []*db.RenameItem{table("notes", "Notes")},
		},
		{
			name: "only the case differs", exists: []string{"Notes (title)"},
			planned:  []*db.RenameItem{table("notes", "Notes")},
			expected: []string{"ALTER TABLE `Notes` RENAME TO `notes`"},
		},
		{
			// The second table still has the name that the first one gets.
			name: "nothing of a chain was done", exists: []string{"a (x)", "b (y)"},
			planned: []*db.RenameItem{table("b", "c"), table("a", "b")},
		},
		{
			name: "a part of a chain was done", exists: []string{"a (x)", "c (y)"},
			planned:  []*db.RenameItem{table("b", "c"), table("a", "b")},
			expected: []string{"ALTER TABLE `c` RENAME TO `b`"},
		},
		{
			name: "a chain was done", exists: []string{"b (x)", "c (y)"},
			planned:  []*db.RenameItem{table("b", "c"), table("a", "b")},
			expected: []string{"ALTER TABLE `b` RENAME TO `a`", "ALTER TABLE `c` RENAME TO `b`"},
		},
		{name: "nothing of a chain of columns was done", exists: []string{"n (a, b)"}, planned: chain, part: true},
		{
			name: "a part of a chain of columns was done", exists: []string{"n (a, c)"}, planned: chain, part: true,
			expected: []string{"ALTER TABLE `n` RENAME COLUMN `c` TO `b`"},
		},
		{
			name: "a chain of columns was done", exists: []string{"n (b, c)"}, planned: chain, part: true,
			expected: []string{"ALTER TABLE `n` RENAME COLUMN `b` TO `a`", "ALTER TABLE `n` RENAME COLUMN `c` TO `b`"},
		},
		{
			name: "the first of a circle was done", exists: []string{"n (a__renaming, b)"}, planned: circle, part: true,
			expected: []string{"ALTER TABLE `n` RENAME COLUMN `a__renaming` TO `a`"},
		},
		{
			name: "two of a circle were done", exists: []string{"n (a__renaming, a)"}, planned: circle, part: true,
			expected: []string{"ALTER TABLE `n` RENAME COLUMN `a` TO `b`", "ALTER TABLE `n` RENAME COLUMN `a__renaming` TO `a`"},
		},
		{
			name: "a circle was done", exists: []string{"n (a, b)"}, planned: circle,
			expected: []string{
				"ALTER TABLE `n` RENAME COLUMN `b` TO `a__renaming`",
				"ALTER TABLE `n` RENAME COLUMN `a` TO `b`",
				"ALTER TABLE `n` RENAME COLUMN `a__renaming` TO `a`",
			},
		},
		{
			name: "a circle was done or not, another column was", exists: []string{"n (a, b, y)"}, part: true,
			planned: append([]*db.RenameItem{column("n", "x", "y")}, circle...), unclear: db.DescribeRenames(circle),
			expected: []string{"ALTER TABLE `n` RENAME COLUMN `y` TO `x`"},
		},
		{
			name: "a column of a circle is gone", exists: []string{"n (b)"}, planned: circle,
			err: "neither the old name nor the new one: " + db.DescribeRenames(circle),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client, err := NewTestClient(t.TempDir(), createSchemaBuilder())
			require.NoError(t, err)
			defer client.Close()
			for _, name := range tt.exists {
				_, err := client.DB().Exec("CREATE TABLE " + name)
				require.NoError(t, err)
			}
			for _, name := range tt.records {
				_, err := client.DB().Exec("INSERT INTO " + name + " (title) VALUES ('first')")
				require.NoError(t, err)
			}
			log := logger.CreateMockLogger(true)
			managed := &managedObjects{
				config: &db.Config{Logger: log}, atlas: utils.Must(getAtlasMigrateDriver(client.Dialect(), client.DB())),
			}
			driver := client.(*Adapter).driver
			managed.driver = driver
			reader := &renameReader{ctx: t.Context(), managed: managed, anyCase: tt.anyCase}
			groups, err := reader.read(db.RenameState{Planned: tt.planned, Renamed: !tt.part})
			require.NoError(t, err)
			plan := &undoPlan{renameReader: reader, groups: groups}
			unclear := []*db.RenameItem{}
			for _, g := range groups {
				if g.missing {
					err = missing(dialect.SQLite, g.items)
				}
				if g.unclear {
					unclear = append(unclear, g.items...)
				}
			}
			if tt.err != "" {
				assert.ErrorContains(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.unclear, db.DescribeRenames(unclear))
			require.NoError(t, plan.setAsideCreated())
			plan.rename(tt.planned)
			if tt.expected == nil {
				assert.Empty(t, plan.changes)
				return
			}
			statements, err := planChanges(t.Context(), managed.atlas, plan.changes)
			require.NoError(t, err)
			actual := []string{}
			for _, change := range statements.Changes {
				actual = append(actual, change.Cmd)
			}
			assert.Equal(t, tt.expected, actual)
		})
	}
}

// The names that a server with a value of lower_case_table_names stores, and the ones that the
// renames have.
func TestTableInAnyCase(t *testing.T) {
	for value, stored := range map[int]string{0: "Memos", 1: "memos", 2: "MEMOS"} {
		table := &atlasSchema.Table{Name: stored}
		reader := &renameReader{anyCase: value != 0}
		reader.tables = map[string]*atlasSchema.Table{reader.key(stored): table}
		assert.Same(t, table, reader.table(stored), value)
		assert.Equal(t, value != 0, reader.table("mEmos") == table, value)
	}
}

func TestMissingNameThatWasCut(t *testing.T) {
	long := strings.Repeat("abcdefghij", 7)
	item := &db.RenameItem{Type: "table", From: "notes", To: long}
	assert.ErrorContains(t, missing(dialect.Postgres, []*db.RenameItem{item}), `cuts the new name to "`+long[:63]+`"`)
	assert.NotContains(t, missing(dialect.MySQL, []*db.RenameItem{item}).Error(), "cuts")
}

// renameLog collects what a migration tells about its renames.
type renameLog struct {
	calls []string
	stop  error // of Before
}

func (l *renameLog) Before(state db.RenameState) error {
	l.calls = append(l.calls, "before "+db.DescribeRenames(state.Planned))
	return l.stop
}

func (l *renameLog) After(state db.RenameState) error {
	l.calls = append(l.calls, utils.If(state.Renamed, "renamed ", "after ")+db.DescribeRenames(state.Planned))
	return nil
}

// What is not clear stays in the log, and nothing says that it was done.
func TestUndoThatIsNotClear(t *testing.T) {
	client, err := NewTestClient(t.TempDir(), createSchemaBuilder())
	require.NoError(t, err)
	_, err = client.DB().Exec("CREATE TABLE notes (title); CREATE TABLE memos (title); CREATE TABLE marks (name)")
	require.NoError(t, err)
	log := &renameLog{}
	undo := []*db.RenameItem{{Type: "table", From: "notes", To: "memos"}, {Type: "table", From: "tags", To: "marks"}}
	require.NoError(t, client.(*Adapter).Migrate(t.Context(), &db.Changes{
		Renames: log, Undo: true, Earlier: db.RenameState{Planned: undo},
		RenameTables: []*db.RenameItem{{From: "tags", To: "labels"}},
	}, false))
	assert.Equal(t, []string{
		"before table memos (before: notes), table marks (before: tags)", "after table memos (before: notes)",
		"before table memos (before: notes), table labels (before: tags)",
	}, log.calls)
}

// Renames that the database would refuse stop the migration before its first statement.
func TestImpossibleRenames(t *testing.T) {
	client, err := NewTestClient(t.TempDir(), createSchemaBuilder())
	require.NoError(t, err)
	defer client.Close()
	_, err = client.DB().Exec("CREATE TABLE notes (title, body)")
	require.NoError(t, err)
	_, err = client.DB().Exec("CREATE TABLE tags (name)")
	require.NoError(t, err)
	tables := func(names ...string) *db.Changes {
		changes := &db.Changes{}
		for i := 0; i < len(names); i += 2 {
			changes.RenameTables = append(changes.RenameTables, &db.RenameItem{From: names[i], To: names[i+1]})
		}
		return changes
	}
	columns := func(names ...string) *db.Changes {
		changes := &db.Changes{}
		for i := 0; i < len(names); i += 2 {
			changes.RenameFields = append(changes.RenameFields, &db.RenameItem{SchemaNamespace: "notes", From: names[i], To: names[i+1]})
		}
		return changes
	}

	for message, changes := range map[string]*db.Changes{
		"tags, which exists":        tables("notes", "tags"),
		"labels, which exists":      tables("notes", "labels", "tags", "labels"),
		"table notes not found":     tables("notes", "a", "notes", "b"),
		"notes.title not found":     columns("title", "a", "title", "b"),
		"notes are renamed to both": columns("title", "both", "body", "both"),
	} {
		log := &renameLog{}
		changes.Renames = log
		assert.ErrorContains(t, client.(*Adapter).Migrate(t.Context(), changes, false), message)
		assert.Empty(t, log.calls, message)
	}

	changes := columns("title", "headline")
	changes.RenameTables = tables("notes", "memos").RenameTables
	log := &renameLog{stop: errors.New("stop")}
	changes.Renames = log
	require.ErrorIs(t, client.(*Adapter).Migrate(t.Context(), changes, false), log.stop)
	names := "column headline of notes (before: title), table memos (before: notes)"
	assert.Equal(t, []string{"before " + names}, log.calls)
	_, err = client.DB().Exec("SELECT title FROM notes")
	assert.NoError(t, err, "nothing was done")

	// The migration fails after its renames and the next one undoes them.
	_, err = client.DB().Exec("DROP TABLE friends_user; CREATE VIEW friends_user AS SELECT 1 AS x")
	require.NoError(t, err)
	log = &renameLog{}
	changes.Renames = log
	planned := []*db.RenameItem{
		{Type: "column", SchemaNamespace: "notes", From: "title", To: "headline"}, {Type: "table", From: "notes", To: "memos"},
	}
	require.Error(t, client.(*Adapter).Migrate(t.Context(), changes, false))
	assert.Equal(t, []string{"before " + names, "renamed " + names}, log.calls)
	log.calls = nil
	undo := &db.Changes{Renames: log, Undo: true, Earlier: db.RenameState{Planned: planned, Renamed: true}}
	require.Error(t, client.(*Adapter).Migrate(t.Context(), undo, false), "the view is still there")
	assert.Equal(t, []string{"before " + names, "after "}, log.calls)
	_, err = client.DB().Exec("SELECT title FROM notes")
	assert.NoError(t, err)
}
