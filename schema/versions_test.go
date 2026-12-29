package schema

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func versionedJSON(name, versions, more string) string {
	return `{"name": "` + name + `", "namespace": "` + name + `s", "label_field": "title", "versions": ` + versions + more + `, "fields": [
		{"type": "string", "name": "title", "label": "Title"},
		{"type": "string", "name": "note", "label": "Note", "optional": true}
	]}`
}

func TestSchemaVersions(t *testing.T) {
	s, err := NewSchemaFromJSON(versionedJSON("post", `{"keep": 5, "exclude": ["note"]}`, ""))
	require.NoError(t, err)
	require.NoError(t, s.Validate())
	assert.True(t, s.Versions.Excludes(s, "note"))
	assert.False(t, s.Versions.Excludes(s, "title"))

	clone := s.Clone()
	clone.Versions.Exclude[0] = "title"
	assert.Equal(t, []string{"note"}, s.Versions.Exclude)
	content, err := json.Marshal(s)
	require.NoError(t, err)
	assert.Contains(t, string(content), `"versions":{"keep":5,"exclude":["note"]}`)

	s.Fields = s.Fields[:1]
	s.ForgetExcluded()
	assert.Empty(t, s.Versions.Exclude)

	without, err := NewSchemaFromJSON(versionedJSON("post", "null", ""))
	require.NoError(t, err)
	content, err = json.Marshal(without)
	require.NoError(t, err)
	assert.NotContains(t, string(content), "versions")
}

func TestSchemaVersionsRefused(t *testing.T) {
	for name, content := range map[string]string{
		"user":       versionedJSON("user", `{}`, ""),
		"file":       versionedJSON("file", `{}`, ""),
		"hidden":     versionedJSON("_hidden", `{}`, ""),
		"junction":   versionedJSON("post_tag", `{}`, `, "is_junction_schema": true`),
		"keep":       versionedJSON("post", `{"keep": -1}`, ""),
		"exclude":    versionedJSON("post", `{"exclude": ["nope"]}`, ""),
		"long a key": `{"name": "post", "namespace": "posts", "label_field": "id", "versions": {}, "fields": [{"type": "string", "name": "id", "label": "ID", "size": 300, "db": {"key": "PRI"}}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			s, err := NewSchemaFromJSON(content)
			if err == nil {
				err = s.Validate()
			}
			require.ErrorContains(t, err, "ersions")
		})
	}
}

type versionedStruct struct {
	_    any    `json:"-" fs:"name=letter;namespace=letters;label_field=title;versions"`
	ID   int    `json:"id"`
	Name string `json:"title"`
}

type customizedStruct struct {
	_    any    `json:"-" fs:"name=letter;namespace=letters;label_field=title" fs.versions:"{'keep': 3, 'exclude': ['note']}"`
	ID   int    `json:"id"`
	Name string `json:"title"`
	Note string `json:"note"`
}

func TestSchemaVersionsOfGoStructs(t *testing.T) {
	s, err := CreateSchema(versionedStruct{})
	require.NoError(t, err)
	assert.Equal(t, &SchemaVersions{}, s.Versions)

	s, err = CreateSchema(customizedStruct{})
	require.NoError(t, err)
	assert.Equal(t, &SchemaVersions{Keep: 3, Exclude: []string{"note"}}, s.Versions)
}
