package backup

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var appSchemas = map[string]string{
	"thing": `{"name": "thing", "namespace": "things", "label_field": "title", "fields": [
		{"type": "string", "name": "title", "label": "Title", "unique": true},
		{"type": "text", "name": "body", "label": "F", "optional": true},
		{"type": "bool", "name": "flag", "label": "F", "optional": true},
		{"type": "time", "name": "at", "label": "F", "optional": true},
		{"type": "json", "name": "data", "label": "F", "optional": true},
		{"type": "uuid", "name": "uid", "label": "F", "optional": true},
		{"type": "bytes", "name": "raw", "label": "F", "optional": true},
		{"type": "enum", "name": "kind", "label": "F", "optional": true, "enums": [{"value": "a", "label": "A"}, {"value": "b", "label": "B"}]},
		{"type": "int8", "name": "i8", "label": "F", "optional": true},
		{"type": "int16", "name": "i16", "label": "F", "optional": true},
		{"type": "int32", "name": "i32", "label": "F", "optional": true},
		{"type": "int", "name": "i", "label": "F", "optional": true},
		{"type": "int64", "name": "i64", "label": "F", "optional": true},
		{"type": "uint8", "name": "u8", "label": "F", "optional": true},
		{"type": "uint16", "name": "u16", "label": "F", "optional": true},
		{"type": "uint32", "name": "u32", "label": "F", "optional": true},
		{"type": "uint", "name": "u", "label": "F", "optional": true},
		{"type": "uint64", "name": "u64", "label": "F", "optional": true},
		{"type": "float32", "name": "f32", "label": "F", "optional": true},
		{"type": "float64", "name": "f64", "label": "F", "optional": true},
		{"type": "file", "name": "image", "label": "F", "optional": true}
	]}`,
	// The field of the file adds a relation to a schema of the app.
	"file": `{"name": "file", "namespace": "files", "label_field": "name", "fields": [
		{"type": "relation", "name": "thing_image", "label": "Things", "optional": true, "relation": {"type": "o2m", "schema": "thing", "field": "image", "owner": true}}
	]}`,
	// A tree, whose rows refer to rows of the same table.
	"node": `{"name": "node", "namespace": "nodes", "label_field": "name", "fields": [
		{"type": "uint64", "name": "id", "label": "ID", "filterable": true, "sortable": true, "db": {"attr": "UNSIGNED", "key": "PRI", "increment": true}},
		{"type": "string", "name": "name", "label": "Name"},
		{"type": "relation", "name": "parent", "label": "Parent", "optional": true, "relation": {"type": "o2m", "schema": "node", "field": "children"}},
		{"type": "relation", "name": "children", "label": "Children", "optional": true, "relation": {"type": "o2m", "schema": "node", "field": "parent", "owner": true}},
		{"type": "relation", "name": "slugs", "label": "Slugs", "optional": true, "relation": {"type": "m2m", "schema": "slug", "field": "nodes", "owner": true}}
	]}`,
	// Two tables that refer to each other.
	"team": `{"name": "team", "namespace": "teams", "label_field": "name", "fields": [
		{"type": "uuid", "name": "id", "label": "ID", "filterable": true, "sortable": true, "db": {"key": "PRI"}},
		{"type": "string", "name": "name", "label": "Name"},
		{"type": "relation", "name": "members", "label": "Members", "optional": true, "relation": {"type": "o2m", "schema": "member", "field": "team", "owner": true}},
		{"type": "relation", "name": "leader", "label": "Leader", "optional": true, "relation": {"type": "o2o", "schema": "member", "field": "leads"}}
	]}`,
	"member": `{"name": "member", "namespace": "members", "label_field": "name", "fields": [
		{"type": "string", "name": "name", "label": "Name"},
		{"type": "relation", "name": "team", "label": "Team", "optional": true, "relation": {"type": "o2m", "schema": "team", "field": "members"}},
		{"type": "relation", "name": "leads", "label": "Leads", "optional": true, "relation": {"type": "o2o", "schema": "team", "field": "leader", "owner": true}}
	]}`,
	"slug": `{"name": "slug", "namespace": "slugs", "label_field": "name", "fields": [
		{"type": "string", "name": "id", "label": "ID", "filterable": true, "sortable": true, "db": {"key": "PRI", "increment": false}},
		{"type": "string", "name": "name", "label": "Name"},
		{"type": "relation", "name": "nodes", "label": "Nodes", "optional": true, "relation": {"type": "m2m", "schema": "node", "field": "slugs"}}
	]}`,
}

