package fastschema_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// references returns the values of all "$ref" in a JSON document.
func references(value any) []string {
	refs := []string{}
	switch value := value.(type) {
	case map[string]any:
		for key, child := range value {
			if ref, ok := child.(string); ok && key == "$ref" {
				refs = append(refs, ref)
			}
			refs = append(refs, references(child)...)
		}
	case []any:
		for _, child := range value {
			refs = append(refs, references(child)...)
		}
	}
	return refs
}

func TestOpenAPISpecIsCompleteAndStable(t *testing.T) {
	clearEnvs(t)
	app, err := fastschema.New(&fs.Config{Dir: t.TempDir(), HideResourcesInfo: true})
	require.NoError(t, err)
	shutdownAfter(t, app)

	first, err := app.CreateOpenAPISpec()
	require.NoError(t, err)
	missing := map[string]int{}
	for range 30 {
		spec, err := app.CreateOpenAPISpec(true)
		require.NoError(t, err)
		assert.True(t, string(first) == string(spec), "the spec changes")

		document := map[string]any{}
		require.NoError(t, json.Unmarshal(spec, &document))
		for _, ref := range references(document) {
			var target any = document
			for _, step := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
				object, _ := target.(map[string]any)
				target = object[step]
			}
			if target == nil {
				missing[ref]++
			}
		}
	}
	assert.Empty(t, missing)
}
