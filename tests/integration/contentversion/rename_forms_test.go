package contentversion

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// renameForm is a request that changes the fields a and b. The column c has the content of a
// field that was removed before, and d is not used.
type renameForm struct {
	renames map[string]string // the new names by the former ones
	fields  []string          // after the change
}

func (f *renameForm) String() string {
	parts := []string{}
	for _, from := range slices.Sorted(maps.Keys(f.renames)) {
		parts = append(parts, from+">"+f.renames[from])
	}
	return strings.Join(append(parts, "to "+strings.Join(f.fields, " ")), " ")
}

func renameForms() []*renameForm {
	forms := []*renameForm{}
	for _, a := range []string{"", "b", "c", "d", "x"} {
		for _, b := range []string{"", "a", "c", "d"} {
			if a != "" && a == b {
				continue
			}
			renames, required := map[string]string{}, []string{}
			if a != "" {
				renames["a"], required = a, append(required, a)
			}
			if a == "x" {
				renames["a"], required = "a", []string{} // The name does not change.
			}
			if b != "" {
				renames["b"], required = b, append(required, b)
			}
			// The other names are kept, removed, or used for new fields.
			for more := range 8 {
				fields := slices.Clone(required)
				for i, name := range []string{"a", "b", "c"} {
					if more>>i&1 == 1 {
						fields = append(fields, name)
					}
				}
				slices.Sort(fields)
				if len(slices.Compact(slices.Clone(fields))) == len(fields) {
					forms = append(forms, &renameForm{renames, fields})
				}
			}
		}
	}
	return forms
}

func formSchema(name string, fields ...string) map[string]any {
	items := []any{map[string]any{"type": "string", "name": "title", "label": "Title"}}
	for _, field := range fields {
		items = append(items, map[string]any{"type": "string", "name": field, "label": field, "optional": true})
	}
	return map[string]any{"name": name, "namespace": name + "s", "label_field": "title", "versions": map[string]any{}, "fields": items}
}

func (f *renameForm) send(a *instance, name string, unique bool) (int, map[string]any) {
	data, items := formSchema(name, f.fields...), []any{}
	for _, from := range slices.Sorted(maps.Keys(f.renames)) {
		items = append(items, map[string]any{"from": from, "to": f.renames[from]})
	}
	if unique {
		data["db"] = map[string]any{"indexes": []any{map[string]any{"name": name + "_title", "unique": true, "columns": []any{"title"}}}}
	}
	return a.send("PUT", "/api/schema/"+name, map[string]any{"schema": data, "rename_fields": items})
}

// The schema service decides which field gets which history, and the migration which content.
// So the first version always has what the record has, or nothing for the field.
func TestHistoryOfEveryFormOfARename(t *testing.T) {
	const parts = 6
	forms := renameForms()
	for _, store := range []string{"files", "database"} {
		for part := range parts {
			t.Run(fmt.Sprint(store, part), func(t *testing.T) {
				t.Parallel()
				d := &target{"sqlite", db.Config{Driver: "sqlite", Name: filepath.Join(t.TempDir(), "versions.db")}}
				a := d.start(t, appDir(t, nil), func(c *fs.Config) { c.SchemaConfig = &fs.SchemaConfig{Store: store} })
				for i, form := range forms {
					if i%parts != part {
						continue
					}
					name := fmt.Sprintf("form%d", i)
					a.ok("POST", "/api/schema", formSchema(name, "a", "b", "c"))
					path := "/api/content/" + name + "/" + a.create(name, map[string]any{"title": "same", "a": "a", "b": "b", "c": "c"})
					a.create(name, map[string]any{"title": "same"})
					status, answer := a.send("PUT", "/api/schema/"+name, map[string]any{"schema": formSchema(name, "a", "b")})
					require.Equal(t, 200, status, answer)

					check := func(when string) {
						t.Helper()
						record, version := a.ok("GET", path, nil), a.versionData(path, 1)
						for field, value := range version {
							assert.Equal(t, record[field], value, "%s, %s: field %s", form, when, field)
						}
						for _, field := range a.ok("GET", "/api/schema/"+name, nil)["fields"].([]any) {
							// The fields a and b were not removed before this change.
							field := field.(map[string]any)["name"].(string)
							if value := record[field]; value == "a" || value == "b" {
								kept := form.renames[value.(string)] != "" || slices.Contains([]string{"a", "b"}, field)
								assert.True(t, !kept || version[field] == value, "%s, %s: field %s has lost its history", form, when, field)
							}
						}
						assert.Empty(t, a.ok("GET", path+"/versions/1?compare=current", nil)["changed"], "%s, %s", form, when)
					}
					check("before")
					status, _ = form.send(a, name, true)
					assert.NotEqual(t, 200, status, form)
					check("after a failure")
					first, answer := form.send(a, name, false)
					check(fmt.Sprint("after the change ", first, answer["error"]))
					if first == 200 && !(form.renames["a"] == "b" && form.renames["b"] == "a") {
						// The second request changes nothing, and a circle is done again.
						keys := a.ok("GET", "/api/schema/"+name, nil)["versions"]
						status, answer = form.send(a, name, false)
						assert.Equal(t, 200, status, "%s: %v", form, answer)
						assert.Equal(t, keys, a.ok("GET", "/api/schema/"+name, nil)["versions"], "%s, sent again", form)
					}
					check("sent again")
				}
			})
		}
	}
}
