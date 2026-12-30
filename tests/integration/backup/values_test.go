package backup

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/pkg/backup"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Values that the app does not write, but that somebody can store with SQL. None of them
// stops a backup, and the same kind of database has them again after a restore.
func TestUnusualValues(t *testing.T) {
	values := map[string][]string{
		"sqlite": {
			"at = 5", "at = 'soon'", "at = 2460000.5", "at = '10000-01-01 00:00:00'", "at = '-0044-03-15'", "at = x'00'", "at = '0000-06-01 00:00:00Z'",
			"at = '9999-12-31T23:59:59-05:00'", "body = CAST(x'61ff' AS TEXT)", "body = x'61ff'", "body = 'a' || char(0) || 'b'", "data = '{'", "data = x'7bff'", "data = 5",
			"flag = 5", "flag = 'x'", "f64 = 9e999", "f64 = -9e999", "f32 = 'x'", "i8 = 1e300", "u64 = -1", "uid = 'x'", "uid = x'00'", "kind = 'other'", "raw = 'text'",
		},
		"postgres18": {
			"at = 'infinity'", "at = '-infinity'", "at = '0045-02-29 01:02:03.5 BC'", "at = '0001-06-01 BC'", "at = '10000-01-01 04:59:59Z'", "at = '294276-12-31'",
			"f64 = 'NaN'", "f64 = '-Infinity'", "f32 = 'Infinity'", "f32 = 'NaN'", `data = '{"a": 1e400}'`,
		},
		"mysql8": {
			"at = '0000-00-00'", "at = '0001-01-01'", "u64 = 18446744073709551615", `data = '"\\\\u0000"'`,
		},
	}
	values["mariadb11"] = values["mysql8"]
	shown := map[string]string{
		"sqlite":     "SELECT hex(title), at, typeof(body), hex(body), hex(data), typeof(flag), flag, f32, f64, i8, u64, uid, kind, typeof(raw), raw FROM things ORDER BY id",
		"postgres18": "SELECT title, at, data::text, f32::text, f64::text FROM things ORDER BY id",
		"mysql8":     "SELECT title, CAST(at AS CHAR), CAST(data AS CHAR), u64 FROM things ORDER BY id",
	}
	shown["mariadb11"] = shown["mysql8"]

	eachKind(t, func(t *testing.T, kind string) {
		config := configFor(appDir(t, appSchemas), newDatabase(t, kind), "files")
		app := start(t, config)
		conn, err := app.DB().DB().Conn(t.Context())
		require.NoError(t, err)
		defer conn.Close()
		if strings.HasPrefix(kind, "m") {
			_, err := conn.ExecContext(t.Context(), "SET SESSION sql_mode = ''")
			require.NoError(t, err)
		}
		for i, set := range values[kind] {
			id := fmt.Sprintf("0191d0f0-0000-7000-8000-%012d", i)
			for _, statement := range []string{
				"INSERT INTO things (id, title) VALUES ('" + id + "', '" + id + "')", "UPDATE things SET " + set + " WHERE id = '" + id + "'",
			} {
				_, err := conn.ExecContext(t.Context(), statement)
				require.NoError(t, err, statement)
			}
		}

		file := filepath.Join(t.TempDir(), "a")
		summary, err := fastschema.CreateBackup(t.Context(), config, file, passphrase)
		require.NoError(t, err)
		assert.Empty(t, summary.Manifest.Problems)
		target := configFor(appDir(t, nil), newDatabase(t, kind), "files")
		_, err = fastschema.RestoreBackup(t.Context(), target, file, passphrase)
		require.NoError(t, err)
		want, got := column(t, app.DB(), shown[kind]), column(t, start(t, target).DB(), shown[kind])
		require.Len(t, got, len(want))
		for i := range want {
			if strings.Contains(want[i], "-4713-") { // The driver makes this time of the number 5.
				assert.Contains(t, got[i], "4714-11-29 12:00:00Z BC")
				continue
			}
			assert.Equal(t, strings.Replace(want[i], "0001-01-01", "0000-00-00", 1), strings.Replace(got[i], "0001-01-01", "0000-00-00", 1), values[kind][i])
		}
	})
}

// MariaDB stores the zero time of Go as the date 0. MySQL refuses that date by itself, also
// when a foreign key is added later.
func TestZeroTime(t *testing.T) {
	t.Parallel()
	config := configFor(appDir(t, appSchemas), newDatabase(t, "mariadb11"), "files")
	app := start(t, config)
	add(t, app.DB(), "thing", "title", "zero", "at", "0001-01-01T00:00:00Z")
	file := create(t, config)
	eachKind2(t, func(t *testing.T, kind string) {
		target := configFor(appDir(t, nil), newDatabase(t, kind), "files")
		_, err := fastschema.RestoreBackup(t.Context(), target, file, passphrase)
		require.NoError(t, err)
		var at *time.Time
		require.NoError(t, start(t, target).DB().DB().QueryRow("SELECT at FROM things").Scan(&at))
		assert.True(t, at.IsZero(), at)
	})
}

