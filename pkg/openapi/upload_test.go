package openapi_test

import (
	"encoding/json"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/openapi"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	fileservice "github.com/fastschema/fastschema/services/file"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUploadSpec(t *testing.T) {
	resources := fs.NewResourcesManager()
	(&fileservice.FileService{}).CreateResource(resources.Group("api"))
	oas, err := openapi.NewSpec(&openapi.OpenAPISpecConfig{
		Resources:     resources,
		SchemaBuilder: utils.Must(schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...)),
	})
	require.NoError(t, err)

	type object = map[string]any
	var spec struct {
		Paths map[string]struct {
			Post struct {
				RequestBody struct {
					Content map[string]struct{ Schema object }
				}
				Responses map[string]struct {
					Content map[string]struct{ Schema object }
				}
			}
		}
		Components struct {
			Schemas map[string]struct{ Properties map[string]object }
		}
	}
	require.NoError(t, json.Unmarshal(oas.Spec(), &spec))

	operation := spec.Paths["/api/file/upload"].Post
	assert.Len(t, operation.RequestBody.Content, 1)
	assert.Equal(t, object{
		"type":     "object",
		"required": []any{"file"},
		"properties": object{"file": object{
			"type": "array", "items": object{"type": "string", "format": "binary"},
		}},
	}, operation.RequestBody.Content["multipart/form-data"].Schema)

	data := operation.Responses["200"].Content["application/json"].Schema["properties"].(object)["data"]
	assert.Equal(t, object{"$ref": "#/components/schemas/UploadResponse"}, data)
	assert.Contains(t, spec.Components.Schemas["UploadResponse"].Properties, "success")
	assert.Contains(t, spec.Components.Schemas["UploadResponse"].Properties, "error")
}

func TestMetaCloneRequestContentType(t *testing.T) {
	meta := &fs.Meta{RequestContentType: "text/csv"}
	assert.Equal(t, "text/csv", meta.Clone().RequestContentType)
	info := &openapi.ResourceInfo{RequestContentType: "text/csv"}
	assert.Equal(t, "text/csv", info.Clone().RequestContentType)
}
