package schema

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func versionedPost(t *testing.T, versions string, fields ...string) *Schema {
	t.Helper()
	s := &Schema{Name: "post", Namespace: "posts", LabelFieldName: "title", Versions: &SchemaVersions{}}
	require.NoError(t, json.Unmarshal([]byte(versions), s.Versions))
	for _, name := range append([]string{"title"}, fields...) {
		s.Fields = append(s.Fields, &Field{Type: TypeString, Name: name, Label: name})
	}
	return s
}

func TestVersionKeys(t *testing.T) {
	current := versionedPost(t, `{"keys": {"b": "a", "a": "a#1"}}`, "a", "b", "c")
	assert.Equal(t, "title", current.VersionKey("title"))
	assert.Equal(t, "a#1", current.VersionKey("a"))
	assert.Equal(t, map[string]string{"title": "title", "a#1": "a", "a": "b", "c": "c"}, current.VersionFields())

	// A swap, a removed field and a new one with a former name.
	next := versionedPost(t, `{"keys": {"c": "sent by a client"}}`, "b", "a", "c")
	next.KeepVersionKeys(current, map[string]string{"a": "b", "b": "a"})
	assert.Equal(t, "a", next.VersionKey("a"))
	assert.Equal(t, "a#1", next.VersionKey("b"))
	assert.Equal(t, "c", next.VersionKey("c"))
	assert.Equal(t, map[string]string{"b": "a#1"}, next.Versions.Keys, "the name needs no entry")

	next = versionedPost(t, `{}`, "a", "d", "c")
	next.KeepVersionKeys(current, map[string]string{"d": "c"})
	assert.Equal(t, "c", next.VersionKey("d"))
	assert.Regexp(t, `^c#[a-z0-9]{8}$`, next.VersionKey("c"))
	assert.NotContains(t, next.Versions.Keys, "b")

	next = versionedPost(t, `{}`, "a", "b", "c")
	next.KeepVersionKeys(current, map[string]string{"b": "former"})
	assert.Equal(t, "a", next.VersionKey("b"), "the request is sent again")

	// The same with a new field that has the former name, after the first request.
	current = versionedPost(t, `{"keys": {"b": "a", "a": "a#1", "c": "b"}}`, "a", "b", "c")
	next = versionedPost(t, `{}`, "a", "b", "c")
	next.KeepVersionKeys(current, map[string]string{"b": "a", "c": "b"})
	assert.Equal(t, current.Versions.Keys, next.Versions.Keys)
	current = versionedPost(t, `{"keys": {"b": "a", "a": "a#1"}}`, "a", "b", "c")

	// Turned on now: there is nothing to keep.
	off := current.Clone()
	off.Versions = nil
	next = versionedPost(t, `{"keys": {"a": "x"}}`, "a")
	next.KeepVersionKeys(off, nil)
	assert.Empty(t, next.Versions.Keys)

	clone := current.Clone()
	clone.Versions.Keys["a"] = "other"
	assert.Equal(t, "a#1", current.VersionKey("a"))
	current.Fields = current.Fields[:2]
	current.ForgetRemoved()
	assert.Equal(t, map[string]string{"a": "a#1"}, current.Versions.Keys)
}

// Versions have the column of a relation under the key of the relation.
func TestVersionKeysOfRelations(t *testing.T) {
	s := versionedPost(t, `{"exclude": ["other"], "keys": {"main": "first"}}`)
	for _, name := range []string{"main", "other"} {
		s.Fields = append(s.Fields,
			&Field{Type: TypeRelation, Name: name, Relation: &Relation{Type: O2M, TargetSchemaName: "tag", SourceColumn: name + "_id"}},
			&Field{Type: TypeUUID, Name: name + "_id", IsSystemField: true},
		)
	}
	assert.Equal(t, "first", s.VersionKey("main_id"))
	assert.Equal(t, "main_id", s.VersionFields()["first"])
	assert.True(t, s.Versions.Excludes(s, "other_id"))
	assert.False(t, s.Versions.Excludes(s, "main_id"))
}

func TestVersionKeysRefused(t *testing.T) {
	for name, versions := range map[string]string{
		"two fields with a key":  `{"keys": {"a": "x", "b": "x"}}`,
		"the name of another":    `{"keys": {"a": "b"}}`,
		"a field that is absent": `{"keys": {"nope": "x"}}`,
		"an empty key":           `{"keys": {"a": ""}}`,
	} {
		assert.ErrorContains(t, versionedPost(t, versions, "a", "b").Validate(), "versions.keys", name)
	}
	assert.NoError(t, versionedPost(t, `{"keys": {"a": "b", "b": "a"}}`, "a", "b").Validate())
}
