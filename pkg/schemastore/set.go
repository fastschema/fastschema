package schemastore

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/fastschema/fastschema/schema"
)

// MaxSize is the limit for the JSON of all schemas of a version, in bytes.
const MaxSize = 5 * 1024 * 1024

// Set has the content of schema files by their names without ".json".
type Set map[string][]byte

// ReadDir returns the schema files of a directory.
func ReadDir(dir string) (Set, error) {
	files, err := readFiles(dir)
	if err != nil {
		return nil, err
	}

	set := make(Set, len(files))
	for file, content := range files {
		set[strings.TrimSuffix(filepath.Base(file), ".json")] = content
	}

	return set, nil
}

// encode returns the text that the database stores. It is the same for schemas that only
// differ in white space.
func (s Set) encode() (string, error) {
	schemas := make(map[string]json.RawMessage, len(s))
	for name, content := range s {
		if err := checkFileName(name); err != nil {
			return "", err
		}
		// PostgreSQL refuses other bytes. The parser of the schemas replaces them, too.
		schemas[name] = []byte(string([]rune(string(content))))
	}

	text := &bytes.Buffer{}
	encoder := json.NewEncoder(text)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(schemas); err != nil {
		for _, name := range s.names() {
			if !json.Valid(s[name]) {
				return "", fmt.Errorf("schema '%s' is not valid JSON", name)
			}
		}
		return "", err
	}

	return strings.TrimSuffix(text.String(), "\n"), nil
}

func decode(text string) (Set, error) {
	schemas := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(text), &schemas); err != nil {
		return nil, err
	}
	if schemas == nil {
		return nil, fmt.Errorf("there is no JSON object")
	}

	set := make(Set, len(schemas))
	for name, content := range schemas {
		if err := checkFileName(name); err != nil {
			return nil, err
		}
		set[name] = formatted(content)
	}

	return set, nil
}

// formatted returns the content in the format of the files that the app writes.
func formatted(content []byte) []byte {
	text := &bytes.Buffer{}
	if err := json.Indent(text, content, "", "  "); err != nil {
		return content
	}

	return text.Bytes()
}

// checkFileName refuses the names that would be a file in another directory.
func checkFileName(name string) error {
	if name == "" || strings.ContainsAny(name, "/\\:\x00") {
		return fmt.Errorf("the name of the schema '%s' cannot be a file name", name)
	}

	return nil
}

func checksum(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func (s Set) names() []string {
	return slices.Sorted(maps.Keys(s))
}

func (s Set) has(name string) bool {
	_, ok := s[name]
	return ok
}

// same reports whether both sets have the schema with the same content.
func (s Set) same(other Set, name string) bool {
	return s.has(name) && other.has(name) && bytes.Equal(compacted(s[name]), compacted(other[name]))
}

// notIn returns the names of the schemas that are not the same in one of the other sets.
func (s Set) notIn(others ...Set) []string {
	return slices.DeleteFunc(s.names(), func(name string) bool {
		return slices.ContainsFunc(others, func(other Set) bool { return s.same(other, name) })
	})
}

func compacted(content []byte) []byte {
	text := &bytes.Buffer{}
	if err := json.Compact(text, content); err != nil {
		return content
	}

	return text.Bytes()
}

// usedNames returns the tables and columns that belong to a schema of both sets. A column is
// written as "table.column".
func (s Set) usedNames(other Set, names []string) []string {
	used := map[string]bool{}
	for _, name := range s.names() {
		before, after := &schema.Schema{}, &schema.Schema{}
		if !other.has(name) || json.Unmarshal(s[name], before) != nil || json.Unmarshal(other[name], after) != nil ||
			before.Namespace != after.Namespace {
			continue
		}
		used[before.Namespace] = true
		for _, field := range before.Fields {
			switch {
			case !after.HasField(field.Name):
			case !field.Type.IsRelationType():
				used[before.Namespace+"."+field.Name] = true
			case field.Relation != nil && field.Relation.Type.IsM2M():
				used[junctionTable(before.Name, field)] = true
			}
		}
	}

	return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return !used[name] })
}

// junctionTable returns the name that Builder.CreateM2mJunctionSchema uses.
func junctionTable(schemaName string, field *schema.Field) string {
	r := field.Relation
	if r.JunctionTable != "" {
		return r.JunctionTable
	}
	source := field.Name
	if r.TargetSchemaName == schemaName && r.TargetFieldName == field.Name {
		source = schemaName
	}
	columns := []string{cmp.Or(r.SourceColumn, source), cmp.Or(r.TargetColumn, r.TargetFieldName)}
	slices.Sort(columns)

	return strings.Join(columns, "_")
}

// Difference has the names of the schemas that differ.
type Difference struct {
	Added   []string `json:"added"`
	Changed []string `json:"changed"`
	Removed []string `json:"removed"`
}

// Difference returns what a change from s to the other set does.
func (s Set) Difference(other Set) Difference {
	d := Difference{Added: []string{}, Changed: []string{}, Removed: []string{}}
	for _, name := range other.names() {
		if !s.has(name) {
			d.Added = append(d.Added, name)
		} else if !s.same(other, name) {
			d.Changed = append(d.Changed, name)
		}
	}
	for _, name := range s.names() {
		if !other.has(name) {
			d.Removed = append(d.Removed, name)
		}
	}

	return d
}

func (d Difference) IsEmpty() bool {
	return len(d.Added)+len(d.Changed)+len(d.Removed) == 0
}

func (d Difference) String() string {
	parts := []string{}
	for _, part := range []struct {
		title string
		names []string
	}{{"added", d.Added}, {"changed", d.Changed}, {"removed", d.Removed}} {
		if len(part.names) > 0 {
			parts = append(parts, part.title+": "+strings.Join(part.names, ", "))
		}
	}

	return strings.Join(parts, "; ")
}

// WriteDir makes the schema files of a directory equal to the set. Files that already have
// the same schema keep their format. Other files that neither the set nor the previous one
// has are copied to a new directory first, whose name is returned with theirs.
func (s Set) WriteDir(dir string, previous Set) (backup string, replaced []string, err error) {
	files, err := ReadDir(dir)
	if err != nil {
		return "", nil, err
	}

	replaced = files.notIn(s, previous)
	if len(replaced) > 0 {
		backup = newBackupDir(dir)
		if err := os.MkdirAll(backup, 0755); err != nil {
			return "", nil, err
		}
		for _, name := range replaced {
			if err := os.WriteFile(schemaFile(backup, name), files[name], 0600); err != nil {
				return "", nil, err
			}
		}
	}

	// Not every file system distinguishes upper and lower case, so the old names go first.
	for _, name := range files.names() {
		if !s.has(name) {
			if err := os.Remove(schemaFile(dir, name)); err != nil {
				return backup, replaced, err
			}
		}
	}
	for _, name := range s.names() {
		if !files.same(s, name) {
			if err := writeFile(dir, name, formatted(s[name])); err != nil {
				return backup, replaced, err
			}
		}
	}

	return backup, replaced, nil
}

// writeFile replaces a schema file at once, so that a stopped process leaves no half one.
func writeFile(dir, name string, content []byte) error {
	file, err := os.CreateTemp(dir, ".schema-*.tmp")
	if err != nil {
		return err
	}
	_, err = file.Write(content)
	if e := file.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(file.Name(), schemaFile(dir, name))
	}
	if err != nil {
		_ = os.Remove(file.Name())
	}

	return err
}
