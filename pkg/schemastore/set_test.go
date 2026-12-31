package schemastore

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSetAsText(t *testing.T) {
	a := Set{"b": []byte("{\n  \"x\": \"<é>\" \n}"), "a": []byte(`{}`)}
	b := Set{"a": []byte(` { } `), "b": []byte(`{"x":"<é>"}`)}
	text, err := a.encode()
	require.NoError(t, err)
	assert.Equal(t, `{"a":{},"b":{"x":"<é>"}}`, text)
	other, err := b.encode()
	require.NoError(t, err)
	assert.Equal(t, text, other, "the format of the files does not matter")

	set, err := decode(text)
	require.NoError(t, err)
	assert.True(t, a.Difference(set).IsEmpty())
	assert.Equal(t, "{\n  \"x\": \"<é>\"\n}", string(set["b"]))

	_, err = Set{"bad": []byte("{")}.encode()
	assert.ErrorContains(t, err, "'bad'")
	invalid, err := Set{"a": []byte("{\"x\":\"\xff\"}")}.encode()
	require.NoError(t, err)
	assert.Equal(t, `{"a":{"x":"`+"\uFFFD"+`"}}`, invalid)
}

// The names become names of files.
func TestDecodeRefusesOtherContent(t *testing.T) {
	for _, text := range []string{
		"", "null", "[]", "{", `{"a":{}} x`,
		`{"../a":{}}`, `{"a/b":{}}`, `{"a\\b":{}}`, `{"c:a":{}}`, `{"":{}}`, `{"a\u0000":{}}`,
	} {
		_, err := decode(text)
		assert.Error(t, err, text)
	}
}

func TestDifference(t *testing.T) {
	before := Set{"same": []byte("{}"), "changed": []byte("{}"), "gone": []byte("{}")}
	after := Set{"same": []byte("{ }"), "changed": []byte(`{"a":1}`), "new": []byte("{}")}
	d := before.Difference(after)
	assert.Equal(t, Difference{Added: []string{"new"}, Changed: []string{"changed"}, Removed: []string{"gone"}}, d)
	assert.Equal(t, "added: new; changed: changed; removed: gone", d.String())
}

func TestWriteDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "schemas")
	require.NoError(t, os.Mkdir(dir, 0o755))
	for name, content := range map[string]string{
		"same.json": "{ }", "old.json": `{"old":1}`, "edited.json": `{"edited":1}`, "extra.json": `{"extra":1}`, "README.md": "x",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}
	previous := Set{"same": []byte("{}"), "old": []byte(`{"old":1}`), "edited": []byte("{}")}
	set := Set{"same": []byte("{}"), "old": []byte(`{"new":1}`), "edited": []byte("{}")}

	backup, replaced, err := set.WriteDir(dir, previous)
	require.NoError(t, err)
	assert.Equal(t, []string{"edited", "extra"}, replaced)
	assert.True(t, strings.HasPrefix(backup, filepath.Join(filepath.Dir(dir), "backup")))
	kept, err := ReadDir(backup)
	require.NoError(t, err)
	assert.Equal(t, Set{"edited": []byte(`{"edited":1}`), "extra": []byte(`{"extra":1}`)}, kept)
	files, err := ReadDir(dir)
	require.NoError(t, err)
	assert.True(t, files.Difference(set).IsEmpty())
	assert.Equal(t, "{ }", string(files["same"]), "it keeps its format")
	assert.FileExists(t, filepath.Join(dir, "README.md"))

	backup, replaced, err = set.WriteDir(dir, nil)
	require.NoError(t, err)
	assert.Empty(t, backup)
	assert.Empty(t, replaced)
}

// A relation has no column with its name, but a junction table.
func TestUsedNames(t *testing.T) {
	const relation = `{"type":"relation","name":"%s","label":"X","relation":{"schema":"%s","field":"%s","type":"m2m"%s}}`
	set := func(name string, fields ...string) Set {
		return Set{name: []byte(`{"name":"note","namespace":"notes","label_field":"title","fields":[
			{"type":"string","name":"title","label":"Title"},` + strings.Join(fields, ",") + `]}`)}
	}
	before := set("note", fmt.Sprintf(relation, "tags", "tag", "notes", ""), fmt.Sprintf(relation, "friends", "note", "friends", ""),
		fmt.Sprintf(relation, "marks", "tag", "marked", `,"junction_table":"links"`), fmt.Sprintf(relation, "parent", "tag", "x", ""))
	names := []string{"notes", "notes.title", "notes.tags", "notes.parent", "notes_tags", "friends_note", "links", "users"}
	assert.Equal(t, []string{"notes", "notes.title", "notes_tags", "friends_note", "links"}, before.usedNames(before, names))

	after := set("note", `{"type":"string","name":"parent","label":"Parent"}`)
	assert.Equal(t, []string{"notes", "notes.title"}, before.usedNames(after, names))
	assert.Empty(t, before.usedNames(set("other", `{"type":"string","name":"parent","label":"Parent"}`), names))
}