const allText = "ASCII 'quote' \"double\" \\ back`tick\nline\r\n\ttab \u00e4\u00df \u4e2d\u6587 \u0627\u0644 \U0001f600 \u200d\ufeff \u2028 </script> $1 ? :a \x01\x7f"

func fill(t *testing.T, client db.Client) {
	t.Helper()
	bytes := make([]byte, 256)
	for i := range bytes {
		bytes[i] = byte(i)
	}
	file := add(t, client, "file", "disk", "public", "name", "a.txt", "path", "a.txt", "type", "text/plain", "size", uint64(5), "owner_id", owner(t, client))
	add(t, client, "file", "disk", "cloud", "name", "b.txt", "path", "b.txt", "type", "text/plain", "size", uint64(5), "owner_id", owner(t, client))

	add(t, client, "thing", "title", "empty")
	add(t, client, "thing", "title", allText, "body", strings.Repeat(allText, 300), "flag", true,
		"at", time.Date(2024, 2, 29, 23, 59, 58, 123456000, time.FixedZone("", 7*3600)),
		"data", map[string]any{"z": 1, "a": []any{1.5, nil, true, "\U0001f600 \u0001"}, "big": 9007199254740993},
		"uid", uuid.MustParse("00112233-4455-6677-8899-aabbccddeeff"), "raw", bytes, "kind", "b",
		"i8", -128, "i16", -32768, "i32", -2147483648, "i", int64(-9223372036854775808), "i64", int64(9223372036854775807),
		"u8", 255, "u16", 65535, "u32", uint32(4294967295), "u", uint64(9223372036854775807), "u64", uint64(9223372036854775807),
		"f32", float32(0.1), "f64", 0.30000000000000004, "image", ref(file))
	add(t, client, "thing", "title", "zero", "body", "", "flag", false, "at", time.Unix(0, 0), "data", "null", "raw", []byte{},
		"kind", "a", "i", 0, "u64", 0, "f32", 0, "f64", -1.7976931348623157e308)

	names := []any{add(t, client, "slug", "id", "one", "name", "One"), add(t, client, "slug", "id", "\u4e8c", "name", "Two")}
	last := add(t, client, "node", "name", "last")
	first := add(t, client, "node", "name", "first", "parent", ref(last), "slugs", []*entity.Entity{ref(names[0]), ref(names[1])})
	_, err := db.Update[*entity.Entity](t.Context(), client, entity.New().Set("$set", entity.New().Set("parent", ref(first))),
		[]*db.Predicate{db.EQ("id", last)}, "node")
	require.NoError(t, err)

	team := add(t, client, "team", "name", "Team")
	member := add(t, client, "member", "name", "Leader", "team", ref(team))
	_, err = db.Update[*entity.Entity](t.Context(), client, entity.New().Set("$set", entity.New().Set("leader", ref(member))),
		[]*db.Predicate{db.EQ("id", team)}, "team")
	require.NoError(t, err)
}

func owner(t *testing.T, client db.Client) uuid.UUID {
	t.Helper()
	admin, err := db.Builder[*fs.User](client).Where(db.EQ("username", "admin")).First(t.Context())
	require.NoError(t, err)
	return admin.ID
}

// comparable removes what MySQL cannot store.
func comparable(list []map[string]any, wholeSeconds bool) []map[string]any {
	for _, record := range list {
		for key, value := range record {
			text, ok := value.(string)
			if at, err := time.Parse(time.RFC3339Nano, text); ok && err == nil {
				if wholeSeconds {
					at = at.Truncate(time.Second)
				}
				record[key] = at.UTC().Format(time.RFC3339Nano)
			}
		}
	}
	return list
}