// A backup is made, but its own kind of database would refuse some values.
func TestProblemsAreNamed(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"mysql8", "mariadb11"} {
		t.Run(kind, func(t *testing.T) {
			parallel(t)
			s := startServer(t, configFor(appDir(t, map[string]string{"item": itemJSON}), newDatabase(t, kind), "files"), t.TempDir(), true)
			for _, statement := range []string{
				"ALTER TABLE items MODIFY code varchar(500) NOT NULL",
				"INSERT INTO items (id, code) VALUES ('" + idA + "', REPEAT('a', 300)), ('" + idB + "', REPEAT('b', 400))",
			} {
				_, err := s.DB().DB().Exec(statement)
				require.NoError(t, err)
			}
			_, id := s.begin()
			done := s.wait(id)
			require.Equal(t, "success", done["state"])
			reason := "has a text with 300 characters, but the column can only have 255"
			assert.Equal(t, []any{map[string]any{"table": "items", "column": "code", "reason": reason, "rows": 2.0}}, done["problems"])

			file := filepath.Join(s.Config().BackupConfig.Dir, done["file"].(string))
			summary, err := fastschema.VerifyBackup(file, passphrase)
			require.NoError(t, err)
			assert.Equal(t, []*backup.Problem{{Table: "items", Column: "code", Reason: reason, Rows: 2}}, summary.Manifest.Problems)
			_, err = fastschema.RestoreBackup(t.Context(), configFor(appDir(t, nil), newDatabase(t, kind), "files"), file, passphrase)
			require.ErrorContains(t, err, "nothing was written:\n- the column code of the table items "+reason+" (rows: 2)")
			_, err = fastschema.RestoreBackup(t.Context(), configFor(appDir(t, nil), newDatabase(t, "sqlite"), "files"), file, passphrase)
			require.NoError(t, err)
		})
	}
}

// The check knows what the databases refuse before anything is written.
func TestJSONThatIsRefused(t *testing.T) {
	t.Parallel()
	documents := map[string]string{
		"deep": strings.Repeat("[", 31) + strings.Repeat("]", 31), "deeper": strings.Repeat("[", 101) + strings.Repeat("]", 101),
		"half": `["\ud800"]`, "zero": `["\u0000"]`,
	}
	fields := []string{`{"type": "string", "name": "title", "label": "Title"}`}
	for name := range documents {
		fields = append(fields, fmt.Sprintf(`{"type": "json", "name": %q, "label": %[1]q, "optional": true}`, name))
	}
	config := configFor(appDir(t, map[string]string{
		"doc": `{"name": "doc", "namespace": "docs", "label_field": "title", "fields": [` + strings.Join(fields, ",") + "]}",
	}), newDatabase(t, "sqlite"), "files")
	app := start(t, config)
	_, err := app.DB().DB().Exec("INSERT INTO docs (id, title) VALUES ('" + idA + "', 'a')")
	require.NoError(t, err)
	for name, document := range documents {
		_, err := app.DB().DB().Exec("UPDATE docs SET "+name+" = ?", []byte(document))
		require.NoError(t, err)
	}
	file := create(t, config)
	eachKind2(t, func(t *testing.T, kind string) {
		_, err := fastschema.RestoreBackup(t.Context(), configFor(appDir(t, nil), newDatabase(t, kind), "files"), file, passphrase)
		if kind == "sqlite" {
			require.NoError(t, err)
			return
		}
		require.ErrorContains(t, err, "nothing was written")

		client := start(t, configFor(config.Dir, newDatabase(t, kind), "files")).DB()
		_, e := client.DB().Exec("INSERT INTO docs (id, title) VALUES ('" + idA + "', 'a')")
		require.NoError(t, e)
		for name, document := range documents {
			_, refused := client.DB().Exec("UPDATE docs SET " + name + " = '" + strings.ReplaceAll(document, `\`, map[bool]string{true: `\`, false: `\\`}[kind == "postgres18"]) + "'")
			if kind == "mariadb11" && name == "half" {
				continue // It stores such a text, but MySQL does not.
			}
			assert.Equal(t, refused != nil, strings.Contains(err.Error(), "the column "+name+" of"), "%s: %v", name, refused)
		}
	})
}
