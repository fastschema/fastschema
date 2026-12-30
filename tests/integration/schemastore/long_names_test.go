package schemastore

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// PostgreSQL cuts names after 63 bytes. A rename to a longer one can fail, but then the content
// has its old name again, and the app can go on.
func TestRenamesToLongNames(t *testing.T) {
	withStores(t, func(t *testing.T, d *target, store string) {
		dir := appDir(t, nil)
		a := d.start(t, dir, store)
		for name, long := range map[string]string{"letter": strings.Repeat("abcdefghij", 7), "wide": strings.Repeat("\u1ed3", 25)} {
			for _, kind := range []string{"field", "table"} {
				name := name + kind
				require.NoError(t, a.create(textFields(name, "a")))
				a.add(name, "title", "first", "a", "content")
				field, err := "a", error(nil)
				if kind == "field" {
					err = a.update(name, textFields(name, long), "a", long)
				} else {
					err = a.update(name, strings.Replace(textFields(name, "a"), `"`+name+`s"`, `"`+long+`"`, 1))
				}
				if d.config.Driver == "pgx" {
					require.ErrorContains(t, err, "already exists")
				}
				if err == nil && kind == "field" {
					field = long
				}
				assert.Equal(t, []string{"content"}, a.values(name, field), a.logs())
				require.NoError(t, a.create(textFields(name+"next", "a")))
			}
		}
		a.stop()
		d.start(t, dir, store)
	})
}

func TestNamesThatAreTheSameAfterTheyAreCut(t *testing.T) {
	withStores(t, func(t *testing.T, d *target, store string) {
		if d.config.Driver != "pgx" {
			t.Skip("only PostgreSQL cuts names")
		}
		a := d.start(t, appDir(t, nil), store)
		require.NoError(t, a.create(textFields("note", "a", "b", "c")))
		a.add("note", "title", "first", "a", "a", "b", "b", "c", "c")
		long := strings.Repeat("x", 63)
		err := a.update("note", textFields("note", long+"1", long+"2", "d"), "a", long+"1", "b", long+"2", "c", "d")
		require.ErrorContains(t, err, "PostgreSQL cuts names to 63 bytes")
		assert.Equal(t, "a=a b=b c=c", a.content("notes"))
		assert.NotContains(t, a.logs(), "renames")
	})
}

// A name that is too long can be corrected.
func TestRenameOfALongName(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		long := strings.Repeat("abcdefghij", 6) + "abcd"
		dir := appDir(t, nil)
		a := d.start(t, dir, "database")
		require.NoError(t, a.create(textFields("note", long)))
		a.add("note", "title", "first", long, "content")
		require.NoError(t, a.update("note", textFields("note", "b"), long, "b"))
		assert.Equal(t, []string{"content"}, a.values("note", "b"))
		a.stop()
		d.start(t, dir, "database")
	})
}