// Every kind of value, relation and ID comes back from every database in every other one.
func TestRoundTrip(t *testing.T) {
	t.Parallel()
	for i, from := range kinds {
		t.Run(from, func(t *testing.T) {
			t.Parallel()
			roundTrip(t, i, from, kinds)
		})
	}
}

// What the backup reads and writes also works with the other versions of the servers.
func TestEveryVersion(t *testing.T) {
	t.Parallel()
	for i, server := range slices.Concat(h.MysqlConfigs, h.PostgresConfigs) {
		if slices.Contains(kinds, server.Name) {
			continue // TestRoundTrip has it.
		}
		t.Run(server.Name, func(t *testing.T) {
			t.Parallel()
			roundTrip(t, i, server.Name, []string{server.Name})
		})
	}
}

// roundTrip restores the backup of a server into the other ones. The schemas are in files or
// in the database, by the sum of the indexes.
func roundTrip(t *testing.T, i int, from string, targets []string) {
	t.Helper()
	names := []string{"thing", "node", "team", "member", "slug", "file", "user", "role", "permission"}
	store := []string{"files", "database"}[i%2]
	config := configFor(appDir(t, appSchemas), newDatabase(t, from), store)
	app := start(t, config)
	setup(t, app)
	fill(t, app.DB())
	add(t, app.DB(), "_webhook", "name", "hook", "url", "https://hook.example", "secret", "secret", "active", true,
		"schemas", []string{"*"}, "events", []string{})
	file := create(t, configFor(config.Dir, *config.DBConfig, store))

	for j, to := range targets {
		t.Run(to, func(t *testing.T) {
			parallel(t)
			store := []string{"files", "database"}[(i+j)%2]
			target := configFor(appDir(t, nil), newDatabase(t, to), store)
			result, err := fastschema.RestoreBackup(t.Context(), target, file, passphrase)
			require.NoError(t, err)
			assert.Equal(t, []fastschema.DiskFiles{{Disk: "cloud", Files: 1, Missing: true}, {Disk: "public", Files: 1}}, result.Disks)
			assert.EqualValues(t, 1, result.Webhooks)

			restored := start(t, configFor(target.Dir, *target.DBConfig, store))
			lossy := strings.HasPrefix(to, "m") && !strings.HasPrefix(from, "m")
			for _, name := range names {
				want, got := records(t, app.DB(), name), records(t, restored.DB(), name)
				for _, list := range [][]map[string]any{want, got} {
					for _, record := range list {
						delete(record, "updated_at") // Written by the test itself in different digits.
					}
				}
				assert.Equal(t, comparable(want, lossy), comparable(got, lossy), name)
			}
			assert.Len(t, records(t, restored.DB(), "thing"), 3)
			assert.Empty(t, column(t, restored.DB(), "SELECT id FROM sessions"))
			hooks := records(t, restored.DB(), "_webhook")
			require.Len(t, hooks, 1)
			assert.Equal(t, false, hooks[0]["active"])
			assert.Equal(t, "Turned off by the restore of a backup", hooks[0]["disabled_reason"])
			checkIDs(t, restored.DB())
			assert.Equal(t, column(t, app.DB(), "SELECT version FROM migrations ORDER BY version"),
				column(t, restored.DB(), "SELECT version FROM migrations ORDER BY version"), "no new migration")
			assert.Contains(t, column(t, restored.DB(), "SELECT version, source, state FROM _schema_versions"),
				map[string]string{"files": "1 files applied", "database": "1 restore applied"}[store])
		})
	}
}

// checkIDs creates a record: the numbers go on after the restored ones.
func checkIDs(t *testing.T, restored db.Client) {
	t.Helper()
	before := records(t, restored, "node")
	id := add(t, restored, "node", "name", "new")
	assert.Equal(t, fmt.Sprint(len(before)+1), fmt.Sprint(id))
}
