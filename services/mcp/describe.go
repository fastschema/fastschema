package mcpservice

import (
	"net/http"
	"slices"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/schema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type fieldInfo struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Multiple bool   `json:"multiple,omitempty"`

	// The rest is only for keys that can read or write the field.
	Label      string                  `json:"label,omitempty"`
	Required   bool                    `json:"required,omitempty"`
	Unique     bool                    `json:"unique,omitempty"`
	Immutable  bool                    `json:"immutable,omitempty"`
	Size       int64                   `json:"size,omitempty"`
	Default    any                     `json:"default,omitempty"`
	Enums      []*schema.FieldEnum     `json:"enums,omitempty"`
	Validation *schema.FieldValidation `json:"validation,omitempty"`
	Relation   *relationInfo           `json:"relation,omitempty"`
}

type relationInfo struct {
	Type string `json:"type"`
	// Schema is empty if the key cannot read the related records.
	Schema string `json:"schema,omitempty"`
	Many   bool   `json:"many"`
}

func (info *schemaInfo) can(tools ...string) bool {
	return slices.ContainsFunc(tools, func(tool string) bool { return slices.Contains(info.Tools, tool) })
}

// knows reports whether the REST API lets the key know that a field exists. A getter can
// remove its field from every answer, so only a key that can set the field knows it.
func (info *schemaInfo) knows(f *schema.Field) bool {
	return !isSecret(info.Name, f.Name) && (f.Getter == "" || info.can(toolCreate, toolUpdate))
}

func (info *schemaInfo) canRead(f *schema.Field) bool {
	return f.Getter == "" && info.can(toolList, toolGet)
}

func (info *schemaInfo) canWrite(f *schema.Field) bool {
	return info.can(toolCreate) || (info.can(toolUpdate) && !f.Immutable)
}

func (s *MCPService) describeSchema(user *fs.User, name string) *mcp.CallToolResult {
	schemas := s.schemas()
	i := slices.IndexFunc(schemas, func(sc *schema.Schema) bool { return sc.Name == name })
	// The answer does not tell if a schema exists that the key cannot use.
	if i < 0 {
		return failure(http.StatusNotFound, "The schema does not exist, or the API key cannot use it")
	}
	info := s.schemaInfo(user, schemas[i])
	if len(info.Tools) == 0 {
		return failure(http.StatusNotFound, "The schema does not exist, or the API key cannot use it")
	}

	answer := struct {
		*schemaInfo

		PrimaryField string       `json:"primary_field"`
		Fields       []*fieldInfo `json:"fields"`
	}{info, schemas[i].PrimaryKeyName(), []*fieldInfo{}}
	for _, f := range schemas[i].Fields {
		if field := s.fieldInfo(user, info, f); field != nil {
			answer.Fields = append(answer.Fields, field)
		}
	}

	return success(answer)
}

// fieldInfo describes a field of a schema, or returns nil if the key must not know it.
func (s *MCPService) fieldInfo(user *fs.User, info *schemaInfo, f *schema.Field) *fieldInfo {
	if !info.knows(f) {
		return nil
	}

	field := &fieldInfo{Name: f.Name, Type: f.Type.String(), Multiple: f.IsMultiple}
	if f.Type.IsRelationType() && f.Relation != nil {
		readable := s.mayRead(user, f.Relation.TargetSchemaName)
		if !readable && !info.can(toolCreate, toolUpdate) {
			return nil
		}
		field.Relation = &relationInfo{
			Type: f.Relation.Type.String(),
			Many: f.Relation.Type.IsM2M() || (f.Relation.Type.IsO2M() && f.Relation.Owner),
		}
		if readable {
			field.Relation.Schema = f.Relation.TargetSchemaName
		}
	}
	if !info.canRead(f) && !info.canWrite(f) {
		return field
	}

	field.Label, field.Unique, field.Immutable, field.Size = f.Label, f.Unique, f.Immutable, f.Size
	field.Enums, field.Validation = f.Enums, f.Validation
	if !f.IsSystemField {
		field.Required = !f.Optional && f.Default == nil
		// A record without a value has the default, which the getter hides or changes.
		if f.Getter == "" {
			field.Default = f.Default
		}
	}

	return field
}

func (s *MCPService) mayRead(user *fs.User, schemaName string) bool {
	list, _ := s.mayUse(user, schemaName, "list")
	detail, _ := s.mayUse(user, schemaName, "detail")

	return (list || detail) && schemaName != "session"
}

// isSecret reports whether a field is never available, although its schema is.
func isSecret(schemaName, field string) bool {
	return schemaName == "user" && field == "password"
}
