package entdbadapter_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tests in this file say what the used build of SQLite can do. If one fails after an
// update of the driver, look for new ways to another file before you change it.

// largeTempTable writes more to a temporary table than the caches can hold.
const largeTempTable = `PRAGMA temp_store = FILE; PRAGMA cache_size = 1; PRAGMA cache_spill = 1;
	CREATE TEMP TABLE large AS WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 20000)
		SELECT i, hex(randomblob(200)) AS b FROM n;
	CREATE INDEX temp.large_b ON large (b)`

func oneConnection(config *db.Config) { config.MaxOpenConns = 1 }

// SQL can not choose the directory of temporary files, only the operator can.
func TestSQLiteDirectoryOfTemporaryFiles(t *testing.T) {
	client, dir := newNoteClient(t, oneConnection)
	for _, pragma := range []string{"temp_store_directory", "data_store_directory"} {
		_, _ = client.Exec(t.Context(), "PRAGMA "+pragma+" = '"+dir+"/out'")
	}
	utils.Must(client.Exec(t.Context(), largeTempTable))
	assertNoOtherFiles(t, client, dir)

	t.Setenv("SQLITE_TMPDIR", dir+"/missing")
	_, err := client.Exec(t.Context(), "DROP TABLE large; PRAGMA shrink_memory")
	require.NoError(t, err)
	client, dir = newNoteClient(t, oneConnection)
	_, _ = client.Exec(t.Context(), "PRAGMA temp_store_directory = '"+dir+"/out'")
	_, err = client.Exec(t.Context(), largeTempTable)
	assert.Error(t, err, "the table needs a file, whose directory is the one of the variable")
	assertNoOtherFiles(t, client, dir)
}

func TestSQLiteKeepsTheLimit(t *testing.T) {
	client, dir := newNoteClient(t, oneConnection)
	pragmas := utils.Must(client.Query(t.Context(), "SELECT name FROM pragma_pragma_list"))
	require.Greater(t, len(pragmas), 40)
	client.DB().SetMaxIdleConns(0) // a new connection for each pragma
	for _, pragma := range pragmas {
		name := pragma.GetString("name")
		connection := utils.Must(client.DB().Conn(t.Context()))
		for _, value := range []string{"10000000", "ON", "'attached=10'"} {
			_, _ = connection.ExecContext(t.Context(), "PRAGMA "+name+" = "+value)
		}
		_, err := connection.ExecContext(t.Context(), "ATTACH '"+dir+"/out/a.db' AS a")
		assert.ErrorContains(t, err, "max 0", name)
		_, err = connection.ExecContext(t.Context(), "VACUUM INTO '"+dir+"/out/a.db'")
		assert.Error(t, err, name)
		assert.NoError(t, connection.Close(), name)
	}
	assert.Empty(t, utils.Must(os.ReadDir(filepath.Join(dir, "out"))))
}

func TestSQLiteFilesOfPragmas(t *testing.T) {
	client, dir := newNoteClient(t, oneConnection)
	for _, mode := range []string{"DELETE", "TRUNCATE", "PERSIST", "MEMORY", "OFF", "WAL", "'" + dir + "/out/a'"} {
		_, err := client.Exec(t.Context(), "PRAGMA journal_mode = "+mode+"; PRAGMA mmap_size = 100000000")
		require.NoError(t, err, mode)
		utils.Must(utils.Must(client.Model("note")).CreateFromJSON(t.Context(), `{"name": "one"}`))
		assertNoOtherFiles(t, client, dir)
	}

	// The names in the table of the schema are no paths.
	other := dir + "/out/a.db"
	utils.Must(client.Exec(t.Context(), "CREATE TABLE t (x); PRAGMA writable_schema = ON"))
	utils.Must(client.Exec(t.Context(), "UPDATE sqlite_master SET name = '"+other+"', tbl_name = '"+other+
		`', sql = 'CREATE TABLE "`+other+`" (x)' WHERE name = 't'`))
	utils.Must(client.Exec(t.Context(), "PRAGMA writable_schema = RESET"))
	utils.Must(client.Exec(t.Context(), `INSERT INTO "`+other+`" VALUES (1)`))
	assertNoOtherFiles(t, client, dir)
}

func TestSQLiteModulesAndFunctions(t *testing.T) {
	client, _ := newNoteClient(t, func(*db.Config) {})
	names := func(query string) []string {
		found := []string{}
		for _, row := range utils.Must(client.Query(t.Context(), query)) {
			found = append(found, row.GetString("name"))
		}
		return found
	}

	modules := []string{"pragma_module_list", "pragma_function_list", "pragma_pragma_list", "pragma_table_list", "pragma_database_list", "generate_series"}
	assert.Subset(t, append(modules, "pragma_compile_options", "pragma_foreign_key_list", "pragma_table_info", "pragma_table_xinfo",
		"pragma_index_list", "pragma_index_info", "pragma_index_xinfo", "json_each", "json_tree"), names("SELECT name FROM pragma_module_list"))
	assert.Subset(t, strings.Fields(sqliteFunctions), names("SELECT DISTINCT name FROM pragma_function_list"))
	assert.NotContains(t, names("SELECT name FROM pragma_pragma_list"), "data_store_directory")
	for _, function := range []string{"load_extension('x')", "readfile('x')", "writefile('x', 'y')", "edit('x')", "fsdir('x')"} {
		_, err := client.Query(t.Context(), "SELECT "+function)
		assert.ErrorContains(t, err, "no such function", function)
	}
}

// sqliteFunctions work with their arguments and the database only.
const sqliteFunctions = `
	pow group_concat json_type jsonb_set julianday ntile nullif sqlite_compileoption_get json_valid json_quote json_patch ->
	json_array current_timestamp power sqlite_compileoption_used json_remove json_pretty jsonb_patch json_object json_insert ->>
	jsonb_array sin sum quote printf likelihood json_replace jsonb_remove jsonb_object jsonb_insert json_extract last_value rank
	sign sqrt sinh tan round rtrim jsonb_replace jsonb_extract nth_value tanh random trim time radians trunc total substr replace
	unhex upper subtype typeof soundex json_group_array avg unistr abs octet_length json_group_object jsonb_group_array
	json_array_length json_array_insert strftime atan asin acos substring randomblob unicode jsonb_group_object
	jsonb_array_insert timediff percent_rank row_number atanh asinh acosh cos atan2 string_agg last_insert_rowid sqlite_log
	unlikely json_error_position cosh ceil char unixepoch exp count date concat ceiling total_changes changes unistr_quote
	sqlite_version if coalesce degrees floor glob zeroblob hex iif sqlite_source_id concat_ws format datetime cume_dist ln instr
	json dense_rank log ifnull jsonb current_date current_time lag mod log2 like max min lead log10 lower ltrim first_value pi
	length likely json_set ieee754_from_blob ieee754_mantissa ieee754 regexp ieee754_to_int decimal_sum base64 decimal_pow2
	regexpi ieee754_to_blob decimal_sub decimal_add ieee754_inc ieee754_from_int decimal_mul match ieee754_exponent decimal
	decimal_exp decimal_cmp uuid uuid_str uuid_blob
`
