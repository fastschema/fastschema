package openapi_test

import (
	"encoding/json"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/openapi"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
	"github.com/ogen-go/ogen"
	"github.com/ogen-go/ogen/openapi/parser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newDocument returns the config of a document with the system schemas, whose IDs
// are UUIDs, and the schema post, whose ID is a number.
func newDocument(t testing.TB) *openapi.OpenAPISpecConfig {
	resources := fs.NewResourcesManager()
	resources.Group("api").Group("content")
	builder, err := schema.NewBuilderFromSchemas(t.TempDir(), map[string]*schema.Schema{
		"post": {
			Name: "post", Namespace: "posts", LabelFieldName: "name",
			Fields: []*schema.Field{
				{
					Name: "id", Label: "ID", Type: schema.TypeUint64,
					DB: &schema.FieldDB{Attr: "UNSIGNED", Key: schema.DBPrimaryKey, Increment: true},
				},
				{Name: "name", Label: "Name", Type: schema.TypeString},
			},
		},
	}, fs.SystemSchemaTypes...)
	require.NoError(t, err)

	return &openapi.OpenAPISpecConfig{Resources: resources, SchemaBuilder: builder, BaseURL: "http://localhost:8000"}
}

func property(s *ogen.Schema, name string) *ogen.Schema {
	for _, p := range s.Properties {
		if p.Name == name {
			return p.Schema
		}
	}
	return nil
}

func TestDocumentIsValid(t *testing.T) {
	spec, err := ogen.Parse(utils.Must(openapi.NewSpec(newDocument(t))).Spec())
	require.NoError(t, err)
	_, err = parser.Parse(spec, parser.Settings{})
	assert.NoError(t, err)
}

func TestDocumentIsStable(t *testing.T) {
	config := newDocument(t)
	first := string(utils.Must(openapi.NewSpec(config)).Spec())
	for range 5 {
		assert.True(t, first == string(utils.Must(openapi.NewSpec(config)).Spec()), "the same resources need the same document")
	}
}

func TestDocumentIDs(t *testing.T) {
	config := newDocument(t)
	oas := utils.Must(openapi.NewSpec(config))
	assert.Equal(t, ogen.UUID(), property(oas.Schema("Schema.User"), "id"))
	assert.Equal(t, ogen.UUID(), oas.TypeToOgenSchema(uuid.UUID{}))
	assert.Equal(t, "integer", property(oas.Schema("Schema.Post"), "id").Type)

	spec := utils.Must(ogen.Parse(oas.Spec()))
	for path, expected := range map[string][2]string{
		"/api/content/user/{id}": {"string", "uuid"},
		"/api/content/post/{id}": {"integer", "uint64"},
	} {
		item := spec.Paths[path]
		require.NotNil(t, item, path)
		for _, operation := range []*ogen.Operation{item.Get, item.Put, item.Delete} {
			for _, parameter := range operation.Parameters {
				if parameter.Name == "id" {
					assert.Equal(t, expected, [2]string{parameter.Schema.Type, parameter.Schema.Format}, path)
				}
			}
		}
	}

	// A record is referenced by its ID, which is a number or a string.
	types := []string{}
	for _, s := range property(oas.Schema(openapi.SchemaIDOnlyName), "id").AnyOf {
		types = append(types, s.Type)
	}
	assert.ElementsMatch(t, []string{"integer", "string"}, types)
}

func TestDocumentParameters(t *testing.T) {
	spec := utils.Must(ogen.Parse(utils.Must(openapi.NewSpec(newDocument(t))).Spec()))
	for path, expected := range map[string][]string{
		"/api/content/post/":     {"count", "filter", "limit", "page", "select", "select_options", "sort"},
		"/api/content/post/{id}": {"id", "select", "select_options"},
	} {
		require.NotNil(t, spec.Paths[path], path)
		names := []string{}
		for _, parameter := range spec.Paths[path].Get.Parameters {
			if parameter.Ref != "" {
				continue
			}
			names = append(names, parameter.Name)
			for _, example := range parameter.Examples {
				assert.NotEqual(t, "null", string(example.Value), "%s of %s", parameter.Name, path)
			}
		}
		assert.Equal(t, expected, names, path)
	}
}

// The documented error has the types of the error that the server sends.
func TestDocumentErrorResponse(t *testing.T) {
	spec := utils.Must(ogen.Parse(utils.Must(openapi.NewSpec(newDocument(t))).Spec()))
	response := spec.Components.Responses["401"].Content["application/json"]
	assert.Equal(t, "string", property(property(response.Schema, "error"), "code").Type)

	var example struct {
		Error struct{ Code any }
	}
	require.NoError(t, json.Unmarshal(response.Examples["example"].Value, &example))
	assert.Equal(t, "401", example.Error.Code)
}

func BenchmarkNewSpec(b *testing.B) {
	config := newDocument(b)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := openapi.NewSpec(config); err != nil {
			b.Fatal(err)
		}
	}
}

// Tools ignore parameters for the Authorization header, so they need a security
// scheme to send the token.
func TestDocumentSecurity(t *testing.T) {
	config := newDocument(t)
	config.Resources.Add(fs.Get("open", func(fs.Context, any) (any, error) { return nil, nil }, &fs.Meta{Public: true}))
	spec := utils.Must(ogen.Parse(utils.Must(openapi.NewSpec(config)).Spec()))

	require.Len(t, spec.Components.SecuritySchemes, 1)
	for name, scheme := range spec.Components.SecuritySchemes {
		assert.Equal(t, "http", scheme.Type)
		assert.Equal(t, "bearer", scheme.Scheme)
		operation := spec.Paths["/api/content/post/{id}"].Get
		assert.Equal(t, ogen.SecurityRequirements{{name: []string{}}}, operation.Security)
	}
	assert.Empty(t, spec.Paths["/open"].Get.Security)
	for path, item := range spec.Paths {
		for _, operation := range []*ogen.Operation{item.Get, item.Post, item.Put, item.Delete} {
			if operation == nil {
				continue
			}
			for _, parameter := range operation.Parameters {
				assert.Empty(t, parameter.Ref, path)
			}
		}
	}
}
